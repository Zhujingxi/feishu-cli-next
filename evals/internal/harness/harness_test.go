package harness

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/model"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

type scriptedProvider struct {
	turns []*model.ChatResponse
	idx   int
}

func (s *scriptedProvider) Name() string { return "scripted" }

func (s *scriptedProvider) Chat(_ context.Context, _ model.ChatRequest) (*model.ChatResponse, error) {
	resp := s.turns[s.idx]
	s.idx++
	return resp, nil
}

func TestReactHarness_DiscoveryExecutionRetrySynthesis(t *testing.T) {
	dir := t.TempDir()
	fakeCLI := filepath.Join(dir, "fake-lark-cli")
	script := `#!/usr/bin/env bash
if [[ "$*" == *"--help"* ]]; then
  echo "Usage: lark-cli calendar +agenda"
  exit 0
fi
if [[ "$*" == *"--bad"* ]]; then
  echo '{"ok":false,"error":{"type":"validation","subtype":"invalid_argument","message":"unknown flag"}}' >&2
  exit 2
fi
echo '{"ok":true,"data":{"events":[{"summary":"Standup"}]}}'
`
	if err := os.WriteFile(fakeCLI, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	prov := &scriptedProvider{
		turns: []*model.ChatResponse{
			{
				ToolCalls: []model.ToolCall{{ID: "1", Name: "run_cli", Arguments: json.RawMessage(`{"command":"lark-cli calendar --help"}`)}},
				Usage:     spec.TokenUsage{InputTokens: 100, OutputTokens: 20, TotalTokens: 120},
			},
			{
				ToolCalls: []model.ToolCall{{ID: "2", Name: "run_cli", Arguments: json.RawMessage(`{"command":"lark-cli calendar +agenda --bad"}`)}},
				Usage:     spec.TokenUsage{InputTokens: 200, OutputTokens: 20, TotalTokens: 220},
			},
			{
				ToolCalls: []model.ToolCall{{ID: "3", Name: "run_cli", Arguments: json.RawMessage(`{"command":"lark-cli calendar +agenda"}`)}},
				Usage:     spec.TokenUsage{InputTokens: 300, OutputTokens: 20, TotalTokens: 320},
			},
			{
				Content: "You have Standup tomorrow.",
				Usage:   spec.TokenUsage{InputTokens: 400, OutputTokens: 30, TotalTokens: 430},
			},
		},
	}

	h, err := New(spec.HarnessConfig{Name: "react", Type: "builtin-react", MaxTurns: 8})
	if err != nil {
		t.Fatal(err)
	}
	res, err := h.Run(context.Background(), RunInput{
		Prompt:   "List meetings",
		WorkDir:  t.TempDir(),
		Target:   spec.TargetConfig{Name: "fake", Binary: fakeCLI},
		Provider: prov,
	})
	if err != nil {
		t.Fatalf("ReactHarness.Run: %v", err)
	}
	if res.FinalAnswer != "You have Standup tomorrow." {
		t.Fatalf("unexpected final answer: %q", res.FinalAnswer)
	}
	if res.Turns != 4 || res.ToolCalls != 3 || res.FailedCalls != 1 {
		t.Fatalf("unexpected counts: turns=%d tools=%d failed=%d", res.Turns, res.ToolCalls, res.FailedCalls)
	}
	if res.Tokens.TotalTokens != 1090 {
		t.Fatalf("expected 1090 total tokens, got %d", res.Tokens.TotalTokens)
	}
	if res.TokensByCat[spec.TurnDiscovery].TotalTokens != 120 ||
		res.TokensByCat[spec.TurnExecution].TotalTokens != 220 ||
		res.TokensByCat[spec.TurnRetry].TotalTokens != 320 ||
		res.TokensByCat[spec.TurnSynthesis].TotalTokens != 430 {
		t.Fatalf("unexpected category breakdown: %+v", res.TokensByCat)
	}
	if res.ToolRecords[1].ErrorType != "validation" || res.ToolRecords[1].ErrorSub != "invalid_argument" {
		t.Fatalf("expected parsed typed error on failed call, got %+v", res.ToolRecords[1])
	}
}

func TestExternalHarness_TelemetryShimAndJSONParsing(t *testing.T) {
	dir := t.TempDir()
	fakeCLI := filepath.Join(dir, "fake-lark-cli")
	if err := os.WriteFile(fakeCLI, []byte("#!/usr/bin/env bash\necho '{\"ok\":true}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeAgent := filepath.Join(dir, "fake-agent")
	agentScript := `#!/usr/bin/env bash
lark-cli calendar --help >/dev/null
lark-cli calendar +agenda >/dev/null
echo '{"final_answer":"Done via external harness","turns":2,"usage":{"input_tokens":500,"output_tokens":50}}'
`
	if err := os.WriteFile(fakeAgent, []byte(agentScript), 0o755); err != nil {
		t.Fatal(err)
	}

	h, err := New(spec.HarnessConfig{
		Name:         "custom-exec",
		Type:         "exec",
		Command:      fakeAgent,
		Args:         []string{"{prompt}"},
		OutputParser: "json",
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := h.Run(context.Background(), RunInput{
		Prompt:  "test",
		WorkDir: t.TempDir(),
		Target:  spec.TargetConfig{Name: "fake", Binary: fakeCLI},
	})
	if err != nil {
		t.Fatalf("ExternalHarness.Run: %v", err)
	}
	if res.FinalAnswer != "Done via external harness" {
		t.Fatalf("unexpected final answer: %q", res.FinalAnswer)
	}
	if res.Tokens.TotalTokens != 550 || res.Turns != 2 {
		t.Fatalf("unexpected tokens/turns: %+v turns=%d", res.Tokens, res.Turns)
	}
	if res.ToolCalls != 2 || res.ToolRecords[0].Category != spec.TurnDiscovery || res.ToolRecords[1].Category != spec.TurnExecution {
		t.Fatalf("unexpected shimmed CLI telemetry: %+v", res.ToolRecords)
	}
}
