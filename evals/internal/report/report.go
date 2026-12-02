package report

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

// GroupKey identifies one arm slice in the aggregated scorecard.
type GroupKey struct {
	Target    string `json:"target"`
	Harness   string `json:"harness"`
	Model     string `json:"model"`
	ModelTier string `json:"model_tier"`
}

// GroupSummary aggregates token-efficiency and capability metrics for one GroupKey.
type GroupSummary struct {
	Key                         GroupKey `json:"key"`
	TotalTrials                 int      `json:"total_trials"`
	SkippedTrials               int      `json:"skipped_trials"`
	PassedTrials                int      `json:"passed_trials"`
	PassRatePct                 float64  `json:"pass_rate_pct"`
	AvgTotalTokens              float64  `json:"avg_total_tokens"`
	DeltaTotalTokensPct         *float64 `json:"delta_total_tokens_pct"`
	AvgMinimalTokens            *float64 `json:"avg_minimal_tokens"`
	AvgToolTokens               *float64 `json:"avg_tool_tokens"`
	DeltaToolTokensPct          *float64 `json:"delta_tool_tokens_pct"`
	ToolTokensPerPass           *float64 `json:"tool_tokens_per_pass"`
	DeltaToolTokensPerPassPct   *float64 `json:"delta_tool_tokens_per_pass_pct"`
	TokensPerPassedTask         float64  `json:"tokens_per_passed_task"` // North-star efficiency metric: total tokens / passed trials
	DeltaTokensPerPassedTaskPct *float64 `json:"delta_tokens_per_passed_task_pct"`
	AvgCLIOutTokens             float64  `json:"avg_cli_output_tokens"` // Pure CLI stdout+stderr token footprint per trial
	AvgDiscTokens               float64  `json:"avg_discovery_tokens"`
	AvgExecTokens               float64  `json:"avg_execution_tokens"`
	AvgRetryTokens              float64  `json:"avg_retry_tokens"`
	AvgSynthTokens              float64  `json:"avg_synthesis_tokens"`
	AvgTurns                    float64  `json:"avg_turns"`
	AvgToolCalls                float64  `json:"avg_tool_calls"`
	AvgFailedCalls              float64  `json:"avg_failed_calls"`
	AvgWallTimeMs               float64  `json:"avg_wall_time_ms"` // Passive diagnostic telemetry only
}

// Scorecard is the structured summary generated from raw TrialResult JSONL records.
type Scorecard struct {
	BaselineTarget          string                    `json:"baseline_target,omitempty"`
	Groups                  []GroupSummary            `json:"groups"`
	ToolTokenDeltaTargetPct float64                   `json:"tool_token_delta_target_pct"`
	PerSuite                map[string][]GroupSummary `json:"per_suite"`
}

// LoadResultsJSONL reads TrialResult records from a JSONL archive.
func LoadResultsJSONL(path string) ([]spec.TrialResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var out []spec.TrialResult
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var tr spec.TrialResult
		if err := json.Unmarshal([]byte(line), &tr); err != nil {
			return nil, fmt.Errorf("parse trial jsonl: %w", err)
		}
		out = append(out, tr)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// BuildScorecard aggregates TrialResults by (Target, Harness, Model, ModelTier).
func BuildScorecard(results []spec.TrialResult, baselineTarget string) *Scorecard {
	sc := &Scorecard{BaselineTarget: baselineTarget, ToolTokenDeltaTargetPct: -50,
		Groups: summarize(results, baselineTarget), PerSuite: map[string][]GroupSummary{}}
	suites := map[string][]spec.TrialResult{}
	for _, trial := range results {
		suites[trial.Suite] = append(suites[trial.Suite], trial)
	}
	for suite, trials := range suites {
		sc.PerSuite[suite] = summarize(trials, baselineTarget)
	}
	return sc
}

func summarize(results []spec.TrialResult, baselineTarget string) []GroupSummary {
	buckets := map[GroupKey][]spec.TrialResult{}
	for _, r := range results {
		k := GroupKey{
			Target:    r.Target,
			Harness:   r.Harness,
			Model:     r.Model,
			ModelTier: r.ModelTier,
		}
		buckets[k] = append(buckets[k], r)
	}
	keys := make([]GroupKey, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].ModelTier != keys[j].ModelTier {
			return keys[i].ModelTier < keys[j].ModelTier
		}
		if keys[i].Model != keys[j].Model {
			return keys[i].Model < keys[j].Model
		}
		if keys[i].Harness != keys[j].Harness {
			return keys[i].Harness < keys[j].Harness
		}
		return keys[i].Target < keys[j].Target
	})

	groups := make([]GroupSummary, 0, len(keys))
	baselines := map[GroupKey]GroupSummary{}
	for _, k := range keys {
		list := buckets[k]
		gs := GroupSummary{Key: k}
		var execCount int
		var totTok, cliOutTok, discTok, execTok, retryTok, synthTok int
		var turns, tools, failed int
		var wall int64
		var minimal, tool int
		hasSplit := true
		for _, r := range list {
			if r.Skipped {
				gs.SkippedTrials++
				continue
			}
			execCount++
			if r.Passed {
				gs.PassedTrials++
			}
			totTok += r.Tokens.TotalTokens
			hasSplit = hasSplit && r.MinimalTokens+r.ToolTokens == r.Tokens.TotalTokens
			minimal += r.MinimalTokens
			tool += r.ToolTokens
			discTok += r.TokensByCat[spec.TurnDiscovery].TotalTokens
			execTok += r.TokensByCat[spec.TurnExecution].TotalTokens
			retryTok += r.TokensByCat[spec.TurnRetry].TotalTokens
			synthTok += r.TokensByCat[spec.TurnSynthesis].TotalTokens
			cliOutTok += cliOutputTokens(r)
			turns += r.Turns
			tools += r.ToolCalls
			failed += r.FailedCalls
			wall += r.WallTimeMs
		}
		gs.TotalTrials = execCount
		if execCount > 0 {
			d := float64(execCount)
			gs.PassRatePct = (float64(gs.PassedTrials) / d) * 100
			gs.AvgTotalTokens = float64(totTok) / d
			if hasSplit {
				gs.AvgMinimalTokens = ratio(minimal, execCount)
				gs.AvgToolTokens = ratio(tool, execCount)
				gs.ToolTokensPerPass = ratio(tool, gs.PassedTrials)
			}
			gs.AvgCLIOutTokens = float64(cliOutTok) / d
			gs.AvgDiscTokens = float64(discTok) / d
			gs.AvgExecTokens = float64(execTok) / d
			gs.AvgRetryTokens = float64(retryTok) / d
			gs.AvgSynthTokens = float64(synthTok) / d
			gs.AvgTurns = float64(turns) / d
			gs.AvgToolCalls = float64(tools) / d
			gs.AvgFailedCalls = float64(failed) / d
			gs.AvgWallTimeMs = float64(wall) / d
			if gs.PassedTrials > 0 {
				gs.TokensPerPassedTask = float64(totTok) / float64(gs.PassedTrials)
			}
		}
		groups = append(groups, gs)
		if k.Target == baselineTarget {
			baselines[k] = gs
		}
	}
	for i := range groups {
		group := &groups[i]
		key := group.Key
		if key.Target == baselineTarget {
			continue
		}
		key.Target = baselineTarget
		base := baselines[key]
		if group.TotalTrials > 0 {
			group.DeltaTotalTokensPct = deltaPct(&base.AvgTotalTokens, &group.AvgTotalTokens)
		}
		if group.PassedTrials > 0 {
			group.DeltaTokensPerPassedTaskPct = deltaPct(&base.TokensPerPassedTask, &group.TokensPerPassedTask)
		}
		group.DeltaToolTokensPct = deltaPct(base.AvgToolTokens, group.AvgToolTokens)
		group.DeltaToolTokensPerPassPct = deltaPct(base.ToolTokensPerPass, group.ToolTokensPerPass)
	}
	return groups
}

func ratio(sum, count int) *float64 {
	if count == 0 {
		return nil
	}
	value := float64(sum) / float64(count)
	return &value
}

func deltaPct(base, candidate *float64) *float64 {
	if base == nil || candidate == nil || *base == 0 {
		return nil
	}
	value := (*candidate - *base) / *base * 100
	return &value
}

func cliOutputTokens(trial spec.TrialResult) int {
	if trial.CLIIOTokens != 0 {
		return trial.CLIIOTokens
	}
	total := 0
	for _, call := range trial.ToolRecords {
		total += call.StdoutEstTk + call.StderrEstTk
	}
	return total
}

// RenderMarkdown produces a token-efficiency-first Markdown A/B report with deltas against BaselineTarget.
func RenderMarkdown(sc *Scorecard, raw []spec.TrialResult) string {
	var sb strings.Builder
	sb.WriteString("# Feishu CLI Evaluation Scorecard (Token Efficiency & Capability)\n\n")

	fmt.Fprintf(&sb, "Primary target: **ΔTool Tok ≤ %.1f%%** versus baseline. Tool tokens are total tokens minus the estimated prompt and final-answer floor. Tool Tok / Pass includes tokens spent on failed trials. Codex turns count completed tool actions and final responses.\n\n", sc.ToolTokenDeltaTargetPct)
	sb.WriteString("## Summary by Target × Harness × Model\n\n")
	const header = " Tier | Model | Harness | Target | Pass Rate | Avg Total Tok | Avg Minimal Tok | Avg Tool Tok | ΔTool Tok | Tool Tok / Pass | ΔTool Tok/Pass | Avg CLI Out Tok | Avg Turns | Avg Failed |\n"
	const divider = "---|---|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n"
	sb.WriteString("|" + header + "|" + divider)
	writeRows := func(groups []GroupSummary, prefix string) {
		for _, g := range groups {
			delta := formatMetric(g.DeltaToolTokensPct, "%+.1f%%")
			perPassDelta := formatMetric(g.DeltaToolTokensPerPassPct, "%+.1f%%")
			if g.Key.Target == sc.BaselineTarget {
				delta, perPassDelta = "baseline", "baseline"
			}
			fmt.Fprintf(&sb, "|%s %s | `%s` | `%s` | **%s** | %.1f%% (%d/%d) | %.0f | %s | %s | %s | %s | %s | %.0f | %.1f | %.1f |\n",
				prefix, g.Key.ModelTier, g.Key.Model, g.Key.Harness, g.Key.Target, g.PassRatePct, g.PassedTrials, g.TotalTrials,
				g.AvgTotalTokens, formatMetric(g.AvgMinimalTokens, "%.0f"), formatMetric(g.AvgToolTokens, "%.0f"), delta,
				formatMetric(g.ToolTokensPerPass, "%.0f"), perPassDelta, g.AvgCLIOutTokens, g.AvgTurns, g.AvgFailedCalls)
		}
	}
	writeRows(sc.Groups, "")
	sb.WriteString("\n## Per-Suite Breakdown\n\n| Suite |" + header + "|---|" + divider)
	suites := make([]string, 0, len(sc.PerSuite))
	for suite := range sc.PerSuite {
		suites = append(suites, suite)
	}
	sort.Strings(suites)
	for _, suite := range suites {
		writeRows(sc.PerSuite[suite], " "+escapePipes(suite)+" |")
	}
	sb.WriteString("\n## Total Token Diagnostics\n\n| Tier | Model | Harness | Target | Tokens/Pass | ΔTok/Pass | ΔTokens | Avg Discovery | Avg Execution | Avg Retry |\n")
	sb.WriteString("|---|---|---|---|---:|---:|---:|---:|---:|---:|\n")
	for _, g := range sc.Groups {
		perPass := "∞"
		perPassDelta := formatMetric(g.DeltaTokensPerPassedTaskPct, "%+.1f%%")
		totalDelta := formatMetric(g.DeltaTotalTokensPct, "%+.1f%%")
		if g.PassedTrials > 0 {
			perPass = fmt.Sprintf("%.0f", g.TokensPerPassedTask)
		}
		if g.Key.Target == sc.BaselineTarget {
			perPassDelta, totalDelta = "baseline", "baseline"
		}
		fmt.Fprintf(&sb, "| %s | `%s` | `%s` | **%s** | %s | %s | %s | %.0f | %.0f | %.0f |\n",
			g.Key.ModelTier, g.Key.Model, g.Key.Harness, g.Key.Target, perPass, perPassDelta, totalDelta,
			g.AvgDiscTokens, g.AvgExecTokens, g.AvgRetryTokens)
	}

	if len(raw) > 0 {
		sb.WriteString("\n## Per-Trial Details\n\n")
		sb.WriteString("| Scenario | Suite | Target | Harness | Model | Status | Total Tokens | Disc / Exec / Retry | CLI Out Tok | Turns | Failed | Notes |\n")
		sb.WriteString("|---|---|---|---|---|---|---:|---|---:|---:|---:|---|\n")
		for _, r := range raw {
			status := "✗ FAIL"
			note := r.Error
			if r.Skipped {
				status = "⊘ SKIP"
				note = r.SkipReason
			} else if r.Passed {
				status = "✓ PASS"
			} else if note == "" {
				var failedChecks []string
				for _, c := range r.Checks {
					if !c.Passed {
						failedChecks = append(failedChecks, c.ID+": "+c.Details)
					}
				}
				note = strings.Join(failedChecks, "; ")
			}
			fmt.Fprintf(&sb, "| `%s` | %s | %s | %s | %s | %s | %d | %d / %d / %d | %d | %d | %d | %s |\n",
				r.ScenarioID, r.Suite, r.Target, r.Harness, r.Model, status,
				r.Tokens.TotalTokens,
				r.TokensByCat[spec.TurnDiscovery].TotalTokens,
				r.TokensByCat[spec.TurnExecution].TotalTokens,
				r.TokensByCat[spec.TurnRetry].TotalTokens,
				cliOutputTokens(r), r.Turns, r.FailedCalls, escapePipes(note),
			)
		}
	}
	return sb.String()
}

func formatMetric(value *float64, format string) string {
	if value == nil {
		return "n/a"
	}
	return fmt.Sprintf(format, *value)
}

func escapePipes(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "|", "\\|"), "\n", " ")
}
