package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/proxy"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

// DoctorReport summarizes whether the test Feishu org & credentials are ready.
type DoctorReport struct {
	Backend       string   `json:"backend"`
	UserReady     bool     `json:"user_ready"`
	BotReady      bool     `json:"bot_ready"`
	MailReady     bool     `json:"mail_ready"`
	UserOpenID    string   `json:"user_open_id,omitempty"`
	UserName      string   `json:"user_name,omitempty"`
	UserEmail     string   `json:"user_email,omitempty"`
	AppID         string   `json:"app_id,omitempty"`
	GrantedScopes []string `json:"granted_scopes,omitempty"`
	StaticLoaded  bool     `json:"static_loaded"`
	StaticCount   int      `json:"static_count"`
	Warnings      []string `json:"warnings,omitempty"`
}

// SweepReport summarizes orphaned eval-* resources cleaned up in the test org.
type SweepReport struct {
	Scanned int      `json:"scanned"`
	Deleted int      `json:"deleted"`
	Errors  []string `json:"errors,omitempty"`
}

// TrialSession represents one isolated, proxy-wrapped trial environment.
type TrialSession struct {
	RunID      string
	ScenarioID string
	WorkDir    string
	Env        map[string]string
	Vars       map[string]string
	Sandbox    *spec.ProvisionedSandbox
	Proxy      *proxy.RecordingProxy
	QueryState func(ctx context.Context, cliArgs []string) (stdout string, exitCode int, err error)
	Cleanup    func(ctx context.Context) error
}

// Backend abstracts where Feishu API requests execute (real test org vs offline cassette replay).
type Backend interface {
	Name() string
	Doctor(ctx context.Context, binary string) (*DoctorReport, error)
	SeedStatic(ctx context.Context, binary, outPath string) (*spec.StaticFixtures, error)
	StartTrial(ctx context.Context, sc spec.Scenario, runID, workDir, binary string) (*TrialSession, error)
	Sweep(ctx context.Context, binary string, olderThan time.Duration) (*SweepReport, error)
}

// New constructs a Backend from BackendConfig.
func New(cfg spec.BackendConfig) (Backend, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.Type)) {
	case "", "live":
		return NewLiveBackend(cfg), nil
	case "replay":
		return NewReplayBackend(cfg), nil
	default:
		return nil, fmt.Errorf("unsupported backend type %q (want live or replay)", cfg.Type)
	}
}

// CheckPrerequisites determines whether a scenario can run against the current DoctorReport + fixtures.
func CheckPrerequisites(sc spec.Scenario, doc *DoctorReport, fixtures *spec.StaticFixtures) (skip bool, reason string) {
	if doc != nil {
		for _, id := range sc.Requires.Identities {
			if id == "user" && !doc.UserReady {
				return true, "requires authenticated user identity (--as user)"
			}
			if id == "bot" && !doc.BotReady {
				return true, "requires authenticated bot identity (--as bot)"
			}
		}
		for _, dom := range sc.Requires.Domains {
			if strings.EqualFold(dom, "mail") && !doc.MailReady {
				return true, "Feishu Mail not enabled or mail scope missing on test org (checked via `mail +triage --max 1`)"
			}
		}
	}
	for _, key := range sc.Requires.StaticFixtures {
		if fixtures == nil || fixtures.Items[key] == "" {
			return true, fmt.Sprintf("missing static fixture %q (run `feishu-eval seed-static` first)", key)
		}
	}
	return false, ""
}

// LoadStaticFixtures loads fixtures JSON from path (returns nil, nil if path is empty or missing).
func LoadStaticFixtures(path string) (*spec.StaticFixtures, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var fx spec.StaticFixtures
	if err := json.Unmarshal(raw, &fx); err != nil {
		return nil, fmt.Errorf("parse fixtures %q: %w", path, err)
	}
	if fx.Items == nil {
		fx.Items = map[string]string{}
	}
	return &fx, nil
}

// SaveStaticFixtures writes fixtures JSON to path.
func SaveStaticFixtures(path string, fx *spec.StaticFixtures) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(fx, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

var templateKey = regexp.MustCompile(`\{\{([a-z_][a-z0-9_]*)\}\}`)

func TemplateKeys(text string) []string {
	var keys []string
	for _, match := range templateKey.FindAllStringSubmatch(text, -1) {
		keys = append(keys, match[1])
	}
	return keys
}

func RenderTemplate(tmpl string, vars map[string]string) string {
	return templateKey.ReplaceAllStringFunc(tmpl, func(match string) string {
		if value, ok := vars[match[2:len(match)-2]]; ok {
			return value
		}
		return match
	})
}

func trialVars(sc spec.Scenario, runID string, fixtures *spec.StaticFixtures) map[string]string {
	vars := map[string]string{
		"run_id": runID, "sandbox_prefix": fmt.Sprintf("eval-%s-%s", strings.ToLower(sc.ID), runID),
		"primary_user_email": "eval-recipient@example.com", "peer_user_email": "eval-cc@example.com",
	}
	if fixtures == nil {
		return vars
	}
	for key, value := range fixtures.Items {
		vars[key] = value
	}
	for prefix, user := range map[string]spec.UserFixture{"primary_user": fixtures.PrimaryUser, "peer_user": fixtures.PeerUser} {
		vars[prefix+"_name"] = user.Name
		vars[prefix+"_open_id"] = user.OpenID
		if user.Email != "" {
			vars[prefix+"_email"] = user.Email
		}
	}
	return vars
}

var observedKeys = map[string]string{
	"doc": "created_doc_token", "sheet": "created_sheet_token", "mail_draft": "created_draft_id",
	"comment": "created_comment_id", "message": "created_message_id", "reply": "created_reply_id", "base": "created_base_token",
}

const updatedDraftKey = "updated_draft_id"

var observedRecordKeys = []string{"created_base_record_id_1", "created_base_record_id_2", "created_base_record_id_3"}

func ObservedVariables(vars map[string]string, trace []spec.HTTPRecord) map[string]string {
	result := make(map[string]string, len(vars)+len(observedKeys))
	for key, value := range vars {
		result[key] = value
	}
	sandboxTable := "/base/v3/bases/" + vars["sandbox_base_token"] + "/tables/" + vars["sandbox_base_table_id"]
	var records int
	for _, request := range trace {
		if request.Method == "PUT" && request.Path == "/open-apis/docs_ai/v1/documents/"+vars["sandbox_doc_token"] && !request.Blocked && request.StatusCode/100 == 2 {
			var update struct {
				Code *int `json:"code"`
				Data struct {
					Document struct {
						Revision json.Number `json:"revision_id"`
					} `json:"document"`
				} `json:"data"`
			}
			if json.Unmarshal([]byte(request.ResponseBody), &update) == nil && update.Code != nil && *update.Code == 0 && update.Data.Document.Revision != "" {
				result["updated_doc_revision"] = update.Data.Document.Revision.String()
			}
		}
	}
	for _, resource := range observedResources(trace) {
		if resource.Kind == "base_record" && resource.ParentID == sandboxTable && records < len(observedRecordKeys) {
			result[observedRecordKeys[records]] = resource.ID
			records++
		}
		if key := observedKeys[resource.Kind]; key != "" && result[key] == "" {
			result[key] = resource.ID
		}
		if resource.Kind == "mail_draft" && resource.CreatedBy == "draft_update" {
			result[updatedDraftKey] = resource.ID
		}
	}
	if result[updatedDraftKey] == "" {
		result[updatedDraftKey] = result[observedKeys["mail_draft"]]
	}
	return result
}

func IsObservedVariable(key string) bool {
	if key == updatedDraftKey || key == "updated_doc_revision" {
		return true
	}
	for _, observed := range observedKeys {
		if observed == key {
			return true
		}
	}
	for _, observed := range observedRecordKeys {
		if observed == key {
			return true
		}
	}
	return false
}

func observedResources(trace []spec.HTTPRecord) []spec.ResourceRef {
	var refs []spec.ResourceRef
	docTasks := map[string]string{}
	drafts := map[string]bool{}
	for _, request := range trace {
		if request.Blocked || request.StatusCode < 200 || request.StatusCode >= 300 {
			continue
		}
		path := strings.TrimPrefix(request.Path, "/open-apis")
		verb := request.Method
		var envelope struct {
			Code *int           `json:"code"`
			Data map[string]any `json:"data"`
		}
		if json.Unmarshal([]byte(request.ResponseBody), &envelope) != nil || envelope.Code == nil || *envelope.Code != 0 {
			continue
		}
		data := envelope.Data
		field := func(object string, keys ...string) string {
			nested, _ := data[object].(map[string]any)
			return strField(nested, keys...)
		}
		ref := spec.ResourceRef{DeleteAs: request.Identity, CreatedBy: "agent"}
		switch {
		case verb == "POST" && path == "/docs_ai/v1/documents":
			if taskID := strField(data, "task_id"); taskID != "" {
				docTasks[taskID] = request.Identity
			}
			ref.Kind, ref.ID = "doc", field("document", "document_id")
			if ref.ID == "" {
				ref.ID = strField(data, "document_id")
			}
		case verb == "GET" && strings.HasPrefix(path, "/docs_ai/v1/async_tasks/"):
			taskID := strings.TrimPrefix(path, "/docs_ai/v1/async_tasks/")
			identity, ok := docTasks[taskID]
			if !ok {
				continue
			}
			var document map[string]any
			if json.Unmarshal([]byte(field("result", "create_document")), &document) == nil {
				nested, _ := document["document"].(map[string]any)
				ref.Kind, ref.ID, ref.DeleteAs = "doc", strField(nested, "document_id"), identity
				if ref.ID == "" {
					ref.ID = strField(document, "document_id")
				}
			}
		case verb == "POST" && path == "/docx/v1/documents":
			ref.Kind, ref.ID = "doc", field("document", "document_id")
		case verb == "POST" && path == "/sheets/v3/spreadsheets":
			ref.Kind, ref.ID = "sheet", extractSheetToken(data)
		case verb == "POST" && path == "/base/v3/bases":
			ref.Kind, ref.ID = "base", strField(data, "base_token", "app_token")
		case verb == "POST" && strings.HasPrefix(path, "/base/v3/bases/") && strings.HasSuffix(path, "/records/batch_create"):
			ids, _ := data["record_id_list"].([]any)
			for _, value := range ids {
				if id, ok := value.(string); ok && id != "" {
					refs = append(refs, spec.ResourceRef{Kind: "base_record", ID: id, ParentID: strings.TrimSuffix(path, "/records/batch_create")})
				}
			}
		case verb == "POST" && path == "/im/v1/chats":
			ref.Kind, ref.ID = "chat", strField(data, "chat_id")
		case verb == "POST" && strings.HasPrefix(path, "/mail/v1/user_mailboxes/") && strings.HasSuffix(path, "/drafts"):
			ref.Kind, ref.ID = "mail_draft", field("draft", "id", "draft_id")
			if ref.ID == "" {
				ref.ID = strField(data, "draft_id", "id")
			}
			ref.ParentID = strings.TrimSuffix(strings.TrimPrefix(path, "/mail/v1/user_mailboxes/"), "/drafts")
			if ref.ID != "" {
				drafts[ref.ParentID+"/"+ref.ID] = true
			}
		case verb == "PUT" && strings.HasPrefix(path, "/mail/v1/user_mailboxes/"):
			mailbox, draftID, ok := strings.Cut(strings.TrimPrefix(path, "/mail/v1/user_mailboxes/"), "/drafts/")
			if !ok || !drafts[mailbox+"/"+draftID] {
				continue
			}
			ref.Kind, ref.ParentID, ref.CreatedBy = "mail_draft", mailbox, "draft_update"
			ref.ID = strField(data, "draft_id", "id")
			if ref.ID == "" {
				ref.ID = field("draft", "id", "draft_id")
			}
			if ref.ID == "" {
				ref.ID = draftID
			}
			drafts[mailbox+"/"+ref.ID] = true
		case verb == "POST" && strings.HasPrefix(path, "/drive/v1/files/") && strings.HasSuffix(path, "/new_comments"):
			ref.Kind, ref.ID = "comment", strField(data, "comment_id")
			if ref.ID == "" {
				ref.ID = field("comment", "comment_id")
			}
		case verb == "POST" && path == "/im/v1/messages":
			ref.Kind, ref.ID = "message", strField(data, "message_id")
		case verb == "POST" && strings.HasPrefix(path, "/im/v1/messages/") && strings.HasSuffix(path, "/reply"):
			ref.Kind, ref.ID = "reply", strField(data, "message_id")
		}
		if ref.ID != "" {
			refs = append(refs, ref)
		}
	}
	return refs
}

func protectedForTrial(sc spec.Scenario, fixtures *spec.StaticFixtures, configured bool) (ids []string, budgetSheet string) {
	if fixtures == nil || (!configured && len(sc.Requires.StaticFixtures) == 0) {
		return nil, ""
	}
	budgetSheet = fixtures.Items["static_budget_sheet_token"]
	for _, id := range fixtures.ProtectedIDs {
		if id != budgetSheet {
			ids = append(ids, id)
		}
	}
	return ids, budgetSheet
}

// copyDir recursively copies a config directory into an isolated per-trial copy
// so parallel or sequential arms cannot mutate shared CLI state/caches.
func copyDir(src, dst string) error {
	if src == "" {
		return nil
	}
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%q is not a directory", src)
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		sp := filepath.Join(src, entry.Name())
		dp := filepath.Join(dst, entry.Name())
		if entry.IsDir() {
			if err := copyDir(sp, dp); err != nil {
				return err
			}
			continue
		}
		in, err := os.Open(sp)
		if err != nil {
			return err
		}
		out, err := os.OpenFile(dp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			_ = in.Close()
			return err
		}
		_, copyErr := io.Copy(out, in)
		_ = in.Close()
		_ = out.Close()
		if copyErr != nil {
			return copyErr
		}
	}
	return nil
}
