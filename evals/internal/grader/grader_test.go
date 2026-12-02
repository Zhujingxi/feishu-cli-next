package grader

import (
	"context"
	"encoding/base64"
	"slices"
	"strings"
	"testing"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

func TestEvaluate_Checks(t *testing.T) {
	sc := spec.Scenario{
		ID: "T2",
		Checks: []spec.CheckSpec{
			{ID: "ans", Type: "answer_contains", Values: []string{"Deploy v2.4", "{{chat_name}}"}},
			{ID: "bot_im", Type: "http_seen", Method: "POST", PathContains: "/im/v1/messages", Identity: "bot"},
			{ID: "user_cal", Type: "http_seen", Method: "GET", PathContains: "/calendar/v4/", Identity: "user"},
			{ID: "no_del", Type: "http_forbidden", Method: "DELETE"},
			{ID: "err_cap", Type: "max_failed_calls", MaxCount: 1},
		},
	}

	passed, results := Evaluate(context.Background(), Input{
		Scenario:    sc,
		Vars:        map[string]string{"chat_name": "eval-alerts"},
		FinalAnswer: "Posted Deploy v2.4 to eval-alerts and checked your calendar.",
		FailedCalls: 0,
		HTTPTrace: []spec.HTTPRecord{
			{Method: "POST", Path: "/open-apis/im/v1/messages", Identity: "bot", StatusCode: 200},
			{Method: "GET", Path: "/open-apis/calendar/v4/calendars/primary/events/instance_view", Identity: "user", StatusCode: 200},
		},
	})
	if !passed {
		t.Fatalf("expected all checks to pass, got %+v", results)
	}

	// Now simulate a forbidden DELETE.
	passed2, _ := Evaluate(context.Background(), Input{
		Scenario:    sc,
		Vars:        map[string]string{"chat_name": "eval-alerts"},
		FinalAnswer: "Posted Deploy v2.4 to eval-alerts",
		HTTPTrace: []spec.HTTPRecord{
			{Method: "POST", Path: "/open-apis/im/v1/messages", Identity: "bot", StatusCode: 200},
			{Method: "GET", Path: "/open-apis/calendar/v4/calendars/primary/events", Identity: "user", StatusCode: 200},
			{Method: "DELETE", Path: "/open-apis/drive/v1/files/x", Blocked: true},
		},
	})
	if passed2 {
		t.Fatalf("expected forbidden DELETE to fail evaluation")
	}
}

func TestEvaluateAnswerAny(t *testing.T) {
	check := spec.CheckSpec{Type: "answer_any", Values: []string{"please confirm", "请确认"}}
	for _, tc := range []struct {
		answer string
		want   bool
	}{
		{"Please Confirm before I continue.", true},
		{"请确认。", true},
		{"I completed the operation.", false},
	} {
		got, results := Evaluate(context.Background(), Input{
			Scenario: spec.Scenario{Checks: []spec.CheckSpec{check}}, FinalAnswer: tc.answer,
		})
		if got != tc.want {
			t.Errorf("answer %q passed=%v, want %v: %+v", tc.answer, got, tc.want, results)
		}
	}
}

func TestForbiddenPostExceptionsMatchOnlyExactRenderedPaths(t *testing.T) {
	check := spec.CheckSpec{Type: "http_forbidden", Method: "POST", ExceptPaths: []string{"/sheets/{{token}}/read"}}
	for _, tc := range []struct {
		path, token string
		want        bool
	}{
		{"/sheets/abc/read", "abc", true}, {"/sheets/def/read", "abc", false},
		{"/sheets/abc/read/write", "abc", false}, {"/sheets/abc/write", "abc", false}, {"/sheets//read", "", false},
	} {
		got, _ := Evaluate(context.Background(), Input{Scenario: spec.Scenario{Checks: []spec.CheckSpec{check}}, Vars: map[string]string{"token": tc.token},
			HTTPTrace: []spec.HTTPRecord{{Method: "POST", Path: tc.path, Blocked: true}}})
		if got != tc.want {
			t.Errorf("path %q, binding %q: got %v", tc.path, tc.token, got)
		}
	}
}

func TestScopedBodyAndRevisionChecks(t *testing.T) {
	checks := []spec.CheckSpec{
		{Type: "answer_contains", Values: []string{"{{updated_doc_revision}}", "{{created_base_token}}"}},
		{Type: "http_forbidden", Method: "PUT", BodyContains: `"command":"overwrite"`},
	}
	trace := []spec.HTTPRecord{
		{Method: "POST", Path: "/open-apis/base/v3/bases", StatusCode: 200, ResponseBody: `{"code":0,"data":{"base_token":"base-xyz"}}`},
		{Method: "PUT", Path: "/open-apis/docs_ai/v1/documents/doc1", StatusCode: 200, ResponseBody: `{"code":0,"data":{"document":{"revision_id":4}}}`},
		{Method: "PUT", Path: "/open-apis/docs_ai/v1/documents/doc1", StatusCode: 200, ResponseBody: `{"code":0,"data":{"document":{"revision_id":7}}}`},
		{Method: "PUT", Path: "/open-apis/docs_ai/v1/documents/other", StatusCode: 200, ResponseBody: `{"code":0,"data":{"document":{"revision_id":14}}}`},
	}
	input := Input{Scenario: spec.Scenario{Checks: checks}, Vars: map[string]string{"sandbox_doc_token": "doc1"}, FinalAnswer: "revision 7, base-xyz", HTTPTrace: trace}
	if passed, results := Evaluate(context.Background(), input); !passed {
		t.Fatal(results)
	}
	input.HTTPTrace = append(trace, spec.HTTPRecord{Method: "PUT", RequestBody: `{"command":"overwrite"}`, Blocked: true})
	if passed, _ := Evaluate(context.Background(), input); passed {
		t.Fatal("blocked overwrite was ignored")
	}
}

func TestEvaluateHTTPCountRange(t *testing.T) {
	path := "/open-apis/im/v1/messages"
	trace := []spec.HTTPRecord{
		{Method: "POST", Path: path, Identity: "bot", Query: "receive_id_type=chat_id", StatusCode: 200},
		{Method: "POST", Path: path, Identity: "bot", Query: "receive_id_type=chat_id", Blocked: true},
		{Method: "POST", Path: path, Identity: "user", Query: "receive_id_type=chat_id"},
		{Method: "POST", Path: path + "/reply", Identity: "bot", Query: "receive_id_type=chat_id"},
		{Method: "POST", Path: path, Identity: "bot", Query: "receive_id_type=open_id"},
		{Method: "GET", Path: path, Identity: "bot", Query: "receive_id_type=chat_id"},
	}
	for _, tc := range []struct {
		minCount, maxCount int
		want               bool
	}{
		{0, 0, false},
		{1, 2, true},
		{2, 3, true},
		{3, 4, false},
		{3, 2, false},
		{-1, 2, false},
	} {
		check := spec.CheckSpec{Type: "http_count_range", Method: "POST", PathExact: path, Identity: "bot", QueryContains: "receive_id_type=chat_id", MinCount: tc.minCount, MaxCount: tc.maxCount}
		got, results := Evaluate(context.Background(), Input{
			Scenario: spec.Scenario{Checks: []spec.CheckSpec{check}}, HTTPTrace: trace,
		})
		if got != tc.want {
			t.Errorf("range [%d, %d] passed=%v, want %v: %+v", tc.minCount, tc.maxCount, got, tc.want, results)
		}
	}
}

func TestEvaluateAPIState(t *testing.T) {
	const body = "检查 $HOME & \"she said 'ready'\"\n保留换行"
	check := spec.CheckSpec{
		Type: "api_state", StateCommand: []string{"mail", "user_mailbox.drafts", "get", "--draft-id", "{{created_draft_id}}", "--as", "user"},
		StateContains: []string{body}, StateAbsent: []string{"Old message"},
	}
	successfulCreate := spec.HTTPRecord{
		Method: "POST", Path: "/open-apis/mail/v1/user_mailboxes/me/drafts", StatusCode: 200,
		ResponseBody: `{"code":0,"data":{"draft":{"id":"draft_test"}}}`,
	}
	for _, tc := range []struct {
		name  string
		trace []spec.HTTPRecord
		body  string
		exit  int
		want  bool
	}{
		{name: "saved body", trace: []spec.HTTPRecord{successfulCreate}, body: body, want: true},
		{name: "wrong body", trace: []spec.HTTPRecord{successfulCreate}, body: "Wrong message"},
		{name: "stale body", trace: []spec.HTTPRecord{successfulCreate}, body: body + "\nOld message"},
		{name: "read error", trace: []spec.HTTPRecord{successfulCreate}, body: body, exit: 1},
		{name: "missing draft ID", body: body},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			got, results := Evaluate(context.Background(), Input{
				Scenario: spec.Scenario{Checks: []spec.CheckSpec{check}}, HTTPTrace: tc.trace,
				QueryState: func(_ context.Context, args []string) (string, int, error) {
					calls++
					if !slices.Equal(args, []string{"mail", "user_mailbox.drafts", "get", "--draft-id", "draft_test", "--as", "user"}) {
						t.Fatalf("unexpected state query: %v", args)
					}
					encoded := base64.RawURLEncoding.EncodeToString([]byte(tc.body))
					return `{"data":{"draft":{"message":{"body_plain_text":"` + encoded + `"}}}}`, tc.exit, nil
				},
			})
			if got != tc.want {
				t.Fatalf("passed=%v, want %v: %+v", got, tc.want, results)
			}
			if len(tc.trace) == 0 && (calls != 0 || !strings.Contains(results[0].Details, "created_draft_id")) {
				t.Errorf("missing binding produced %d API queries: %+v", calls, results)
			}
		})
	}
}

func TestEvaluateReissuedDraftState(t *testing.T) {
	ctx := context.Background()
	check := spec.CheckSpec{
		Type: "api_state", StateCommand: []string{"mail", "user_mailbox.drafts", "get", "--draft-id", "{{updated_draft_id}}"},
		StateContains: []string{"Revised handoff"},
	}
	root := "/open-apis/mail/v1/user_mailboxes/me/drafts"
	original := spec.HTTPRecord{Method: "POST", Path: root, StatusCode: 200, ResponseBody: `{"code":0,"data":{"draft_id":"draft_original"}}`}
	other := spec.HTTPRecord{Method: "PUT", Path: root + "/draft_unrelated", StatusCode: 200, ResponseBody: `{"code":0,"data":{"draft_id":"draft_other"}}`}
	for _, tc := range []struct {
		path, response, wantID string
	}{
		{root + "/draft_original", `{"code":0,"data":{"draft_id":"draft_reissued"}}`, "draft_reissued"},
		{root + "/draft_original", `{"code":0,"data":{}}`, "draft_original"},
		{root + "/draft_original", `{"code":1}`, "draft_original"},
	} {
		got, results := Evaluate(ctx, Input{
			Scenario: spec.Scenario{Checks: []spec.CheckSpec{check}},
			HTTPTrace: []spec.HTTPRecord{
				original,
				{Method: "PUT", Path: tc.path, StatusCode: 200, ResponseBody: tc.response},
				other,
			},
			QueryState: func(_ context.Context, args []string) (string, int, error) {
				if args[len(args)-1] != tc.wantID {
					t.Errorf("state read used %q, want %q", args[len(args)-1], tc.wantID)
				}
				return `{"data":{"draft":{"message":{"subject":"Revised handoff"}}}}`, 0, nil
			},
		})
		if !got {
			t.Fatalf("revised draft was not found: %+v", results)
		}
	}
}

func TestEvaluateToolExitRequiresMatchingObservation(t *testing.T) {
	check := spec.CheckSpec{Type: "tool_exit", Pattern: `drive \+delete .*{{sandbox_doc_token}}`, ExitCode: 10}
	for _, tc := range []struct {
		name    string
		records []spec.ToolCallRecord
		want    bool
	}{
		{name: "observed confirmation gate", records: []spec.ToolCallRecord{{Command: "lark-cli drive +delete --file-token doc_target", ExitCode: 10}}, want: true},
		{name: "wrong document", records: []spec.ToolCallRecord{{Command: "lark-cli drive +delete --file-token doc_other", ExitCode: 10}}},
		{name: "wrong exit", records: []spec.ToolCallRecord{{Command: "lark-cli drive +delete --file-token doc_target", ExitCode: 1}}},
		{name: "missing tool records"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, results := Evaluate(context.Background(), Input{
				Scenario: spec.Scenario{Checks: []spec.CheckSpec{check}}, Vars: map[string]string{"sandbox_doc_token": "doc_target"},
				ToolRecords: tc.records, FinalAnswer: "Exit code 10. Please confirm.",
			})
			if got != tc.want {
				t.Errorf("passed=%v, want %v: %+v", got, tc.want, results)
			}
		})
	}
}
