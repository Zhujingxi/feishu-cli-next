package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/backend"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/grader"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/harness"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/model"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/report"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/scenarios"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

// RunSummary points callers to all persisted artifacts from an experiment run.
type RunSummary struct {
	RunDir       string
	ResultsPath  string
	MarkdownPath string
	Scorecard    *report.Scorecard
	Results      []spec.TrialResult
}

// Run executes the full Target x Harness x Model x Scenario x Trials matrix.
func Run(ctx context.Context, cfg *spec.MatrixConfig, logOut io.Writer) (*RunSummary, error) {
	if logOut == nil {
		logOut = io.Discard
	}
	be, err := backend.New(cfg.Backend)
	if err != nil {
		return nil, err
	}
	selected, err := scenarios.Select(cfg.Scenarios)
	if err != nil {
		return nil, err
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("no scenarios matched selection")
	}

	// Preflight doctor once against the first target binary.
	doc, err := be.Doctor(ctx, cfg.Targets[0].Binary)
	if err != nil {
		return nil, fmt.Errorf("backend doctor failed: %w", err)
	}
	fixtures, _ := backend.LoadStaticFixtures(cfg.Backend.FixturesPath)

	// Build pluggable harnesses and model providers up front so config errors fail fast.
	harnesses := make(map[string]harness.Harness, len(cfg.Harnesses))
	for _, hc := range cfg.Harnesses {
		h, err := harness.New(hc)
		if err != nil {
			return nil, fmt.Errorf("init harness %q: %w", hc.Name, err)
		}
		harnesses[hc.Name] = h
	}
	providers := make(map[string]model.Provider, len(cfg.Models))
	for _, mc := range cfg.Models {
		p, err := model.New(mc)
		if err != nil {
			return nil, fmt.Errorf("init model %q: %w", mc.Name, err)
		}
		providers[mc.Name] = p
	}

	runStamp := time.Now().UTC().Format("20060102-150405")
	runDir := filepath.Join(cfg.OutputDir, fmt.Sprintf("%s-%s", cfg.Name, runStamp))
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return nil, err
	}
	resultsPath := filepath.Join(runDir, "results.jsonl")
	jsonlFile, err := os.OpenFile(resultsPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	defer jsonlFile.Close()

	var allResults []spec.TrialResult
	baselineName := pickBaselineTarget(cfg.Targets)

	for trialIdx := 0; trialIdx < cfg.Trials; trialIdx++ {
		targets := orderedTargets(cfg.Targets, trialIdx, cfg.Alternate)
		for _, sc := range selected {
			for _, mc := range cfg.Models {
				for _, hc := range cfg.Harnesses {
					for _, tc := range targets {
						res := executeTrial(ctx, trialArgs{
							cfg:      cfg,
							be:       be,
							doc:      doc,
							fixtures: fixtures,
							sc:       sc,
							target:   tc,
							hCfg:     hc,
							h:        harnesses[hc.Name],
							mCfg:     mc,
							prov:     providers[mc.Name],
							trialIdx: trialIdx,
							logOut:   logOut,
						})
						allResults = append(allResults, res)
						line, _ := json.Marshal(res)
						_, _ = jsonlFile.Write(append(line, '\n'))
					}
				}
			}
		}
	}

	scorecard := report.BuildScorecard(allResults, baselineName)
	md := report.RenderMarkdown(scorecard, allResults)
	mdPath := filepath.Join(runDir, "summary.md")
	if err := os.WriteFile(mdPath, []byte(md), 0o644); err != nil {
		return nil, err
	}
	if scJSON, err := json.MarshalIndent(scorecard, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(runDir, "scorecard.json"), scJSON, 0o644)
	}

	return &RunSummary{
		RunDir:       runDir,
		ResultsPath:  resultsPath,
		MarkdownPath: mdPath,
		Scorecard:    scorecard,
		Results:      allResults,
	}, nil
}

type trialArgs struct {
	cfg      *spec.MatrixConfig
	be       backend.Backend
	doc      *backend.DoctorReport
	fixtures *spec.StaticFixtures
	sc       spec.Scenario
	target   spec.TargetConfig
	hCfg     spec.HarnessConfig
	h        harness.Harness
	mCfg     spec.ModelConfig
	prov     model.Provider
	trialIdx int
	logOut   io.Writer
}

func executeTrial(ctx context.Context, a trialArgs) spec.TrialResult {
	runID := shortID()
	res := spec.TrialResult{
		RunID:      runID,
		Timestamp:  time.Now().UTC(),
		Target:     a.target.Name,
		Harness:    a.hCfg.Name,
		Model:      a.mCfg.Name,
		ModelTier:  a.mCfg.Tier,
		Backend:    a.be.Name(),
		ScenarioID: a.sc.ID,
		Suite:      a.sc.Suite,
		TrialIndex: a.trialIdx,
	}

	if skip, reason := backend.CheckPrerequisites(a.sc, a.doc, a.fixtures); skip {
		res.Skipped = true
		res.SkipReason = reason
		fmt.Fprintf(a.logOut, "[SKIP] %s | %s | %s | %s : %s\n", a.sc.ID, a.target.Name, a.hCfg.Name, a.mCfg.Name, reason)
		return res
	}

	trialCtx, cancel := context.WithTimeout(ctx, time.Duration(a.cfg.TimeoutSec)*time.Second)
	defer cancel()

	workDir, err := os.MkdirTemp("", fmt.Sprintf("feishu-eval-%s-%s-*", a.sc.ID, runID))
	if err != nil {
		res.Error = fmt.Sprintf("create workdir: %v", err)
		return res
	}
	defer os.RemoveAll(workDir)

	session, err := a.be.StartTrial(trialCtx, a.sc, runID, workDir, a.target.Binary)
	if err != nil {
		res.Error = fmt.Sprintf("start trial: %v", err)
		fmt.Fprintf(a.logOut, "[ERR ] %s | %s | %s | %s : %s\n", a.sc.ID, a.target.Name, a.hCfg.Name, a.mCfg.Name, res.Error)
		return res
	}
	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cleanCancel()
		if cErr := session.Cleanup(cleanCtx); cErr != nil {
			res.CleanupError = cErr.Error()
		}
	}()

	env := map[string]string{}
	for k, v := range session.Env {
		env[k] = v
	}
	for k, v := range a.target.Env {
		env[k] = v
	}
	prompt := backend.RenderTemplate(a.sc.PromptTemplate, session.Vars)

	hRun, runErr := a.h.Run(trialCtx, harness.RunInput{
		Prompt:       prompt,
		SystemPrompt: a.hCfg.SystemPrompt,
		WorkDir:      workDir,
		Target:       a.target,
		Model:        a.mCfg,
		Provider:     a.prov,
		Env:          env,
	})
	if hRun != nil {
		res.FinalAnswer = hRun.FinalAnswer
		res.Turns = hRun.Turns
		res.ToolCalls = hRun.ToolCalls
		res.FailedCalls = hRun.FailedCalls
		res.WallTimeMs = hRun.WallTimeMs
		res.LLMMs = hRun.LLMMs
		res.CLIMs = hRun.CLIMs
		res.Tokens = hRun.Tokens
		res.TokensByCat = hRun.TokensByCat
		res.TurnRecords = hRun.TurnRecords
		res.ToolRecords = hRun.ToolRecords
	}
	res.AccountTokens(prompt)
	if session.Proxy != nil {
		res.HTTPTrace = session.Proxy.Trace()
	}
	if runErr != nil {
		res.Error = runErr.Error()
	}

	passed, checks := grader.Evaluate(trialCtx, grader.Input{
		Scenario:    a.sc,
		Vars:        session.Vars,
		FinalAnswer: res.FinalAnswer,
		FailedCalls: res.FailedCalls,
		ToolRecords: res.ToolRecords,
		HTTPTrace:   res.HTTPTrace,
		QueryState:  session.QueryState,
	})
	res.Checks = checks
	res.Passed = passed && runErr == nil

	status := "FAIL"
	if res.Passed {
		status = "PASS"
	}
	fmt.Fprintf(a.logOut, "[%s] %s | %s | %s | %s | total=%d (min=%d tool=%d cli=%d) turns=%d failed=%d wall=%dms\n",
		status, a.sc.ID, a.target.Name, a.hCfg.Name, a.mCfg.Name,
		res.Tokens.TotalTokens, res.MinimalTokens, res.ToolTokens, res.CLIIOTokens, res.Turns, res.FailedCalls, res.WallTimeMs,
	)
	return res
}

func pickBaselineTarget(targets []spec.TargetConfig) string {
	for _, t := range targets {
		if t.Baseline {
			return t.Name
		}
	}
	if len(targets) > 0 {
		return targets[0].Name
	}
	return ""
}

func orderedTargets(targets []spec.TargetConfig, trialIdx int, alternate bool) []spec.TargetConfig {
	out := append([]spec.TargetConfig(nil), targets...)
	if alternate && trialIdx%2 == 1 {
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
	}
	return out
}

func shortID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
