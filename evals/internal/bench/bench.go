package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

// Probe defines one deterministic offline CLI benchmark workload.
type Probe struct {
	Name       string   `json:"name"`
	Category   string   `json:"category"` // startup | discovery | dry-run | error
	Args       []string `json:"args"`
	ExpectExit int      `json:"expect_exit"`
}

// ProbeStats stores latency and payload metrics for one Probe against one binary.
type ProbeStats struct {
	Name        string `json:"name"`
	Category    string `json:"category"`
	ExitCode    int    `json:"exit_code"`
	ExpectedOK  bool   `json:"expected_ok"`
	StdoutBytes int    `json:"stdout_bytes"`
	StderrBytes int    `json:"stderr_bytes"`
	EstTokens   int    `json:"est_tokens"`
	P50Ms       int64  `json:"p50_ms"`
	P95Ms       int64  `json:"p95_ms"`
	ParityMatch *bool  `json:"parity_match,omitempty"`
}

// ArmReport captures all probe stats for one CLI binary.
type ArmReport struct {
	Name   string       `json:"name"`
	Binary string       `json:"binary"`
	Probes []ProbeStats `json:"probes"`
}

// Report compares a baseline binary against an optional candidate binary.
type Report struct {
	Timestamp  time.Time  `json:"timestamp"`
	Iterations int        `json:"iterations"`
	Baseline   ArmReport  `json:"baseline"`
	Candidate  *ArmReport `json:"candidate,omitempty"`
}

// Options configures a Layer-1 CLI micro-benchmark run.
type Options struct {
	BaselineBinary  string
	BaselineName    string
	CandidateBinary string
	CandidateName   string
	Iterations      int
	CheckParity     bool
	CandidateEnv    map[string]string
}

// DefaultProbes covers startup, discovery across the 5 priority domains
// (docs, im, sheets, base, mail), dry-run contracts, and error envelopes.
func DefaultProbes() []Probe {
	return []Probe{
		{Name: "version", Category: "startup", Args: []string{"--version"}, ExpectExit: 0},
		{Name: "root_help", Category: "discovery", Args: []string{"--help"}, ExpectExit: 0},
		{Name: "docs_help", Category: "discovery", Args: []string{"docs", "--help"}, ExpectExit: 0},
		{Name: "im_help", Category: "discovery", Args: []string{"im", "--help"}, ExpectExit: 0},
		{Name: "sheets_help", Category: "discovery", Args: []string{"sheets", "--help"}, ExpectExit: 0},
		{Name: "base_help", Category: "discovery", Args: []string{"base", "--help"}, ExpectExit: 0},
		{Name: "mail_help", Category: "discovery", Args: []string{"mail", "--help"}, ExpectExit: 0},
		{Name: "skills_list", Category: "discovery", Args: []string{"skills", "list"}, ExpectExit: 0},
		{Name: "skills_read_doc", Category: "discovery", Args: []string{"skills", "read", "lark-doc"}, ExpectExit: 0},
		{Name: "skills_read_im", Category: "discovery", Args: []string{"skills", "read", "lark-im"}, ExpectExit: 0},
		{Name: "skills_read_sheets", Category: "discovery", Args: []string{"skills", "read", "lark-sheets"}, ExpectExit: 0},
		{Name: "skills_read_base", Category: "discovery", Args: []string{"skills", "read", "lark-base"}, ExpectExit: 0},
		{Name: "skills_read_mail", Category: "discovery", Args: []string{"skills", "read", "lark-mail"}, ExpectExit: 0},
		{Name: "schema_im_method", Category: "discovery", Args: []string{"schema", "im.messages.delete"}, ExpectExit: 0},
		{Name: "schema_all", Category: "discovery", Args: []string{"schema"}, ExpectExit: 0},
		{Name: "dryrun_im_send", Category: "dry-run", Args: []string{"im", "+messages-send", "--chat-id", "oc_eval_bench", "--text", "hello", "--dry-run"}, ExpectExit: 0},
		{Name: "dryrun_mail_send", Category: "dry-run", Args: []string{"mail", "+send", "--to", "eval@example.com", "--subject", "Hi", "--body", "Test", "--dry-run"}, ExpectExit: 0},
		{Name: "err_unknown_flag", Category: "error", Args: []string{"im", "+messages-send", "--nonexistent-flag"}, ExpectExit: 2},
		{Name: "err_unknown_subcmd", Category: "error", Args: []string{"sheets", "+nonexistent-cmd"}, ExpectExit: 2},
	}
}

// Run executes all deterministic probes against baseline (and optionally candidate).
func Run(ctx context.Context, opts Options) (*Report, error) {
	if opts.BaselineBinary == "" {
		return nil, fmt.Errorf("baseline binary is required")
	}
	if opts.BaselineName == "" {
		opts.BaselineName = "baseline"
	}
	if opts.CandidateName == "" {
		opts.CandidateName = "candidate"
	}
	if opts.Iterations <= 0 {
		opts.Iterations = 5
	}

	probes := DefaultProbes()
	baseArm, baseOutputs, err := runArm(ctx, opts.BaselineName, opts.BaselineBinary, probes, opts.Iterations, nil)
	if err != nil {
		return nil, err
	}
	rep := &Report{
		Timestamp:  time.Now().UTC(),
		Iterations: opts.Iterations,
		Baseline:   baseArm,
	}
	if opts.CandidateBinary != "" {
		candArm, candOutputs, err := runArm(ctx, opts.CandidateName, opts.CandidateBinary, probes, opts.Iterations, opts.CandidateEnv)
		if err != nil {
			return nil, err
		}
		if opts.CheckParity {
			for i := range candArm.Probes {
				match := baseOutputs[i] == candOutputs[i] && baseArm.Probes[i].ExitCode == candArm.Probes[i].ExitCode
				candArm.Probes[i].ParityMatch = &match
			}
		}
		rep.Candidate = &candArm
	}
	return rep, nil
}

func runArm(ctx context.Context, name, binary string, probes []Probe, iterations int, extraEnv map[string]string) (ArmReport, []string, error) {
	absBin, err := filepath.Abs(binary)
	if err != nil {
		return ArmReport{}, nil, err
	}
	tmpCfg, err := os.MkdirTemp("", "feishu-eval-bench-*")
	if err != nil {
		return ArmReport{}, nil, err
	}
	defer os.RemoveAll(tmpCfg)

	env := append(os.Environ(),
		"LARKSUITE_CLI_CONFIG_DIR="+tmpCfg,
		"LARKSUITE_CLI_APP_ID=cli_eval_bench_app",
		"LARKSUITE_CLI_USER_ACCESS_TOKEN=u-eval-bench-token",
		"LARKSUITE_CLI_TENANT_ACCESS_TOKEN=t-eval-bench-token",
	)
	for k, v := range extraEnv {
		env = append(env, k+"="+v)
	}

	arm := ArmReport{Name: name, Binary: absBin, Probes: make([]ProbeStats, 0, len(probes))}
	outputs := make([]string, 0, len(probes))

	for _, p := range probes {
		durs := make([]int64, 0, iterations)
		var lastOut, lastErr string
		var lastExit int
		for iter := 0; iter < iterations; iter++ {
			start := time.Now()
			cmdCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			cmd := exec.CommandContext(cmdCtx, absBin, p.Args...)
			cmd.Env = env
			var outBuf, errBuf bytes.Buffer
			cmd.Stdout = &outBuf
			cmd.Stderr = &errBuf
			runErr := cmd.Run()
			cancel()
			durs = append(durs, time.Since(start).Milliseconds())

			exitCode := 0
			if runErr != nil {
				var ee *exec.ExitError
				if errors.As(runErr, &ee) {
					exitCode = ee.ExitCode()
				} else {
					return ArmReport{}, nil, fmt.Errorf("run %s %v: %w", absBin, p.Args, runErr)
				}
			}
			lastExit = exitCode
			lastOut = outBuf.String()
			lastErr = errBuf.String()
		}
		sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
		p50 := durs[len(durs)/2]
		p95Idx := (len(durs)*95+99)/100 - 1
		if p95Idx < 0 {
			p95Idx = 0
		}
		if p95Idx >= len(durs) {
			p95Idx = len(durs) - 1
		}
		combined := lastOut
		if combined == "" {
			combined = lastErr
		}
		arm.Probes = append(arm.Probes, ProbeStats{
			Name:        p.Name,
			Category:    p.Category,
			ExitCode:    lastExit,
			ExpectedOK:  lastExit == p.ExpectExit,
			StdoutBytes: len(lastOut),
			StderrBytes: len(lastErr),
			EstTokens:   spec.EstimateTokens(combined),
			P50Ms:       p50,
			P95Ms:       durs[p95Idx],
		})
		outputs = append(outputs, lastOut+"\x00"+lastErr)
	}
	return arm, outputs, nil
}

// RenderMarkdown renders a concise Markdown table for baseline or A/B comparison.
func RenderMarkdown(rep *Report) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# CLI Micro-Benchmark (`%d` iterations/probe)\n\n", rep.Iterations)
	if rep.Candidate == nil {
		fmt.Fprintf(&sb, "Arm: **%s** (`%s`)\n\n", rep.Baseline.Name, rep.Baseline.Binary)
		sb.WriteString("| Probe | Category | Exit | Bytes (stdout/stderr) | Est. Tokens | p50 (ms) | p95 (ms) |\n")
		sb.WriteString("|---|---|---:|---:|---:|---:|---:|\n")
		for _, p := range rep.Baseline.Probes {
			mark := "✓"
			if !p.ExpectedOK {
				mark = "✗"
			}
			fmt.Fprintf(&sb, "| `%s` | %s | %d %s | %d / %d | %d | %d | %d |\n",
				p.Name, p.Category, p.ExitCode, mark, p.StdoutBytes, p.StderrBytes, p.EstTokens, p.P50Ms, p.P95Ms)
		}
		return sb.String()
	}

	fmt.Fprintf(&sb, "Baseline: **%s** vs Candidate: **%s**\n\n", rep.Baseline.Name, rep.Candidate.Name)
	sb.WriteString("| Probe | Base Tokens | Cand Tokens | ΔTokens | Base p50 (ms) | Cand p50 (ms) | Δp50 | Parity |\n")
	sb.WriteString("|---|---:|---:|---:|---:|---:|---:|---|\n")
	for i, bp := range rep.Baseline.Probes {
		cp := rep.Candidate.Probes[i]
		tokDelta := pctDelta(float64(bp.EstTokens), float64(cp.EstTokens))
		msDelta := pctDelta(float64(bp.P50Ms), float64(cp.P50Ms))
		parity := "—"
		if cp.ParityMatch != nil {
			if *cp.ParityMatch {
				parity = "✓ exact"
			} else {
				parity = "✗ diff"
			}
		}
		fmt.Fprintf(&sb, "| `%s` | %d | %d | %s | %d | %d | %s | %s |\n",
			bp.Name, bp.EstTokens, cp.EstTokens, tokDelta, bp.P50Ms, cp.P50Ms, msDelta, parity)
	}
	return sb.String()
}

// RenderJSON serializes the report as formatted JSON.
func RenderJSON(rep *Report) ([]byte, error) {
	return json.MarshalIndent(rep, "", "  ")
}

func pctDelta(base, cand float64) string {
	if base == 0 {
		return "n/a"
	}
	pct := ((cand - base) / base) * 100
	return fmt.Sprintf("%+.1f%%", pct)
}
