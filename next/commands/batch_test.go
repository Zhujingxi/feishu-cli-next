package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/larksuite/cli/extension/command"
	"github.com/larksuite/cli/extension/command/commandtest"
)

func mustParsePlan(t *testing.T, raw string) batchPlan {
	t.Helper()
	plan, err := parseBatchPlan(raw)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestBatchPlanSpellings(t *testing.T) {
	for _, test := range []struct {
		plan string
		want []string
	}{
		{`[{"id":"a","args":["lark-cli","docs","+fetch","--doc","T"]}]`, []string{"docs", "+fetch", "--doc", "T"}},
		{`{"tasks":[{"id":"a","cmd":"lark-cli im +messages-send --text \"two words\""}]}`, []string{"im", "+messages-send", "--text", "two words"}},
		{`{"commands":[{"id":"a","command":["im","+chat-search"]}]}`, []string{"im", "+chat-search"}},
		{`[{"id":"a","args":"base +record-upsert --json '{\"Priority\":[\"High\"]}'"}]`, []string{"base", "+record-upsert", "--json", `{"Priority":["High"]}`}},
		{`[{"id":"a","command":"x '' a\"b\"'c' a\\ b \"\\\"\\\\\\q\" 'a\\b' \\\nend"}]`, []string{"x", "", "abc", "a b", `"\\q`, `a\b`, "end"}},
	} {
		plan := mustParsePlan(t, test.plan)
		if len(plan.Steps) != 1 || plan.Steps[0].ID != "a" || !slices.Equal(plan.Steps[0].Args, test.want) {
			t.Errorf("%s decoded as %+v, want %q", test.plan, plan.Steps, test.want)
		}
	}
}

func TestBatchRunsFourReadyStepsConcurrently(t *testing.T) {
	plan := mustParsePlan(t, `{"steps":[
		{"id":"one","args":["one"]},{"id":"two","args":["two"]},{"id":"three","args":["three"]},
		{"id":"four","args":["four"]},{"id":"five","args":["five"]}
	]}`)
	started := make(chan string, len(plan.Steps))
	release := make(chan struct{})
	defer close(release)
	done := make(chan batchResult, 1)
	go func() {
		done <- runBatch(context.Background(), plan, true, func(_ context.Context, args []string) stepResult {
			started <- args[0]
			<-release
			return stepResult{OK: true}
		})
	}()
	for range 4 {
		select {
		case id := <-started:
			if id == "five" {
				t.Fatal("fifth subprocess started before a worker was available")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("four ready subprocesses did not start concurrently")
		}
	}
	select {
	case id := <-started:
		t.Fatalf("unexpected fifth subprocess %q", id)
	case <-time.After(50 * time.Millisecond):
	}
	release <- struct{}{}
	select {
	case id := <-started:
		if id != "five" {
			t.Fatalf("queued subprocess = %q", id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("queued subprocess did not start")
	}
	for range 4 {
		release <- struct{}{}
	}
	if summary := (<-done).Summary; summary != (batchSummary{Total: 5, Succeeded: 5}) {
		t.Fatalf("summary = %+v", summary)
	}
}

func TestBatchOrdersAndInterpolatesArgv(t *testing.T) {
	plan := mustParsePlan(t, `{"steps":[
		{"id":"post","depends_on":["fields"],"args":["echo","Created {{steps.add.data.items.0.id}}","{{steps.add.data.items}}","{{steps.add.data.extra}}","{{steps.add.data.count}}"]},
		{"id":"add","args":["records"]},
		{"id":"fields","args":["echo","field output"]}
	]}`)
	if got := plan.Steps[0].DependsOn; !slices.Equal(got, []string{"fields", "add"}) {
		t.Fatalf("resolved dependencies: %v", got)
	}
	var fieldsFinished, addFinished bool
	var mutex sync.Mutex
	result := runBatch(context.Background(), plan, true, func(ctx context.Context, args []string) stepResult {
		outcome := mockChild(ctx, args...)
		mutex.Lock()
		defer mutex.Unlock()
		switch {
		case args[0] == "records":
			addFinished = true
		case args[1] == "field output":
			fieldsFinished = true
		case !fieldsFinished || !addFinished:
			t.Error("post ran before both dependencies had finished")
		}
		return outcome
	})
	if result.Summary != (batchSummary{Total: 3, Succeeded: 3}) {
		t.Fatalf("unexpected result: %+v", result)
	}
	data, ok := result.Steps["post"].Data.(string)
	want := "Created rec 1|[{\"id\":\"rec 1\"}]|{\"count\":2,\"name\":\"a b\"}|9007199254740993\n"
	if !ok || data != want {
		t.Errorf("child args = %q, want %q", data, want)
	}
}

func TestBatchReferenceAliases(t *testing.T) {
	for _, testcase := range []struct {
		name, path, data, want string
	}{
		{"exact alias", "document_id", `{"document_id":"exact","document":{"document_id":"nested"}}`, "exact"},
		{"exact nested path", "document.document_id", `{"document_id":"top","document":{"document_id":"nested"}}`, "nested"},
		{"exact empty", "document_id", `{"document_id":"","document":{"document_id":"nested"}}`, ""},
		{"exact null", "revision_id", `{"revision_id":null,"document":{"revision_id":42}}`, "null"},
		{"document id", "document_id", `{"document":{"document_id":"doc"},"doc_token":"other"}`, "doc"},
		{"document id from token", "document_id", `{"doc_token":"doc"}`, "doc"},
		{"document token", "doc_token", `{"document":{"document_id":"doc"},"document_id":"other"}`, "doc"},
		{"document token from id", "doc_token", `{"document":{"document_id":null},"document_id":"doc"}`, "doc"},
		{"revision", "revision_id", `{"document":{"revision_id":0}}`, "0"},
		{"spreadsheet", "spreadsheet_token", `{"spreadsheet":{"spreadsheet_token":"spreadsheet"},"token":"other"}`, "spreadsheet"},
		{"spreadsheet token", "spreadsheet_token", `{"spreadsheet":{"spreadsheet_token":""},"token":"spreadsheet"}`, "spreadsheet"},
		{"sheets list", "sheet_id", `{"sheets":[{"sheet_id":"sheet"},{"sheet_id":"other"}]}`, "sheet"},
		{"sheet object", "sheet_id", `{"sheets":[],"sheet":{"sheet_id":"sheet"}}`, "sheet"},
		{"table", "table_id", `{"table":{"id":"table","table_id":"other"},"default_table_id":"default"}`, "table"},
		{"table alternate id", "table_id", `{"table":{"table_id":"table"},"default_table_id":"default"}`, "table"},
		{"default table", "table_id", `{"table":{"id":[],"table_id":{}},"default_table_id":"table"}`, "table"},
		{"base", "base_token", `{"base":{"base_token":"base","app_token":"other"}}`, "base"},
		{"base from app token", "base_token", `{"base":{"app_token":"base"},"app":{"app_token":"other"}}`, "base"},
		{"app token from base", "app_token", `{"base":{"base_token":"base"}}`, "base"},
		{"app token", "app_token", `{"app":{"app_token":"base"}}`, "base"},
		{"field", "field_id", `{"field":{"id":"field","field_id":"other"}}`, "field"},
		{"field alternate id", "field_id", `{"field":{"field_id":"field"}}`, "field"},
		{"record id list", "record_id", `{"record_id_list":["record","other"],"record":{"record_id":"nested"}}`, "record"},
		{"record", "record_id", `{"record":{"record_id":"record","id":"other"}}`, "record"},
		{"record alternate id", "record_id", `{"record":{"id":"record"},"records":[{"record_id":"other"}]}`, "record"},
		{"records list", "record_id", `{"records":[{"record_id":"record"}]}`, "record"},
		{"chat", "chat_id", `{"chats":[{"chat_id":"chat"}],"items":[{"chat_id":"other"}]}`, "chat"},
		{"chat item", "chat_id", `{"items":[{"chat_id":"chat"}]}`, "chat"},
		{"message", "message_id", `{"messages":[{"message_id":"message"}]}`, "message"},
		{"message item", "message_id", `{"items":[{"message_id":"message"}],"message":{"message_id":"other"}}`, "message"},
		{"message object", "message_id", `{"message":{"message_id":"message"}}`, "message"},
		{"thread", "thread_id", `{"messages":[{"thread_id":"thread"}]}`, "thread"},
		{"thread item", "thread_id", `{"items":[{"thread_id":"thread"}],"message":{"thread_id":"other"}}`, "thread"},
		{"thread object", "thread_id", `{"message":{"thread_id":"thread"}}`, "thread"},
		{"comment", "comment_id", `{"comment":{"comment_id":"comment"}}`, "comment"},
		{"exact item", "items.0.chat_id", `{"items":[{"chat_id":"exact"}],"chats":[{"chat_id":"fallback"}]}`, "exact"},
		{"items to chats", "items.0.chat_id", `{"chats":[{"chat_id":"chat"}],"messages":[{"chat_id":"other"}]}`, "chat"},
		{"items to messages", "items.1.message_id", `{"chats":[{},{}],"messages":[{"message_id":"other"},{"message_id":"message"}]}`, "message"},
		{"items to records", "items.0.record_id", `{"messages":[{}],"records":[{"record_id":"record"}]}`, "record"},
		{"null item field", "items.0.optional", `{"records":[{"optional":null}]}`, "null"},
	} {
		t.Run(testcase.name, func(t *testing.T) {
			outcome := parseStepOutput([]byte(`{"ok":true,"data":`+testcase.data+`}`), nil, nil, false)
			reference := "{{steps.source.data." + testcase.path + "}}"
			args, err := resolveStepArgs([]string{"echo", reference}, map[string]stepResult{"source": outcome})
			if err != nil || !slices.Equal(args, []string{"echo", testcase.want}) {
				t.Fatalf("resolved %s to %q, %v, want %q", reference, args, err, testcase.want)
			}
		})
	}
}

func TestBatchItemsFallbackRequiresAbsentItems(t *testing.T) {
	outcome := parseStepOutput([]byte(`{"ok":true,"data":{"items":[],"chats":[{"chat_id":"chat"}]}}`), nil, nil, false)
	_, err := resolveStepArgs([]string{"echo", "{{steps.source.data.items.0.chat_id}}"}, map[string]stepResult{"source": outcome})
	if err == nil || !strings.Contains(err.Error(), `available top-level keys ["chats" "items"]`) {
		t.Fatalf("expected missing item with available keys, got %v", err)
	}
}

func TestBatchChainsJQOutput(t *testing.T) {
	for _, testcase := range []struct {
		name, stdout, reference, wantData, wantArg string
	}{
		{"array", "[\n  {\"id\":\"rec\"}\n]\n", "data.0.id", `[{"id":"rec"}]`, "rec"},
		{"JSON string", "\"chat\"\n", "data", `"chat"`, "chat"},
		{"raw string", "oc_chat\n", "data", `"oc_chat"`, "oc_chat"},
		{"raw multiline string", "one\ntwo\n\n", "data", `"one\ntwo\n"`, "one\ntwo\n"},
		{"raw empty string", "\n", "data", `""`, ""},
		{"number", "9007199254740993\n", "data", `9007199254740993`, "9007199254740993"},
		{"boolean", "false\n", "data", `false`, "false"},
		{"object", "{\"thread_id\":\"thread\"}\n", "data.thread_id", `{"thread_id":"thread"}`, "thread"},
		{"object with status", "{\"ok\":false,\"chat_id\":\"chat\"}\n", "data.chat_id", `{"chat_id":"chat","ok":false}`, "chat"},
		{"full envelope", "{\"ok\":true,\"data\":{\"chat_id\":\"chat\"}}\n", "data.chat_id", `{"chat_id":"chat"}`, "chat"},
	} {
		t.Run(testcase.name, func(t *testing.T) {
			plan := mustParsePlan(t, `{"steps":[
				{"id":"consumer","args":["echo","value","{{steps.source.`+testcase.reference+`}}"]},
				{"id":"source","args":["jq-fixture","--jq","."]}
			]}`)
			result := runBatch(context.Background(), plan, true, func(ctx context.Context, args []string) stepResult {
				if args[0] == "jq-fixture" {
					return parseStepOutput([]byte(testcase.stdout), nil, nil, childUsesJQ(args))
				}
				return mockChildArgs(ctx, args)
			})
			source := result.Steps["source"]
			data, err := json.Marshal(source.Data)
			if err != nil || !source.OK || source.ExitCode != 0 || string(data) != testcase.wantData {
				t.Fatalf("source status = %+v, data = %s, marshal error = %v", source, data, err)
			}
			consumer := result.Steps["consumer"]
			if !consumer.OK || consumer.ExitCode != 0 || consumer.Data != "value|"+testcase.wantArg+"\n" {
				t.Fatalf("consumer result = %+v, want echoed argument %q", consumer, testcase.wantArg)
			}
		})
	}
}

func TestBatchDetectsChildJQFlag(t *testing.T) {
	for _, testcase := range []struct {
		args []string
		want bool
	}{
		{[]string{"--jq", ".data"}, true},
		{[]string{"--jq=.data"}, true},
		{[]string{"-q", ".data"}, true},
		{[]string{"-q=.data"}, true},
		{[]string{"-q.data"}, true},
		{[]string{"--jq=.data", "--jq="}, false},
		{[]string{"--", "--jq", ".data"}, false},
	} {
		if got := childUsesJQ(testcase.args); got != testcase.want {
			t.Errorf("childUsesJQ(%q) = %t, want %t", testcase.args, got, testcase.want)
		}
	}
}

func TestBatchPreview(t *testing.T) {
	t.Setenv(batchChildEnvName, "")
	args := &batchArgs{Plan: `{"steps":[
		{"id":"after","args":["echo","{{steps.before.data.items.0.id}}"]},
		{"id":"before","args":["next","im","+messages-send","--chat-id","oc_test","--text","hello"]},
		{"id":"already","args":["im","+messages-send","--dry-run=false"]}
	]}`, StopOnError: true}
	ctx := context.Background()
	if err := prepareBatch(ctx, command.CommandContext{}, args); err != nil {
		t.Fatal(err)
	}
	preview := buildBatchPreview(ctx, args, func(_ context.Context, argv []string) stepResult {
		want := []string{"next", "im", "--dry-run=true", "+messages-send", "--chat-id", "oc_test", "--text", "hello"}
		if !slices.Equal(argv, want) {
			t.Fatalf("preview invoked unexpected child %q", argv)
		}
		return parseStepOutput([]byte(`{"ok":true,"dry_run":true,"data":{"api":[
			{"method":"POST","url":"/open-apis/im/v1/messages","params":{"receive_id_type":"chat_id"},
			 "body":{"receive_id":"oc_test","content":"{\"text\":\"hello\"}"}}
		]}}`), nil, nil, false)
	})
	view := command.InspectDryRun(preview)
	var plan struct {
		batchPlan
		StopOnError bool `json:"stop_on_error"`
	}
	if err := json.Unmarshal([]byte(view.Description), &plan); err != nil {
		t.Fatalf("preview is not a plan: %v", err)
	}
	if !plan.StopOnError || len(plan.Steps) != 3 ||
		!slices.Equal(plan.Steps[0].DependsOn, []string{"before"}) ||
		!slices.Equal(plan.Steps[1].Args, args.prepared.Steps[1].Args) ||
		!strings.Contains(plan.Steps[0].Args[1], "{{steps.before.data.") {
		t.Fatalf("unexpected preview %+v", view)
	}
	if len(view.Requests) != 1 {
		t.Fatalf("preview requests = %+v", view.Requests)
	}
	request := view.Requests[0]
	body, _ := request.Body.(map[string]any)
	if request.Method != "POST" || request.Path != "/open-apis/im/v1/messages" ||
		request.Query["receive_id_type"] != "chat_id" || body["receive_id"] != "oc_test" ||
		body["content"] != `{"text":"hello"}` {
		t.Fatalf("unexpected request preview %+v", request)
	}
}

func TestBatchConfirmationBlocksAllDescendants(t *testing.T) {
	for _, stopOnError := range []bool{true, false} {
		t.Run(fmt.Sprint(stopOnError), func(t *testing.T) {
			plan := mustParsePlan(t, `{"steps":[
				{"id":"confirm","args":["confirm"]},
				{"id":"child","args":["unexpected"],"depends_on":["confirm"]},
				{"id":"grandchild","args":["unexpected","{{steps.child.data}}"]},
				{"id":"independent","args":["echo","finished"]}
			]}`)
			result := runBatch(context.Background(), plan, stopOnError, func(ctx context.Context, args []string) stepResult {
				if args[0] == "unexpected" || slices.Contains(args, "--yes") {
					t.Errorf("unexpected child invocation %q", args)
				}
				return mockChild(ctx, args...)
			})
			confirmation := result.Steps["confirm"]
			payload, err := json.Marshal(confirmation.Error)
			if err != nil {
				t.Fatal(err)
			}
			want := `{"error":{"action":"delete record","hint":"add --yes to confirm","type":"confirmation"},"identity":"bot","ok":false}`
			if confirmation.OK || confirmation.ExitCode != 10 || string(payload) != want {
				t.Fatalf("confirmation result = %+v, payload = %s", confirmation, payload)
			}
			for _, id := range []string{"child", "grandchild"} {
				outcome := result.Steps[id]
				failure, ok := outcome.Error.(stepFailure)
				if !ok || outcome.OK || outcome.ExitCode != -1 || failure.Type != "confirmation_required" || failure.Dependency != "confirm" {
					t.Errorf("%s = %+v", id, outcome)
				}
			}
			if !result.confirmationRequired || result.Summary != (batchSummary{Total: 4, Succeeded: 1, Failed: 3}) {
				t.Errorf("summary = %+v, confirmation required = %t", result.Summary, result.confirmationRequired)
			}
		})
	}
}

func TestBatchOrdinaryFailures(t *testing.T) {
	for _, stopOnError := range []bool{true, false} {
		t.Run(fmt.Sprint(stopOnError), func(t *testing.T) {
			plan := mustParsePlan(t, `{"steps":[
				{"id":"bad","args":["fail"]},
				{"id":"after","args":["echo","continued"],"depends_on":["bad"]},
				{"id":"missing","args":["echo","{{steps.good.data.nope}}"]},
				{"id":"good","args":["records"]}
			]}`)
			result := runBatch(context.Background(), plan, stopOnError, mockChildArgs)
			if result.confirmationRequired {
				t.Error("ordinary child failure requested confirmation")
			}
			failed := result.Steps["bad"]
			if failed.OK || failed.ExitCode != 7 || failed.Error != "child error\n" {
				t.Errorf("failed process = %+v", failed)
			}
			if actual := result.Steps["after"].OK; actual == stopOnError {
				t.Errorf("after failure = %+v with stop-on-error=%t", result.Steps["after"], stopOnError)
			}
			missing := result.Steps["missing"]
			failure, ok := missing.Error.(stepFailure)
			if !ok || missing.ExitCode != -1 || failure.Type != "validation" ||
				!strings.Contains(failure.Message, "{{steps.good.data.nope}}") ||
				!strings.Contains(failure.Message, `available top-level keys ["count" "extra" "items"]`) {
				t.Errorf("missing interpolation = %+v", missing)
			}
		})
	}
}

func TestBatchRejectsInvalidPlans(t *testing.T) {
	for _, testcase := range []struct {
		name, plan, want string
	}{
		{"empty", `{"steps":[]}`, "at least one step"},
		{"trailing", `{"steps":[]} {}`, "exactly one JSON object"},
		{"unexpected field", `{"steps":[{"id":"foo","args":["echo"],"dependsOn":["bar"]}]}`, `unknown field "dependsOn"`},
		{"unknown wrapper field", `{"tasks":[],"extra":true}`, `unknown field "extra"`},
		{"conflicting steps", `{"steps":null,"tasks":[]}`, "only one of steps"},
		{"conflicting wrapper aliases", `{"tasks":[],"commands":[]}`, "only one of steps"},
		{"conflicting args", `[{"id":"a","args":["docs"],"command":"im"}]`, "only one of args"},
		{"conflicting command aliases", `[{"id":"a","cmd":null,"command":"im"}]`, "only one of args"},
		{"unclosed single quote", `[{"id":"a","cmd":"docs 'open"}]`, "unclosed quote"},
		{"unclosed double quote", `[{"id":"a","args":"docs \"open"}]`, "unclosed quote"},
		{"dangling backslash", `[{"id":"a","command":"docs \\"}]`, "trailing backslash"},
		{"whitespace command", `[{"id":"a","cmd":"   "}]`, "requires a command"},
		{"only executable", `[{"id":"a","args":["lark-cli"]}]`, "requires a command"},
		{"nested executable", `[{"id":"a","cmd":"lark-cli next +batch"}]`, "nested +batch"},
		{"duplicate", `{"steps":[{"id":"s","args":["x"]},{"id":"s","args":["y"]}]}`, "duplicate step ID"},
		{"unknown", `{"steps":[{"id":"s","args":["x","{{steps.other.data}}"]}]}`, `unknown step "other"`},
		{"bad reference", `{"steps":[{"id":"s","args":["x","{{steps.other.data.}}"]}]}`, "invalid step reference"},
		{"cycle", `{"steps":[{"id":"a","args":["x","{{steps.b.data}}"]},{"id":"b","args":["x"],"depends_on":["a"]}]}`, "dependency cycle"},
		{"nested", `{"steps":[{"id":"s","args":["next","+batch","--plan","{}"]}]}`, "nested +batch"},
		{"nested mount", `{"steps":[{"id":"s","args":["--profile","demo","application","+batch"]}]}`, "nested +batch"},
	} {
		t.Run(testcase.name, func(t *testing.T) {
			_, err := parseBatchPlan(testcase.plan)
			if err == nil || !strings.Contains(err.Error(), testcase.want) {
				t.Errorf("parse error = %v, want %q", err, testcase.want)
			}
		})
	}
}

func TestBatchRejectsInterpolatedControlFlagsAndRecursion(t *testing.T) {
	for _, testcase := range []struct {
		args  []string
		value string
		want  string
	}{
		{[]string{"next", "{{steps.a.data}}"}, "+batch", "nested +batch"},
		{[]string{"mail", "+send", "{{steps.a.data}}"}, "--confirm-send=true", "must be written explicitly"},
		{[]string{"drive", "delete", "--{{steps.a.data}}"}, "yes", "--yes must be written explicitly"},
	} {
		_, err := resolveStepArgs(testcase.args, map[string]stepResult{"a": {Data: testcase.value}})
		if err == nil || !strings.Contains(err.Error(), testcase.want) {
			t.Errorf("%q: error = %v, want %q", testcase.args, err, testcase.want)
		}
	}
	args, err := resolveStepArgs([]string{"im", "+messages-send", "--text={{steps.a.data}}"}, map[string]stepResult{"a": {Data: "--yes"}})
	if err != nil || args[2] != "--text=--yes" {
		t.Errorf("interpolated explicit value = %q, %v", args, err)
	}
}

func TestBatchChildMarkerRejectsReentry(t *testing.T) {
	t.Setenv(batchChildEnvName, "1")
	_, err := commandtest.Preview(context.Background(), commandtest.New(t), command.IdentityUser,
		batchDefinition(), &batchArgs{Plan: `{"steps":[{"id":"child","args":["version"]}]}`})
	if command.SnapshotFailure(err).Type != "validation" || !strings.Contains(err.Error(), "nested +batch") {
		t.Fatalf("batch reentry = %v", err)
	}
}

func mockChildArgs(ctx context.Context, args []string) stepResult {
	return mockChild(ctx, args...)
}

func mockChild(ctx context.Context, args ...string) stepResult {
	child := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestBatchChildProcess$", "--"}, args...)...)
	return runChild(child, append(os.Environ(), "LARK_BATCH_TEST_CHILD=1", "GORACE=atexit_sleep_ms=0"))
}

func TestBatchChildProcess(t *testing.T) {
	if os.Getenv("LARK_BATCH_TEST_CHILD") != "1" {
		return
	}
	delimiter := slices.Index(os.Args, "--")
	if delimiter == -1 || delimiter+1 == len(os.Args) {
		os.Exit(99)
	}
	args := os.Args[delimiter+1:]
	switch args[0] {
	case "records":
		fmt.Println(`{"ok":true,"identity":"bot","data":{"items":[{"id":"rec 1"}],"extra":{"count":2,"name":"a b"},"count":9007199254740993}}`)
	case "echo":
		fmt.Println(strings.Join(args[1:], "|"))
	case "confirm":
		fmt.Fprintln(os.Stderr, `{"ok":false,"identity":"bot","error":{"type":"confirmation","action":"delete record","hint":"add --yes to confirm"}}`)
		os.Exit(10)
	case "fail":
		fmt.Fprintln(os.Stderr, "child error")
		os.Exit(7)
	default:
		os.Exit(99)
	}
	os.Exit(0)
}
