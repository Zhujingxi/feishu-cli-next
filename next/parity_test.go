package next

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/larksuite/cli/cmd"
	_ "github.com/larksuite/cli/extension/credential/env"
	"github.com/larksuite/cli/extension/transport"
)

func TestMain(tests *testing.M) {
	if os.Getenv("NEXT_PARITY_TEST_ENTRY") == "batch" {
		os.Exit(Execute())
	}
	os.Exit(tests.Run())
}

func TestRawParity(t *testing.T) {
	if mode := os.Getenv("NEXT_PARITY_TEST_ENTRY"); mode != "" {
		args := os.Args[slices.Index(os.Args, "--")+1:]
		os.Args = append([]string{"lark-cli"}, args...)
		if mode == "upstream" {
			os.Exit(cmd.Execute())
		}
		os.Exit(Execute())
	}
	t.Setenv("LARKSUITE_CLI_CONFIG_DIR", t.TempDir())
	t.Setenv("LARKSUITE_CLI_APP_ID", "cli_parity_fixture")
	t.Setenv("LARKSUITE_CLI_APP_SECRET", "dry-run")
	t.Setenv("LARKSUITE_CLI_NO_UPDATE_NOTIFIER", "1")
	t.Setenv("LARKSUITE_CLI_NO_SKILLS_NOTIFIER", "1")
	t.Setenv("FEISHU_NEXT_RAW", "1")
	t.Setenv("FEISHU_NEXT_COMPACT", "1")
	t.Setenv("FEISHU_NEXT_BATCH_CHILD", "")
	t.Setenv("FEISHU_NEXT_MAX_BYTES", "1")
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	type result struct {
		out, err string
		code     int
	}
	for _, args := range [][]string{
		{"--version"}, {"im", "--help"}, {"im", "+messages-send", "--chat-id", "oc_test", "--text", "hi", "--dry-run"}, {"im", "+messages-send", "--__unknown_flag__"},
		{"next", "+chat-search", "--query", "Project", "--dry-run"},
		{"base", "+record-list", "--app-token", "T", "--table-id", "tblTest", "--dry-run"},
		{"sheets", "+cells-get", "--spreadsheet-token", "T", "--range", "40e8b1!A1:F100", "--dry-run"},
	} {
		run := func(mode string) result {
			process := exec.Command(os.Args[0], append([]string{"-test.run=^TestRawParity$", "--"}, args...)...)
			process.Env = append(os.Environ(), "NEXT_PARITY_TEST_ENTRY="+mode)
			var out, errOut bytes.Buffer
			process.Stdout, process.Stderr = &out, &errOut
			err := process.Run()
			var exit *exec.ExitError
			if err != nil && !errors.As(err, &exit) {
				t.Fatal(err)
			}
			return result{out.String(), errOut.String(), process.ProcessState.ExitCode()}
		}
		baseline, got := run("upstream"), run("next")
		if baseline != got || baseline.out+baseline.err == "" {
			t.Errorf("%v: upstream=%+v next=%+v", args, baseline, got)
		}
		switch args[0] {
		case "next", "base":
			if got.code == 0 || !strings.Contains(got.err, `"invalid_argument"`) {
				t.Errorf("raw mode accepted alias %q: %+v", args, got)
			}
		case "sheets":
			if got.code != 0 || !strings.Contains(got.out, `"sheet_name": "40e8b1"`) || strings.Contains(got.out, `"sheet_id"`) {
				t.Errorf("raw range locator changed: %+v", got)
			}
		}
	}
}

func TestShortcutRouting(t *testing.T) {
	for domain, names := range map[string]string{
		"docs":   "+fetch +create +update +history-list",
		"im":     "+chat-search +chat-messages-list +messages-search +messages-send +messages-reply +threads-messages-list +flag-create",
		"sheets": "+workbook-info +workbook-create +sheet-create +sheet-rename +table-get +cells-get +cells-set +cells-set-style +formula-verify",
		"base":   "+base-create +table-create +field-list +field-create +view-list +record-list +record-batch-create +record-batch-update +record-upsert +record-get +record-delete",
		"drive":  "+add-comment +add-reply +batch-query-comments +list-replies +delete",
		"mail":   "+triage +draft-edit",
	} {
		for _, name := range strings.Fields(names) {
			for _, spelling := range []string{name, domain + ":" + name, "+" + domain + ":" + name[1:]} {
				want := []string{"cli", domain, name, "two words"}
				if got := routeArgs([]string{"cli", "next", spelling, "two words"}); !slices.Equal(got, want) {
					t.Errorf("%s routed to %q, want %q", spelling, got, want)
				}
			}
		}
	}
	for spelling, want := range map[string][]string{
		"+search": {"cli", "next", "+search"}, "docs:search": {"cli", "docs", "+search"},
		"im:reactions": {"cli", "im", "reactions"}, "im:+unknown": {"cli", "im", "+unknown"},
		"+all:search": {"cli", "next", "+all:search"}, "+im:": {"cli", "next", "+im:"},
		"+unknown:fetch": {"cli", "next", "+unknown:fetch"},
	} {
		if got := routeArgs([]string{"cli", "next", spelling}); !slices.Equal(got, want) {
			t.Errorf("%s routed to %q, want %q", spelling, got, want)
		}
	}
}

func TestDomainFlagNormalization(t *testing.T) {
	for _, name := range strings.Fields("+cells-get +table-get +cells-set +cells-set-style +formula-verify") {
		for _, flags := range []string{"--range 40E8b1!A1:F100", "--range=40E8b1!A1:F100"} {
			actual := strings.Fields("cli sheets " + name + " " + flags + " -- --sheet-name=ignore")
			want := strings.Fields("cli sheets " + name + " --sheet-id 40E8b1 " + strings.Replace(flags, "40E8b1!", "", 1) + " -- --sheet-name=ignore")
			if got := normalizeDomainFlags(actual); !slices.Equal(got, want) {
				t.Errorf("%s %s normalized to %q, want %q", name, flags, got, want)
			}
		}
	}
	for _, flags := range []string{
		"--range=Facade!A1", "--range=Budget!A1", "--range=000x00!A1", "--range=12345!A1", "--range=1234567!A1",
		"--range=123456!", "--range=A1", "--range", "-- --range=123456!A1",
		"--sheet-id I --range=123456!A1", "--range=123456!A1 --sheet-id=",
		"--sheet-name=N --range=123456!A1", "--range=123456!A1 --sheet-name N",
	} {
		args := strings.Fields("cli sheets +cells-get " + flags)
		if got := normalizeDomainFlags(slices.Clone(args)); !slices.Equal(got, args) {
			t.Errorf("%s normalized to %q", flags, got)
		}
	}
	for source, normalized := range map[string]string{
		"cli base +record-list --app-token T -- --app-token Z": "cli base +record-list --base-token T -- --app-token Z",
		"cli base +record-list --app-token=T":                  "cli base +record-list --base-token=T",
		"cli base +record-list --app-token=T --base-token X":   "cli base +record-list --app-token=T --base-token X",
		"cli base +record-list --base-token=X --app-token=T":   "cli base +record-list --base-token=X --app-token=T",
		"cli base records --app-token=T":                       "cli base records --app-token=T",
		"cli sheets +workbook-info --range=123456!A1":          "cli sheets +workbook-info --range=123456!A1",
	} {
		if got := normalizeDomainFlags(strings.Fields(source)); !slices.Equal(got, strings.Fields(normalized)) {
			t.Errorf("%s normalized to %q, want %s", source, got, normalized)
		}
	}
}

func TestNextDomainHelp(t *testing.T) {
	process := exec.Command(os.Args[0], "next")
	process.Env = append(os.Environ(), "NEXT_PARITY_TEST_ENTRY=batch", "FEISHU_NEXT_RAW=0", "GORACE=atexit_sleep_ms=0")
	out, err := process.CombinedOutput()
	if err != nil || string(out) != nextDomainHelp || len(out) > 2500 {
		t.Fatalf("next help is %d bytes: %s (%v)", len(out), out, err)
	}
	for _, required := range []string{
		"+batch --plan - <<'EOF'", `"depends_on"`, "{{steps.<id>.data.<path>}}", "revision_id", "comment_id",
		"parallel reads", "independent writes", "create→update", "fetch→comment→reply", "ONE +batch",
		"docs +fetch --doc", "im +chat-search --query", "sheets +formula-verify", "--exit-on-error",
		"base +record-list", "drive +add-comment --doc", "mail +triage --query",
		"next +guide --domain docs,im,sheets,base,drive,mail,batch", "python3 -c", `cell_styles.number_format == "@"`,
		`{"Priority":["High"]}`, "records._rows", "_cols[0]", "Exit 10", "Omit --yes",
	} {
		if !strings.Contains(nextDomainHelp, required) {
			t.Errorf("next help is missing %q", required)
		}
	}
}

func TestNextDomainForwarding(t *testing.T) {
	if os.Getenv("NEXT_PARITY_TEST_ENTRY") == "forward" {
		args := os.Args[slices.Index(os.Args, "--")+1:]
		os.Args = append([]string{"lark-cli"}, args...)
		os.Exit(Execute())
	}
	t.Setenv("LARKSUITE_CLI_CONFIG_DIR", t.TempDir())
	t.Setenv("LARKSUITE_CLI_APP_ID", "cli_parity_fixture")
	t.Setenv("LARKSUITE_CLI_APP_SECRET", "dry-run")
	t.Setenv("LARKSUITE_CLI_NO_UPDATE_NOTIFIER", "1")
	t.Setenv("LARKSUITE_CLI_NO_SKILLS_NOTIFIER", "1")
	t.Setenv("FEISHU_NEXT_RAW", "")
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	for _, domain := range []string{"im", "+im"} {
		process := exec.Command(os.Args[0], "-test.run=^TestNextDomainForwarding$", "--", "next", domain, "+messages-send", "--chat-id", "oc_test", "--text", "hi", "--dry-run")
		process.Env = append(os.Environ(), "NEXT_PARITY_TEST_ENTRY=forward")
		out, err := process.CombinedOutput()
		if err != nil {
			t.Fatalf("expected transparent next %s forwarding, err=%v out=%s", domain, err, string(out))
		}
		if !strings.Contains(string(out), `"dry_run":true`) {
			t.Fatalf("unexpected forwarded output for %s: %s", domain, string(out))
		}
	}
}

func TestDomainGuideAlias(t *testing.T) {
	t.Setenv("LARKSUITE_CLI_CONFIG_DIR", t.TempDir())
	t.Setenv("LARKSUITE_CLI_APP_ID", "cli_parity_fixture")
	t.Setenv("LARKSUITE_CLI_APP_SECRET", "dry-run")
	t.Setenv("LARKSUITE_CLI_NO_UPDATE_NOTIFIER", "1")
	t.Setenv("LARKSUITE_CLI_NO_SKILLS_NOTIFIER", "1")
	t.Setenv("FEISHU_NEXT_MAX_BYTES", "0")
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	for _, raw := range []string{"0", "1"} {
		t.Setenv("FEISHU_NEXT_RAW", raw)
		process := exec.Command(os.Args[0], "-test.run=^TestRawParity$", "--", "base", "+guide")
		process.Env = append(os.Environ(), "NEXT_PARITY_TEST_ENTRY=next")
		var stderr bytes.Buffer
		process.Stderr = &stderr
		out, err := process.Output()
		if raw == "1" {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() <= 0 {
				t.Fatalf("expected raw base +guide to fail, got %v, stdout=%s", err, out)
			}
			continue
		}
		if err != nil {
			t.Fatalf("base +guide: %v, stderr=%s", err, &stderr)
		}
		var result struct {
			OK   bool
			Data struct{ Guides map[string]string }
		}
		if err := json.Unmarshal(out, &result); err != nil || !result.OK || len(result.Data.Guides) != 1 ||
			!strings.Contains(result.Data.Guides["base"], "base +record-batch-update") {
			t.Fatalf("invalid base guide: %s, error=%v", out, err)
		}
	}
}

func TestNextBatch(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		t.Errorf("batch subprocess attempted a network request: %s %s", request.Method, request.URL)
		response.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	t.Setenv("LARK_CLI_NO_PROXY", "")
	t.Setenv("LARK_CLI_NO_PROXY_WARN", "1")
	t.Setenv("LARKSUITE_CLI_CONFIG_DIR", t.TempDir())
	t.Setenv("LARKSUITE_CLI_APP_ID", "cli_parity_fixture")
	t.Setenv("LARKSUITE_CLI_APP_SECRET", "dry-run")
	t.Setenv("LARKSUITE_CLI_NO_UPDATE_NOTIFIER", "1")
	t.Setenv("LARKSUITE_CLI_NO_SKILLS_NOTIFIER", "1")
	t.Setenv("FEISHU_NEXT_RAW", "")
	t.Setenv("FEISHU_NEXT_BATCH_CHILD", "")
	t.Setenv("FEISHU_NEXT_MAX_BYTES", "0")
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	run := func(t *testing.T, plan string, wantCode int, flags ...string) []byte {
		t.Helper()
		process := exec.Command(os.Args[0], append([]string{"next", "+batch", "--plan", "-"}, flags...)...)
		process.Env = append(os.Environ(), "NEXT_PARITY_TEST_ENTRY=batch")
		process.Stdin = strings.NewReader(plan)
		var out, errOut bytes.Buffer
		process.Stdout, process.Stderr = &out, &errOut
		err := process.Run()
		if process.ProcessState == nil || process.ProcessState.ExitCode() != wantCode || errOut.Len() != 0 {
			t.Fatalf("expected exit %d and empty stderr, err=%v stdout=%s stderr=%s", wantCode, err, &out, &errOut)
		}
		return out.Bytes()
	}
	t.Run("confirmation preserves stdout", func(t *testing.T) {
		t.Setenv("FEISHU_NEXT_MAX_BYTES", "1")
		out := run(t, `{"steps":[
			{"id":"safe","args":["next","+guide","docs,im"]},
			{"id":"delete","args":["drive","+delete","--file-token","fixture","--type","docx"]}
		]}`, 10)
		var envelope struct {
			Data struct {
				Steps map[string]struct {
					OK       bool `json:"ok"`
					ExitCode int  `json:"exit_code"`
					Data     struct {
						Guides map[string]string `json:"guides"`
					} `json:"data"`
					Error struct {
						Error struct {
							Subtype string `json:"subtype"`
						} `json:"error"`
					} `json:"error"`
				} `json:"steps"`
			} `json:"data"`
		}
		if err := json.Unmarshal(out, &envelope); err != nil {
			t.Fatalf("invalid batch stdout %s: %v", out, err)
		}
		safe, deletion := envelope.Data.Steps["safe"], envelope.Data.Steps["delete"]
		if len(envelope.Data.Steps) != 2 || !safe.OK || safe.ExitCode != 0 ||
			len(safe.Data.Guides) != 2 || safe.Data.Guides["docs"] == "" || safe.Data.Guides["im"] == "" ||
			deletion.OK || deletion.ExitCode != 10 || deletion.Error.Error.Subtype != "confirmation_required" {
			t.Fatalf("unexpected batch stdout %s", out)
		}
	})
	t.Run("normalized HTTP requests", func(t *testing.T) {
		type request struct {
			Method, URL string
			Params      map[string]any
			Body        map[string]string
		}
		for _, test := range []struct {
			args string
			want request
		}{
			{"next +chat-search --query Project", request{"POST", "/open-apis/im/v2/chats/search", map[string]any{"page_size": 20.0}, map[string]string{"query": "Project"}}},
			{"next +im:messages-send --chat-id oc_test --text hello", request{"POST", "/open-apis/im/v1/messages", map[string]any{"receive_id_type": "chat_id"}, map[string]string{"receive_id": "oc_test", "msg_type": "text", "content": `{"text":"hello"}`}}},
			{"base +record-list --app-token T --table-id tblTest --limit 3", request{"GET", "/open-apis/base/v3/bases/T/tables/tblTest/records?limit=3&offset=0", nil, nil}},
			{"next +base +record-list --app-token=T --table-id tblTest --limit 3", request{"GET", "/open-apis/base/v3/bases/T/tables/tblTest/records?limit=3&offset=0", nil, nil}},
			{"sheets +cells-get --spreadsheet-token T --range 40e8b1!A1:F100", request{"POST", "/open-apis/sheet_ai/v2/spreadsheets/T/tools/invoke_read", nil, map[string]string{"tool_name": "get_cell_ranges", "input": `{"cell_limit":1000000000,"excel_id":"T","max_chars":500000,"ranges":["A1:F100"],"sheet_id":"40e8b1"}`}}},
		} {
			t.Run(test.args, func(t *testing.T) {
				process := exec.Command(os.Args[0], append(strings.Fields(test.args), "--dry-run")...)
				process.Env = append(os.Environ(), "NEXT_PARITY_TEST_ENTRY=batch")
				direct, err := process.CombinedOutput()
				if err != nil {
					t.Fatalf("direct dry-run: %v: %s", err, direct)
				}
				plan, err := json.Marshal([]map[string]string{{"id": "preview", "cmd": "lark-cli " + test.args}})
				if err != nil {
					t.Fatal(err)
				}
				batch := run(t, string(plan), 0, "--dry-run")
				for mode, out := range map[string][]byte{"direct": direct, "batch": batch} {
					var envelope struct {
						DryRun bool `json:"dry_run"`
						Data   struct {
							API         []request
							Description string
						}
					}
					if err := json.Unmarshal(out, &envelope); err != nil || !envelope.DryRun {
						t.Fatalf("%s dry-run: %v: %s", mode, err, out)
					}
					api := envelope.Data.API
					want := test.want
					if mode == "batch" && len(api) == 0 {
						var plan struct {
							Steps []struct{ Preview struct{ API []request } }
						}
						if err := json.Unmarshal([]byte(envelope.Data.Description), &plan); err != nil || len(plan.Steps) != 1 {
							t.Fatalf("invalid child preview: %v: %s", err, out)
						}
						api = plan.Steps[0].Preview.API
					} else if mode == "batch" && want.Params["page_size"] != nil {
						want.Params = map[string]any{"page_size": "20"}
					}
					if !reflect.DeepEqual(api, []request{want}) {
						t.Fatalf("%s request: want %+v, got %s", mode, want, out)
					}
				}
			})
		}
	})
	t.Run("dry-run previews child HTTP request", func(t *testing.T) {
		out := run(t, `{"steps":[
			{"id":"send","args":["im","+messages-send","--chat-id","oc_test","--text","hello"]},
			{"id":"after","args":["im","+messages-reply","--message-id","{{steps.send.data.message_id}}","--text","follow-up"]},
			{"id":"missing","args":["im","+messages-send","--chat-id","oc_test","--text"]}
		]}`, 0, "--dry-run")
		var envelope struct {
			DryRun bool `json:"dry_run"`
			Data   struct {
				API []struct {
					Method string            `json:"method"`
					URL    string            `json:"url"`
					Body   map[string]string `json:"body"`
				} `json:"api"`
				Description string `json:"description"`
			} `json:"data"`
		}
		if err := json.Unmarshal(out, &envelope); err != nil {
			t.Fatalf("invalid batch preview %s: %v", out, err)
		}
		if !envelope.DryRun || len(envelope.Data.API) != 1 ||
			!strings.Contains(envelope.Data.Description, "{{steps.send.data.message_id}}") ||
			!strings.Contains(envelope.Data.Description, `"preview_error":`) {
			t.Fatalf("unexpected batch preview %s", out)
		}
		call := envelope.Data.API[0]
		if call.Method != "POST" || call.URL != "/open-apis/im/v1/messages" ||
			call.Body["receive_id"] != "oc_test" || call.Body["content"] != `{"text":"hello"}` {
			t.Fatalf("unexpected HTTP request preview %+v", call)
		}
	})
}

func TestDistribution(t *testing.T) {
	previous := transport.GetProvider()
	t.Cleanup(func() { transport.Register(previous) })
	Options()
	source := transport.GetProvider().(transport.DistributionProvider)
	ctx := context.Background()
	t.Setenv("FEISHU_NEXT_MANIFEST_URL", "  ")
	if source.ResolveInterceptor(ctx) != nil || !strings.HasPrefix(source.ResolveManifestURL(ctx), "https://github.com/Zhujingxi/feishu-cli-next/releases/") {
		t.Fatal("expected fork manifest with no interceptor")
	}
	t.Setenv("FEISHU_NEXT_MANIFEST_URL", "https://example.test/manifest.json")
	if got := source.ResolveManifestURL(ctx); got != "https://example.test/manifest.json" {
		t.Fatalf("unexpected manifest URL %s", got)
	}
}

func TestPublicImports(t *testing.T) {
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".go" {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			name, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if name == "github.com/larksuite/cli/internal" || strings.HasPrefix(name, "github.com/larksuite/cli/internal/") {
				t.Errorf("%s imports upstream internal package %s", path, name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
