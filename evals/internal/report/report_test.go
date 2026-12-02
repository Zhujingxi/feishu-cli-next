package report

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

func TestBuildScorecardAndRenderMarkdown(t *testing.T) {
	results := []spec.TrialResult{
		{
			Target: "upstream", Harness: "react", Model: "mini", ModelTier: "small",
			ScenarioID: "D1", Suite: "single-domain", Passed: true,
			Turns: 4, ToolCalls: 3, FailedCalls: 1,
			Tokens:      spec.TokenUsage{TotalTokens: 10000},
			TokensByCat: map[spec.TurnCategory]spec.TokenUsage{spec.TurnDiscovery: {TotalTokens: 6000}},
			ToolRecords: []spec.ToolCallRecord{{StdoutEstTk: 2400}},
		},
		{
			Target: "next", Harness: "react", Model: "mini", ModelTier: "small",
			ScenarioID: "D1", Suite: "single-domain", Passed: true,
			Turns: 2, ToolCalls: 1, FailedCalls: 0,
			Tokens:      spec.TokenUsage{TotalTokens: 4000},
			TokensByCat: map[spec.TurnCategory]spec.TokenUsage{spec.TurnDiscovery: {TotalTokens: 1000}},
			ToolRecords: []spec.ToolCallRecord{{StdoutEstTk: 800}},
		},
	}

	sc := BuildScorecard(results, "upstream")
	if len(sc.Groups) != 2 {
		t.Fatalf("expected 2 groups, got %d", len(sc.Groups))
	}
	md := RenderMarkdown(sc, results)
	if !strings.Contains(md, "-60.0%") || !strings.Contains(md, "Tokens/Pass") || !strings.Contains(md, "Avg CLI Out Tok") {
		t.Fatalf("expected token efficiency columns and -60%% delta in markdown:\n%s", md)
	}
}

func TestSuiteScorecardBaselineAndDenominators(t *testing.T) {
	trial := func(target, suite string, overhead int, pass bool) spec.TrialResult {
		return spec.TrialResult{Target: target, Harness: "codex", Model: "sol", ModelTier: "low", Suite: suite,
			Passed: pass, MinimalTokens: 10, ToolTokens: overhead, CLIIOTokens: 8,
			Tokens: spec.TokenUsage{TotalTokens: 10 + overhead}, Turns: 3, FailedCalls: 1}
	}
	skipped := trial("next", "single-domain", 999, true)
	skipped.Skipped = true
	results := []spec.TrialResult{
		trial("baseline", "single-domain", 100, true), trial("baseline", "large-payload", 300, true),
		trial("next", "single-domain", 0, true), trial("next", "large-payload", 200, false), skipped,
	}
	sc := BuildScorecard(results, "baseline")
	overall := sc.Groups[1]
	if overall.PassRatePct != 50 || overall.SkippedTrials != 1 || overall.AvgTotalTokens != 110 ||
		*overall.AvgMinimalTokens != 10 || *overall.AvgToolTokens != 100 || *overall.DeltaToolTokensPct != -50 ||
		*overall.ToolTokensPerPass != 200 || *overall.DeltaToolTokensPerPassPct != 0 ||
		overall.AvgCLIOutTokens != 8 || overall.AvgTurns != 3 || overall.AvgFailedCalls != 1 {
		t.Fatalf("overall: %+v", overall)
	}
	success := sc.PerSuite["single-domain"][1]
	failure := sc.PerSuite["large-payload"][1]
	if *success.DeltaToolTokensPct != -100 || *success.DeltaToolTokensPerPassPct != -100 || *success.ToolTokensPerPass != 0 ||
		failure.PassedTrials != 0 || failure.ToolTokensPerPass != nil || failure.DeltaToolTokensPerPassPct != nil {
		t.Fatalf("suite metrics: %+v", sc.PerSuite)
	}
	md := RenderMarkdown(sc, results)
	for _, label := range []string{"Pass Rate", "Avg Total Tok", "Avg Minimal Tok", "Avg Tool Tok", "ΔTool Tok", "Tool Tok / Pass", "ΔTool Tok/Pass",
		"Avg CLI Out Tok", "Avg Turns", "Avg Failed", "Per-Suite Breakdown", "-100.0%", "≤ -50.0%", "| large-payload |", "| single-domain |"} {
		if !strings.Contains(md, label) {
			t.Errorf("missing %q in Markdown", label)
		}
	}
	raw, err := json.Marshal(sc)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{`"per_suite":`, `"tool_token_delta_target_pct":-50`, `"delta_tool_tokens_pct":-50`, `"tool_tokens_per_pass":null`, `"delta_tool_tokens_per_pass_pct":0`} {
		if !strings.Contains(string(raw), value) {
			t.Errorf("missing %s in JSON", value)
		}
	}
}

func TestTokenFloorAndCLIAccounting(t *testing.T) {
	trial := spec.TrialResult{FinalAnswer: "完成", Tokens: spec.TokenUsage{TotalTokens: 100},
		ToolRecords: []spec.ToolCallRecord{{StdoutEstTk: 12, StderrEstTk: 5}, {StderrEstTk: 13}}}
	trial.AccountTokens("read")
	if trial.MinimalTokens != 5 || trial.ToolTokens != 95 || trial.CLIIOTokens != 30 {
		t.Fatal(trial)
	}
	trial.Tokens.TotalTokens = 2
	trial.AccountTokens("read")
	if trial.MinimalTokens != 2 || trial.ToolTokens != 0 || trial.CLIIOTokens != 30 {
		t.Fatal(trial)
	}
}

func TestUnmeasuredTokenDeltas(t *testing.T) {
	trials := []spec.TrialResult{
		{Target: "base", Tokens: spec.TokenUsage{TotalTokens: 7}, ToolRecords: []spec.ToolCallRecord{{StdoutEstTk: 3}}},
		{Target: "next", MinimalTokens: 2, ToolTokens: 3, Tokens: spec.TokenUsage{TotalTokens: 5}},
	}
	sc := BuildScorecard(trials, "base")
	if sc.Groups[0].AvgToolTokens != nil || sc.Groups[1].DeltaToolTokensPct != nil || sc.Groups[0].AvgCLIOutTokens != 3 {
		t.Fatal(sc.Groups)
	}
	trials[0].MinimalTokens = 7
	if BuildScorecard(trials, "base").Groups[1].DeltaToolTokensPct != nil {
		t.Fatal("computed a percentage against a zero baseline")
	}
}
