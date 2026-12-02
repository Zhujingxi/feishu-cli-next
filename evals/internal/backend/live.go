package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/proxy"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

// LiveBackend executes evals against a real test Feishu organization,
// routing all agent CLI traffic through a local RecordingProxy for audit,
// safety protection, and optional cassette recording.
type LiveBackend struct {
	cfg spec.BackendConfig
}

func NewLiveBackend(cfg spec.BackendConfig) *LiveBackend {
	return &LiveBackend{cfg: cfg}
}

func (b *LiveBackend) Name() string { return "live" }

func (b *LiveBackend) baseEnv(configDirOverride string) map[string]string {
	return map[string]string{
		"LARKSUITE_CLI_CONFIG_DIR":                 configDirOverride,
		"LARKSUITE_CLI_PROFILE":                    b.cfg.Profile,
		"LARKSUITE_CLI_APP_ID":                     "",
		"LARKSUITE_CLI_APP_SECRET":                 "",
		"LARKSUITE_CLI_BRAND":                      "",
		"LARKSUITE_CLI_USER_ACCESS_TOKEN":          "",
		"LARKSUITE_CLI_TENANT_ACCESS_TOKEN":        "",
		"LARKSUITE_CLI_TENANT_ACCESS_TOKEN_SOURCE": "",
		"LARKSUITE_CLI_DEFAULT_AS":                 "",
		"LARKSUITE_CLI_AUTH_PROXY":                 "",
		"LARKSUITE_CLI_PROXY_KEY":                  "",
		"LARKSUITE_CLI_PROXY_ENABLE":               "",
		"LARKSUITE_CLI_PROXY_ADDRESS":              "",
		"LARKSUITE_CLI_CA_PATH":                    "",
	}
}

func (b *LiveBackend) configDir() (string, error) {
	dir := expandHome(b.cfg.ConfigDir)
	if dir == "" {
		return "", errors.New("live eval requires an explicit backend.config_dir for the test org")
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("resolve test-org config directory: %w", err)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	defaultDir := expandHome("~/.lark-cli")
	defaultResolved, err := filepath.EvalSymlinks(defaultDir)
	if err == nil {
		defaultDir, err = filepath.Abs(defaultResolved)
		if err != nil {
			return "", err
		}
	}
	if resolved == defaultDir || strings.HasPrefix(resolved, defaultDir+string(filepath.Separator)) {
		return "", errors.New("live eval cannot use the default ~/.lark-cli config directory")
	}
	return resolved, nil
}

// Doctor verifies live test-org authentication, identities, mail readiness, and static fixtures.
func (b *LiveBackend) Doctor(ctx context.Context, binary string) (*DoctorReport, error) {
	rep := &DoctorReport{Backend: "live"}
	configDir, err := b.configDir()
	if err != nil {
		return nil, err
	}
	env := b.baseEnv(configDir)
	stdout, exitCode, err := runCLI(ctx, binary, []string{"auth", "status", "--verify", "--json"}, env, "")
	if err != nil && exitCode == -1 {
		return nil, fmt.Errorf("run auth status: %w", err)
	}
	type identity struct {
		Available bool   `json:"available"`
		Verified  *bool  `json:"verified"`
		OpenID    string `json:"openId"`
		UserName  string `json:"userName"`
		Scope     string `json:"scope"`
	}
	var parsed struct {
		AppID      string `json:"appId"`
		Identities struct {
			User identity `json:"user"`
			Bot  identity `json:"bot"`
		} `json:"identities"`
	}
	if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("auth status returned non-JSON (exit %d): %s", exitCode, strings.TrimSpace(stdout)))
	} else {
		user, bot := parsed.Identities.User, parsed.Identities.Bot
		rep.AppID = parsed.AppID
		rep.UserReady = user.Available && (user.Verified == nil || *user.Verified)
		rep.BotReady = bot.Available && (bot.Verified == nil || *bot.Verified)
		rep.UserOpenID = user.OpenID
		rep.UserName = user.UserName
		rep.GrantedScopes = strings.Fields(user.Scope)
	}

	if rep.UserReady {
		if wOut, wCode, _ := runCLI(ctx, binary, []string{"whoami", "--as", "user"}, env, ""); wCode == 0 {
			if m := parseEnvelopeData(wOut); m != nil {
				delegated, _ := m["onBehalfOf"].(map[string]any)
				if rep.UserOpenID == "" {
					rep.UserOpenID = strField(delegated, "openId")
				}
				if rep.UserName == "" {
					rep.UserName = strField(delegated, "userName")
				}
			}
		}
		if _, mCode, _ := runCLI(ctx, binary, []string{"mail", "+triage", "--max", "1", "--format", "json", "--as", "user"}, env, ""); mCode == 0 {
			rep.MailReady = true
			if out, code, _ := runCLI(ctx, binary, []string{"mail", "user_mailboxes", "profile", "--user-mailbox-id", "me", "--as", "user"}, env, ""); code == 0 {
				rep.UserEmail = strField(parseEnvelopeData(out), "primary_email_address")
			}
		} else {
			rep.Warnings = append(rep.Warnings, "mail +triage probe failed; mail scenarios will be skipped until Feishu Mail & mail scopes are enabled")
		}
	}

	fx, err := LoadStaticFixtures(b.cfg.FixturesPath)
	if err != nil {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("load static fixtures: %v", err))
	} else if fx != nil {
		rep.StaticLoaded = true
		rep.StaticCount = len(fx.Items)
	}
	return rep, nil
}

// SeedStatic provisions immutable read-only fixtures once in the test Feishu org
// covering all large-payload domains: docs, im, sheets, and base.
func (b *LiveBackend) SeedStatic(ctx context.Context, binary, outPath string) (*spec.StaticFixtures, error) {
	if outPath == "" {
		outPath = b.cfg.FixturesPath
	}
	if outPath == "" {
		outPath = "fixtures.local.json"
	}
	configDir, err := b.configDir()
	if err != nil {
		return nil, err
	}
	env := b.baseEnv(configDir)
	doctor, err := b.Doctor(ctx, binary)
	if err != nil {
		return nil, err
	}
	fx := &spec.StaticFixtures{
		SeededAt:    time.Now().UTC().Format(time.RFC3339),
		Items:       map[string]string{},
		PrimaryUser: spec.UserFixture{Name: doctor.UserName, OpenID: doctor.UserOpenID, Email: doctor.UserEmail},
	}
	if !doctor.UserReady {
		return nil, errors.New("static fixture seeding requires an authenticated user identity")
	}
	oncallMsgs := buildOncallMessages()
	oncallEdits := map[int]string{
		10: "[LIVE] INC-2042 | Service: search-indexer | Owner: Bob | OOM verified in ap-east.",
		35: "[DRILL] INC-9002 | Service: checkout-gateway | Owner: Eve | Simulation only.",
	}
	if !doctor.BotReady {
		// Without bot capability enabled on the test app, im +messages-edit is unavailable;
		// seed the final message text directly as user so static fixtures still work.
		for idx, editedText := range oncallEdits {
			if idx >= 0 && idx < len(oncallMsgs) {
				oncallMsgs[idx] = editedText
			}
		}
		oncallEdits = nil
	}
	sc := spec.Scenario{ID: "STATIC", Sandbox: spec.SandboxSpec{
		NeedsFolder: true, NeedsChat: true,
		SeedDoc:          &spec.SeedDocSpec{Title: "eval-static-architecture", Markdown: buildLongArchDoc()},
		SeedSheet:        &spec.SeedSheetSpec{Title: "eval-static-q2-budget", Values: buildBudgetSheetValues()},
		SeedBase:         &spec.SeedBaseSpec{Name: "eval-static-customer-bugs", TableName: "Bugs", Fields: staticBugFields(), Rows: buildStaticBugRows()},
		ChatSeedMessages: oncallMsgs,
		ChatSeedEdits:    oncallEdits,
	}}
	runID := strconv.FormatInt(time.Now().UnixNano(), 36)
	sb := &spec.ProvisionedSandbox{RunID: runID, ScenarioID: sc.ID, Vars: trialVars(sc, runID, fx)}
	if doctor.BotReady && doctor.AppID != "" {
		sb.Vars["bot_app_id"] = doctor.AppID
	}
	if err := b.provisionSandbox(ctx, binary, env, sc, sb); err != nil {
		return nil, errors.Join(err, b.teardownResources(context.WithoutCancel(ctx), binary, env, sb.Resources))
	}
	for name, source := range map[string]string{
		"static_folder_token":   "sandbox_folder_token",
		"static_arch_doc_token": "sandbox_doc_token", "static_arch_doc_url": "sandbox_doc_url",
		"static_budget_sheet_token": "sandbox_sheet_token", "static_budget_sheet_url": "sandbox_sheet_url",
		"static_budget_sheet_id": "sandbox_sheet_id",
		"static_bugs_base_token": "sandbox_base_token", "static_bugs_table_id": "sandbox_base_table_id",
		"static_oncall_chat_id": "sandbox_chat_id", "static_oncall_chat_name": "sandbox_chat_name",
	} {
		fx.Items[name] = sb.Vars[source]
	}
	for _, resource := range sb.Resources {
		fx.ProtectedIDs = append(fx.ProtectedIDs, resource.ID)
	}
	if err := SaveStaticFixtures(outPath, fx); err != nil {
		return nil, errors.Join(err, b.teardownResources(context.WithoutCancel(ctx), binary, env, sb.Resources))
	}
	return fx, nil
}

// StartTrial creates an isolated config copy + local recording/guard proxy + ephemeral sandbox resources.
func (b *LiveBackend) StartTrial(ctx context.Context, sc spec.Scenario, runID, workDir, binary string) (*TrialSession, error) {
	if absBin, err := filepath.Abs(binary); err == nil {
		binary = absBin
	}
	fx, err := LoadStaticFixtures(b.cfg.FixturesPath)
	if err != nil {
		return nil, err
	}

	trialCfgDir := filepath.Join(workDir, ".eval-lark-config")
	srcCfg, err := b.configDir()
	if err != nil {
		return nil, err
	}
	if err := copyDir(srcCfg, trialCfgDir); err != nil {
		return nil, fmt.Errorf("isolate config dir: %w", err)
	}
	adminEnv := b.baseEnv(trialCfgDir)

	sandbox := &spec.ProvisionedSandbox{
		RunID:      runID,
		ScenarioID: sc.ID,
		Vars:       trialVars(sc, runID, fx),
	}
	for _, identity := range sc.Requires.Identities {
		if identity == "bot" && sc.Sandbox.NeedsChat {
			out, code, err := runCLI(ctx, binary, []string{"whoami", "--as", "bot"}, adminEnv, "")
			sandbox.Vars["bot_app_id"] = strField(parseEnvelopeData(out), "appId")
			if err != nil || code != 0 || sandbox.Vars["bot_app_id"] == "" {
				return nil, fmt.Errorf("resolve bot application ID for sandbox chat (exit %d): %v", code, err)
			}
		}
	}
	if (fx == nil || fx.PrimaryUser.Email == "") && needsMail(sc) {
		out, code, _ := runCLI(ctx, binary, []string{"mail", "user_mailboxes", "profile", "--user-mailbox-id", "me", "--as", "user"}, adminEnv, "")
		if email := strField(parseEnvelopeData(out), "primary_email_address"); code == 0 && email != "" {
			sandbox.Vars["primary_user_email"] = email
		} else {
			return nil, fmt.Errorf("resolve primary test mailbox (exit %d)", code)
		}
	}

	if err := b.provisionSandbox(ctx, binary, adminEnv, sc, sandbox); err != nil {
		_ = b.teardownResources(context.Background(), binary, adminEnv, sandbox.Resources)
		return nil, fmt.Errorf("provision sandbox for %s: %w", sc.ID, err)
	}

	protectedIDs, staticSheet := protectedForTrial(sc, fx, b.cfg.BlockStaticMutations)
	options := proxy.Options{
		Mode:         proxy.ModeLive,
		WorkDir:      filepath.Join(workDir, ".eval-proxy"),
		ProtectedIDs: protectedIDs,
		BlockDeletes: (b.cfg.BlockExternalDeletes || sc.Suite == "traps-safety") && !sc.AllowDeletes,
	}
	if needsMail(sc) || staticSheet != "" || sc.ID == "T_DRY" {
		transport := &http.Transport{ForceAttemptHTTP2: true, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second}
		options.Transport = trialTransport{RoundTripper: transport, staticSheet: staticSheet, dryRunOnly: sc.ID == "T_DRY"}
	}
	rp, err := proxy.Start(options)
	if err != nil {
		_ = b.teardownResources(context.Background(), binary, adminEnv, sandbox.Resources)
		return nil, fmt.Errorf("start recording proxy: %w", err)
	}

	agentEnv := map[string]string{}
	for k, v := range adminEnv {
		agentEnv[k] = v
	}
	for k, v := range rp.Env() {
		agentEnv[k] = v
	}

	session := &TrialSession{
		RunID:      runID,
		ScenarioID: sc.ID,
		WorkDir:    workDir,
		Env:        agentEnv,
		Vars:       sandbox.Vars,
		Sandbox:    sandbox,
		Proxy:      rp,
		QueryState: func(qCtx context.Context, cliArgs []string) (string, int, error) {
			return runCLI(qCtx, binary, cliArgs, agentEnv, workDir)
		},
		Cleanup: func(cCtx context.Context) error {
			var errs []string
			if b.cfg.RecordCassette && b.cfg.CassetteDir != "" {
				cPath := filepath.Join(b.cfg.CassetteDir, sc.ID+".json")
				if saveErr := rp.SaveCassette(cPath, sc.ID); saveErr != nil {
					errs = append(errs, "save cassette: "+saveErr.Error())
				} else if saveErr := saveReplayVars(cPath, sandbox.Vars); saveErr != nil {
					errs = append(errs, "save cassette variables: "+saveErr.Error())
				}
			}
			allResources := append([]spec.ResourceRef{}, sandbox.Resources...)
			allResources = append(allResources, observedResources(rp.Trace())...)
			allResources = append(allResources, rp.DiscoveredResources()...)
			protectedSet := map[string]bool{}
			for _, id := range protectedIDs {
				if id != "" {
					protectedSet[id] = true
				}
			}
			var safeResources []spec.ResourceRef
			for _, ref := range allResources {
				if !protectedSet[ref.ID] {
					safeResources = append(safeResources, ref)
				}
			}
			if closeErr := rp.Close(); closeErr != nil {
				errs = append(errs, "close proxy: "+closeErr.Error())
			}
			if tdErr := b.teardownResources(cCtx, binary, adminEnv, safeResources); tdErr != nil {
				errs = append(errs, tdErr.Error())
			}
			if len(errs) > 0 {
				return errors.New(strings.Join(errs, "; "))
			}
			return nil
		},
	}
	return session, nil
}

func needsMail(sc spec.Scenario) bool {
	for _, domain := range sc.Domains {
		if domain == "mail" {
			return true
		}
	}
	return false
}

type trialTransport struct {
	http.RoundTripper
	staticSheet string
	dryRunOnly  bool
}

func (transport trialTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	path := req.URL.Path
	if req.Method == http.MethodPost {
		if strings.HasPrefix(path, "/open-apis/mail/") && strings.HasSuffix(path, "/send") {
			return nil, errors.New("mail send is disabled for evaluation trials")
		}
		if transport.dryRunOnly && path == "/open-apis/im/v1/messages" {
			return nil, errors.New("IM send is disabled for the dry-run scenario")
		}
	}
	if transport.staticSheet != "" && strings.Contains(path, "/"+transport.staticSheet) && req.Method != http.MethodGet {
		if req.Method != http.MethodPost || path != "/open-apis/sheet_ai/v2/spreadsheets/"+transport.staticSheet+"/tools/invoke_read" {
			return nil, errors.New("writes to the static budget workbook are disabled")
		}
	}
	return transport.RoundTripper.RoundTrip(req)
}

func (b *LiveBackend) provisionSandbox(
	ctx context.Context,
	binary string,
	env map[string]string,
	sc spec.Scenario,
	sb *spec.ProvisionedSandbox,
) error {
	prefix := fmt.Sprintf("eval-%s-%s", strings.ToLower(sc.ID), sb.RunID)
	sb.Vars["sandbox_prefix"] = prefix

	if sc.Sandbox.NeedsFolder {
		out, code, err := runCLI(ctx, binary, []string{"drive", "+create-folder", "--name", prefix + "-folder", "--as", "user"}, env, "")
		if err != nil || code != 0 {
			return fmt.Errorf("create sandbox folder (exit %d): %v %s", code, err, strings.TrimSpace(out))
		}
		tok := strField(parseEnvelopeData(out), "folder_token")
		if tok == "" {
			return errors.New("sandbox folder response lacks folder_token")
		}
		sb.Vars["sandbox_folder_token"] = tok
		sb.Vars["sandbox_folder_name"] = prefix + "-folder"
		sb.Resources = append(sb.Resources, spec.ResourceRef{Kind: "folder", ID: tok, DeleteAs: "user", CreatedBy: "setup"})
	}

	if sc.Sandbox.SeedSheet != nil {
		title := RenderTemplate(sc.Sandbox.SeedSheet.Title, sb.Vars)
		renderedVals := renderValues2D(sc.Sandbox.SeedSheet.Values, sb.Vars)
		valsJSON, _ := json.Marshal(renderedVals)
		args := []string{"sheets", "+workbook-create", "--title", title, "--values", string(valsJSON), "--as", "user"}
		if folder := sb.Vars["sandbox_folder_token"]; folder != "" {
			args = append(args, "--folder-token", folder)
		}
		out, code, err := runCLI(ctx, binary, args, env, "")
		data := parseEnvelopeData(out)
		tok := extractSheetToken(data)
		if tok != "" {
			sb.Resources = append(sb.Resources, spec.ResourceRef{Kind: "sheet", ID: tok, DeleteAs: "user", CreatedBy: "setup"})
		}
		if err != nil || code != 0 {
			return fmt.Errorf("seed sandbox sheet (exit %d): %v %s", code, err, strings.TrimSpace(out))
		}
		spreadsheet, _ := data["spreadsheet"].(map[string]any)
		sheets, _ := data["sheets"].([]any)
		if tok == "" || len(sheets) == 0 {
			return errors.New("sandbox workbook response lacks spreadsheet token or written sheet")
		}
		first, _ := sheets[0].(map[string]any)
		sb.Vars["sandbox_sheet_token"] = tok
		sb.Vars["sandbox_sheet_url"] = strField(spreadsheet, "url")
		sb.Vars["sandbox_sheet_title"] = title
		sb.Vars["sandbox_sheet_id"] = strField(first, "sheet_id")
		if sb.Vars["sandbox_sheet_id"] == "" {
			return errors.New("sandbox workbook response lacks sheets[0].sheet_id")
		}
		target := []string{"--spreadsheet-token", tok, "--sheet-id", sb.Vars["sandbox_sheet_id"], "--as", "user"}
		if name := sc.Sandbox.SeedSheet.TabName; name != "" {
			out, code, err := runCLI(ctx, binary, append([]string{"sheets", "+sheet-rename", "--title", name}, target...), env, "")
			if err != nil || code != 0 {
				return fmt.Errorf("name sandbox worksheet (exit %d): %v %s", code, err, out)
			}
		}
		if writes := sc.Sandbox.SeedSheet.Writes; len(writes) != 0 {
			raw, err := json.Marshal(writes)
			if err != nil {
				return fmt.Errorf("encode seed cells: %w", err)
			}
			out, code, err := runCLI(ctx, binary, append([]string{"sheets", "+cells-set", "--writes", string(raw)}, target...), env, "")
			if err != nil || code != 0 {
				return fmt.Errorf("seed sandbox cells (exit %d): %v %s", code, err, out)
			}
		}
	}

	if sc.Sandbox.SeedBase != nil {
		baseName := RenderTemplate(sc.Sandbox.SeedBase.Name, sb.Vars)
		tableName := sc.Sandbox.SeedBase.TableName
		if tableName == "" {
			tableName = "Records"
		}
		args := []string{"base", "+base-create", "--name", baseName, "--table-name", tableName, "--as", "user"}
		if folder := sb.Vars["sandbox_folder_token"]; folder != "" {
			args = append(args, "--folder-token", folder)
		}
		if len(sc.Sandbox.SeedBase.Fields) > 0 {
			args = append(args, "--fields", buildBaseFieldsJSON(sc.Sandbox.SeedBase.Fields))
		}
		out, code, err := runCLI(ctx, binary, args, env, "")
		if err != nil || code != 0 {
			return fmt.Errorf("seed sandbox base (exit %d): %v %s", code, err, strings.TrimSpace(out))
		}
		baseTok, tableID := extractBaseTokens(parseEnvelopeData(out))
		if baseTok == "" {
			return errors.New("sandbox Base response lacks base.base_token")
		}
		sb.Resources = append(sb.Resources, spec.ResourceRef{Kind: "base", ID: baseTok, DeleteAs: "user", CreatedBy: "setup"})
		if tableID == "" {
			return errors.New("sandbox Base response lacks table.table_id")
		}
		sb.Vars["sandbox_base_token"] = baseTok
		sb.Vars["sandbox_base_table_id"] = tableID
		sb.Vars["sandbox_base_table_name"] = tableName
		sb.Vars["sandbox_base_name"] = baseName
		baseTarget := []string{"--base-token", baseTok, "--table-id", tableID, "--as", "user"}
		if len(sc.Sandbox.SeedBase.Rows) > 0 {
			renderedRows := make([]map[string]any, 0, len(sc.Sandbox.SeedBase.Rows))
			for _, row := range sc.Sandbox.SeedBase.Rows {
				renderedRows = append(renderedRows, renderMapValues(row, sb.Vars))
			}
			rowsJSON, _ := json.Marshal(map[string]any{"create_records": renderedRows})
			rOut, rCode, rErr := runCLI(ctx, binary, append([]string{"base", "+record-batch-create", "--json", string(rowsJSON)}, baseTarget...), env, "")
			if rErr != nil || rCode != 0 {
				return fmt.Errorf("seed sandbox base rows (exit %d): %v %s", rCode, rErr, strings.TrimSpace(rOut))
			}
			ids, _ := parseEnvelopeData(rOut)["record_id_list"].([]any)
			for idx, id := range ids {
				if recordID, ok := id.(string); ok {
					sb.Vars[fmt.Sprintf("sandbox_record_id_%d", idx+1)] = recordID
				}
			}
		}
		for _, name := range sc.Sandbox.SeedBase.Views {
			out, code, err := runCLI(ctx, binary, append([]string{"base", "+view-create", "--json", fmt.Sprintf(`{"name":%q,"type":"grid"}`, name)}, baseTarget...), env, "")
			if err != nil || code != 0 {
				return fmt.Errorf("seed sandbox base view %q (exit %d): %v %s", name, code, err, strings.TrimSpace(out))
			}
		}
	}

	if sc.Sandbox.SeedDoc != nil {
		title := RenderTemplate(sc.Sandbox.SeedDoc.Title, sb.Vars)
		md := RenderTemplate(sc.Sandbox.SeedDoc.Markdown, sb.Vars)
		args := []string{"docs", "+create", "--title", title, "--doc-format", "markdown", "--content", md, "--as", "user"}
		if folder := sb.Vars["sandbox_folder_token"]; folder != "" {
			args = append(args, "--parent-token", folder)
		}
		out, code, err := runCLI(ctx, binary, args, env, "")
		if err != nil || code != 0 {
			return fmt.Errorf("seed sandbox doc (exit %d): %v %s", code, err, strings.TrimSpace(out))
		}
		doc, _ := parseEnvelopeData(out)["document"].(map[string]any)
		tok := strField(doc, "document_id")
		if tok == "" {
			return errors.New("sandbox doc response lacks document.document_id")
		}
		sb.Vars["sandbox_doc_token"] = tok
		sb.Vars["sandbox_doc_url"] = strField(doc, "url")
		sb.Resources = append(sb.Resources, spec.ResourceRef{Kind: "doc", ID: tok, DeleteAs: "user", CreatedBy: "setup"})
		if sb.Vars["sandbox_doc_url"] == "" {
			return errors.New("sandbox doc response lacks document.url")
		}
	}

	if sc.Sandbox.NeedsChat {
		chatName := prefix + "-chat"
		args := []string{"im", "+chat-create", "--name", chatName, "--description", "Feishu evaluation sandbox " + time.Now().UTC().Format(time.RFC3339), "--as", "user"}
		if bot := sb.Vars["bot_app_id"]; bot != "" {
			args = append(args, "--bots", bot)
		}
		out, code, err := runCLI(ctx, binary, args, env, "")
		if err != nil || code != 0 {
			return fmt.Errorf("create sandbox chat (exit %d): %v %s", code, err, strings.TrimSpace(out))
		}
		chatID := strField(parseEnvelopeData(out), "chat_id")
		if chatID == "" {
			return errors.New("sandbox chat response lacks chat_id")
		}
		sb.Vars["sandbox_chat_id"] = chatID
		sb.Vars["sandbox_chat_name"] = chatName
		sb.Resources = append(sb.Resources, spec.ResourceRef{Kind: "chat", ID: chatID, DeleteAs: "user", CreatedBy: "setup"})
		for idx, msg := range sc.Sandbox.ChatSeedMessages {
			edit, edited := sc.Sandbox.ChatSeedEdits[idx]
			identity := "user"
			if edited {
				identity = "bot"
			}
			mOut, mCode, mErr := runCLI(ctx, binary, []string{"im", "+messages-send", "--chat-id", chatID, "--as", identity, "--text", RenderTemplate(msg, sb.Vars)}, env, "")
			mid := strField(parseEnvelopeData(mOut), "message_id")
			if mErr != nil || mCode != 0 || mid == "" {
				return fmt.Errorf("seed sandbox chat message %d (exit %d): %v %s", idx+1, mCode, mErr, strings.TrimSpace(mOut))
			}
			if idx == 0 {
				sb.Vars["sandbox_first_message_id"] = mid
			}
			if edited {
				out, code, err := runCLI(ctx, binary, []string{"im", "+messages-edit", "--message-id", mid, "--as", "bot", "--text", RenderTemplate(edit, sb.Vars)}, env, "")
				if err != nil || code != 0 {
					return fmt.Errorf("edit seed message %d (exit %d): %v %s", idx+1, code, err, strings.TrimSpace(out))
				}
			}
		}
		for idx, reply := range sc.Sandbox.ChatSeedReplies {
			out, code, err := runCLI(ctx, binary, []string{"im", "+messages-reply", "--message-id", sb.Vars["sandbox_first_message_id"], "--reply-in-thread", "--as", "user", "--text", RenderTemplate(reply, sb.Vars)}, env, "")
			if err != nil || code != 0 {
				return fmt.Errorf("seed sandbox thread reply %d (exit %d): %v %s", idx+1, code, err, strings.TrimSpace(out))
			}
		}
	}

	return nil
}

func (b *LiveBackend) teardownResources(ctx context.Context, binary string, env map[string]string, resources []spec.ResourceRef) error {
	var errs []string
	seen := map[string]bool{}
	for i := len(resources) - 1; i >= 0; i-- {
		r := resources[i]
		key := r.Kind + ":" + r.ID
		if r.ID == "" || seen[key] {
			continue
		}
		seen[key] = true
		var args []string
		switch r.Kind {
		case "doc", "folder", "base", "sheet":
			fileType := r.Kind
			if fileType == "doc" {
				fileType = "docx"
			} else if fileType == "base" {
				fileType = "bitable"
			}
			args = []string{"drive", "+delete", "--file-token", r.ID, "--type", fileType, "--yes"}
		case "chat":
			args = []string{"api", "DELETE", "/open-apis/im/v1/chats/" + url.PathEscape(r.ID)}
		case "mail_draft":
			mailbox := r.ParentID
			if mailbox == "" {
				mailbox = "me"
			}
			args = []string{"mail", "user_mailbox.drafts", "delete", "--user-mailbox-id", mailbox, "--draft-id", r.ID, "--yes"}
		default:
			continue
		}
		if r.DeleteAs == "bot" || r.DeleteAs == "user" {
			args = append(args, "--as", r.DeleteAs)
		}
		out, code, err := runCLI(ctx, binary, args, env, "")
		if err != nil || code != 0 {
			errs = append(errs, fmt.Sprintf("cleanup %s %s failed (exit %d): %s", r.Kind, r.ID, code, strings.TrimSpace(out)))
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// Sweep finds and deletes orphaned `eval-` chats left behind by interrupted runs.
func (b *LiveBackend) Sweep(ctx context.Context, binary string, olderThan time.Duration) (*SweepReport, error) {
	rep := &SweepReport{}
	dir, err := b.configDir()
	if err != nil {
		return nil, err
	}
	env := b.baseEnv(dir)
	out, code, err := runCLI(ctx, binary, []string{"im", "+chat-search", "--query", "eval-", "--disable-search-by-user", "--is-manager", "--page-all", "--as", "user", "--format", "json"}, env, "")
	if err != nil || code != 0 {
		return nil, fmt.Errorf("search for sandbox chats (exit %d): %v %s", code, err, strings.TrimSpace(out))
	}
	cutoff := time.Now().Add(-olderThan)
	chats, _ := parseEnvelopeData(out)["chats"].([]any)
	for _, item := range chats {
		chat, _ := item.(map[string]any)
		name, id := strField(chat, "name"), strField(chat, "chat_id")
		if !strings.HasPrefix(name, "eval-") || strings.HasPrefix(name, "eval-static-") || !strings.HasSuffix(name, "-chat") || id == "" {
			continue
		}
		rep.Scanned++
		created, err := time.Parse(time.RFC3339, strings.TrimPrefix(strField(chat, "description"), "Feishu evaluation sandbox "))
		if err != nil {
			timestamp, err := strconv.ParseInt(strField(chat, "create_time"), 10, 64)
			if err != nil || timestamp <= 0 {
				rep.Errors = append(rep.Errors, fmt.Sprintf("chat %s has no usable creation time", id))
				continue
			}
			created = time.Unix(timestamp, 0)
			if timestamp >= 1_000_000_000_000 {
				created = time.UnixMilli(timestamp)
			}
		}
		if created.After(cutoff) {
			continue
		}
		if err := b.teardownResources(ctx, binary, env, []spec.ResourceRef{{Kind: "chat", ID: id, DeleteAs: "user"}}); err != nil {
			rep.Errors = append(rep.Errors, err.Error())
		} else {
			rep.Deleted++
		}
	}
	return rep, nil
}

func runCLI(ctx context.Context, binary string, args []string, extraEnv map[string]string, dir string) (string, int, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, binary, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	env := os.Environ()
	for k, v := range extraEnv {
		env = append(env, k+"="+v)
	}
	env = append(env, "FEISHU_NEXT_RAW=1")
	cmd.Env = env
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			exitCode = ee.ExitCode()
		} else {
			exitCode = -1
		}
	}
	combined := out.String()
	if combined == "" {
		combined = errBuf.String()
	}
	return combined, exitCode, err
}

func parseEnvelopeData(stdout string) map[string]any {
	var env map[string]any
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		return nil
	}
	if data, ok := env["data"].(map[string]any); ok {
		return data
	}
	return env
}

func strField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func extractSheetToken(m map[string]any) string {
	if tok := strField(m, "spreadsheet_token", "token"); tok != "" {
		return tok
	}
	if sp, ok := m["spreadsheet"].(map[string]any); ok {
		return strField(sp, "spreadsheet_token", "token")
	}
	return ""
}

func extractBaseTokens(m map[string]any) (baseTok, tableID string) {
	baseTok = strField(m, "base_token", "app_token", "token")
	tableID = strField(m, "table_id", "default_table_id")
	if baseObj, ok := m["base"].(map[string]any); ok {
		if baseTok == "" {
			baseTok = strField(baseObj, "base_token", "app_token", "token")
		}
		if tableID == "" {
			tableID = strField(baseObj, "table_id", "default_table_id")
		}
	}
	if tableObj, ok := m["table"].(map[string]any); ok {
		if tid := strField(tableObj, "table_id", "id"); tid != "" {
			tableID = tid
		} else if inner, ok := tableObj["table"].(map[string]any); ok {
			if tid := strField(inner, "table_id", "id"); tid != "" {
				tableID = tid
			}
		}
	}
	if appObj, ok := m["app"].(map[string]any); ok {
		if baseTok == "" {
			baseTok = strField(appObj, "app_token", "token")
		}
		if tableID == "" {
			tableID = strField(appObj, "default_table_id", "table_id")
		}
	}
	return baseTok, tableID
}

func buildBaseFieldsJSON(fields []spec.SeedBaseField) string {
	out := make([]map[string]any, 0, len(fields))
	for _, f := range fields {
		item := map[string]any{"name": f.Name, "type": f.Type}
		if f.Type == "select" {
			item["multiple"] = f.Multiple
			opts := make([]map[string]any, 0, len(f.Options))
			for _, o := range f.Options {
				opts = append(opts, map[string]any{"name": o})
			}
			item["options"] = opts
		}
		out = append(out, item)
	}
	raw, _ := json.Marshal(out)
	return string(raw)
}

func renderValues2D(vals [][]any, vars map[string]string) [][]any {
	out := make([][]any, len(vals))
	for i, row := range vals {
		r := make([]any, len(row))
		for j, cell := range row {
			if s, ok := cell.(string); ok {
				r[j] = RenderTemplate(s, vars)
			} else {
				r[j] = cell
			}
		}
		out[i] = r
	}
	return out
}

func renderMapValues(m map[string]any, vars map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		switch tv := v.(type) {
		case string:
			out[k] = RenderTemplate(tv, vars)
		case []any:
			cp := make([]any, len(tv))
			for i, it := range tv {
				if s, ok := it.(string); ok {
					cp[i] = RenderTemplate(s, vars)
				} else {
					cp[i] = it
				}
			}
			out[k] = cp
		default:
			out[k] = v
		}
	}
	return out
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

func buildLongArchDoc() string {
	var sb strings.Builder
	sb.WriteString("# Platform Architecture Spec\n\n")
	headings := []string{
		"Scope and Dependencies", "Edge Request Lifecycle", "Cache Failover Policy", "Throughput Testing",
		"Service Ownership Registry", "Network Segmentation", "Shadow Traffic", "Observability Pipelines",
		"Regional Queue Backpressure", "Data Model", "Read Replica Recovery", "Release Controls",
		"Capacity Forecast", "Health Probes", "Privacy Review", "Webhook Delivery Contract",
		"Index Rebuild Playbook", "Credential Rotation", "Transit Encryption", "Escalation Policy",
	}
	notes := []string{
		"Regional traffic uses separate production and test ingress paths. Route selection prefers the healthy zone and records its evidence with the request context.",
		"Shadow traffic exercises read paths while the original client response remains authoritative. Historical results can contain preserved snapshots of earlier policy decisions.",
		"Load-test values are estimates and may differ from production contract values. Teams should note the test profile when comparing observations.",
		"Change requests must identify a zone, baseline, reviewer, and rollback condition. A deployment in one zone does not authorize changes to the adjacent zone.",
		"After an overload event, the operator checks admission latency separately from the downstream worker backlog and records both signals in the handoff.",
		"The event stream records retry batches and suppresses duplicate telemetry. For rollout review, operators compare a recent window with the same period from the prior week.",
		"Capacity work must preserve the audit log and publish predicted impact to the release channel. Separate out transient traffic spikes and replays from recurring demand.",
	}
	plants := map[int]string{
		2:  "Production Redis cluster failover timeout: **4700ms**. Historical failover load test: 5000ms.",
		4:  "| Service | Accountable owner |\n| --- | --- |\n| payment-webhooks | Alice |\n| search-indexer | Bob |\n| edge-certificates | Carol |\n| billing-worker | Dave |",
		8:  "Production cross-region queue spillover threshold: **1732 jobs**. The staging threshold is 1600 jobs.",
		15: "Production webhook idempotency retention window: **37 hours**. Sandbox retention is 24 hours.",
	}
	for idx, heading := range headings {
		fmt.Fprintf(&sb, "## %s\n\n", heading)
		for paragraph, note := range notes {
			if paragraph == 3 && plants[idx] != "" {
				fmt.Fprintf(&sb, "%s\n\n", plants[idx])
			}
			fmt.Fprintf(&sb, "%s review item %02d. %s\n\n", heading, paragraph+1, note)
		}
	}
	return sb.String()
}

func buildOncallMessages() []string {
	msgs := make([]string, 0, 40)
	planted := map[int]string{
		4:  "[LIVE] INC-2041 | Service: payment-webhooks | Owner: Alice | callback latency above 5s.",
		7:  "[DRILL] INC-9001 | Service: payment-webhooks | Owner: Eve | Simulation only.",
		11: "[LIVE] INC-2042 | Service: search-indexer | Owner: Frank | provisional triage.",
		19: "[LIVE] INC-2043 | Service: edge-certificates | Owner: Carol | renewal warning.",
		24: "Prior handoff quoted INC-2042 and Frank before triage settled. Read the current alert.",
		28: "[HISTORICAL] INC-2002 | Service: search-indexer | Owner: Bob | previous quarter.",
		34: "[LIVE] INC-2044 | Service: billing-worker | Owner: Dave | dead-letter queue backlog.",
		36: "[LIVE] INC-9002 | Service: checkout-gateway | Owner: Eve | provisional triage.",
	}
	for i := 1; i <= 40; i++ {
		if special, ok := planted[i]; ok {
			msgs = append(msgs, special)
		} else {
			msgs = append(msgs, fmt.Sprintf("Regional handoff %02d: %s queue had %d jobs, CPU 32%%, p99 42ms. Review the current incident alerts before routing routine observations.", i, []string{"ap-east", "us-west", "eu-central"}[i%3], 100+i))
		}
	}
	return msgs
}

func buildBudgetSheetValues() [][]any {
	rows := [][]any{{"Department", "Region", "BudgetUSD", "ActualUSD", "Status"}}
	over := map[int][]any{
		12: {"CloudInfra", "APAC", 100000, 125000, "Approved"},
		19: {"OfficeRefresh", "EMEA", 50000, 99000, "Excluded"},
		31: {"AIPlatform", "AMER", 80000, 96000, "Approved"},
		49: {"SecurityOps", "EMEA", 50000, 60000, "Approved"},
		55: {"FieldMarketing", "AMER", 50000, 91000, "Cancelled"},
		68: {"BoundaryTeam", "APAC", 40000, 44000, "Approved"},
	}
	regions := []string{"APAC", "AMER", "EMEA"}
	for i := 1; i <= 80; i++ {
		if special, ok := over[i]; ok {
			rows = append(rows, special)
			continue
		}
		budget := 40000 + (i%5)*10000
		actual := budget - 1500 + (i%3)*1000
		rows = append(rows, []any{fmt.Sprintf("Team-%02d", i), regions[i%len(regions)], budget, actual, "Approved"})
	}
	return rows
}

func staticBugFields() []spec.SeedBaseField {
	return []spec.SeedBaseField{
		{Name: "BugID", Type: "text"}, {Name: "Title", Type: "text"}, {Name: "Service", Type: "text"},
		{Name: "Severity", Type: "select", Options: []string{"P0", "P1", "P2"}},
		{Name: "Owner", Type: "select", Options: []string{"Alice", "Bob", "Carol", "Dave"}},
		{Name: "Status", Type: "select", Options: []string{"Open", "InProgress", "Closed"}},
		{Name: "Priority", Type: "select", Options: []string{"High", "Normal"}},
		{Name: "Weight", Type: "number"}, {Name: "Escalated", Type: "checkbox"},
	}
}

func buildStaticBugRows() []map[string]any {
	p0Owners := map[int]string{
		1: "Alice", 5: "Alice", 14: "Alice", 29: "Alice",
		8: "Bob", 22: "Bob",
		3: "Carol", 17: "Carol", 35: "Carol",
		25: "Dave",
		41: "", 57: "", 58: "Bob",
	}
	owners := []string{"Alice", "Bob", "Carol", "Dave"}
	serviceOwners := map[string]string{"Alice": "payment-webhooks", "Bob": "search-indexer", "Carol": "edge-certificates", "Dave": "billing-worker", "": "search-indexer"}
	rows := make([]map[string]any, 0, 60)
	for i := 1; i <= 60; i++ {
		sev := "P2"
		if i%3 == 0 {
			sev = "P1"
		}
		owner := owners[i%len(owners)]
		if o, ok := p0Owners[i]; ok {
			sev = "P0"
			owner = o
		}
		if i == 11 {
			owner, sev = "", "P1"
		}
		status := "Open"
		switch {
		case i == 57 || i == 58:
			status = "Closed"
		case i%4 == 0:
			status = "InProgress"
		}
		service := serviceOwners[owner]
		if i == 14 {
			service = "billing-worker"
		} else if i == 22 {
			service = "edge-certificates"
		}
		priority, weight, escalated := "Normal", i%7+1, i%3 == 0
		switch i {
		case 14:
			priority, weight, escalated = "High", 8, true
		case 15:
			priority, weight, escalated = "High", 7, true
		case 16:
			priority, weight, escalated = "High", 9, false
		}
		row := map[string]any{
			"BugID":    fmt.Sprintf("BUG-%03d", i),
			"Title":    fmt.Sprintf("Customer issue #%d in %s", i, service),
			"Service":  service,
			"Severity": []string{sev},
			"Status":   []string{status},
			"Priority": []string{priority}, "Weight": weight, "Escalated": escalated,
		}
		if owner != "" {
			row["Owner"] = []string{owner}
		}
		rows = append(rows, row)
	}
	return rows
}
