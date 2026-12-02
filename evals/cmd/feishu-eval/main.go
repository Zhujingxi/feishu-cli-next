package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/backend"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/bench"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/coverage"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/harness"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/model"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/report"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/runner"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/scenarios"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}
	ctx := context.Background()
	var err error
	switch os.Args[1] {
	case "doctor":
		err = cmdDoctor(ctx, os.Args[2:])
	case "seed-static":
		err = cmdSeedStatic(ctx, os.Args[2:])
	case "sweep":
		err = cmdSweep(ctx, os.Args[2:])
	case "list-scenarios":
		err = cmdListScenarios(os.Args[2:])
	case "bench":
		err = cmdBench(ctx, os.Args[2:])
	case "coverage":
		err = cmdCoverage(ctx, os.Args[2:])
	case "run":
		err = cmdRun(ctx, os.Args[2:])
	case "report":
		err = cmdReport(os.Args[2:])
	case "-h", "--help", "help":
		printUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n\n", os.Args[1])
		printUsage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Printf(`feishu-eval — Modular evaluation framework for lark-cli / feishu-cli-next

Subcommands:
  doctor           Verify test Feishu org auth, scopes, and static fixtures
  seed-static      Seed immutable read-only fixtures once in the test Feishu org
  sweep            Clean up orphaned eval-* resources in the test Feishu org
  list-scenarios   List built-in and custom YAML evaluation scenarios
  bench            Run Layer-1 $0 CLI micro-benchmark (latency, tokens, parity)
  coverage         Auto-discover ALL leaf commands and verify 100%% function coverage
  run              Run modular experiment matrix (Targets x Harnesses x Models x Scenarios)
  report           Render Markdown/JSON A/B scorecard from a results.jsonl file

Registered harnesses: %s
Registered providers: %s
`, strings.Join(harness.RegisteredHarnesses(), ", "), strings.Join(model.RegisteredProviders(), ", "))
}

func cmdDoctor(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	binary := fs.String("binary", "../lark-cli", "path to lark-cli binary")
	cfgDir := fs.String("config-dir", "~/.lark-cli-eval", "isolated LARKSUITE_CLI_CONFIG_DIR for test org")
	profile := fs.String("profile", "", "optional lark-cli profile")
	fixtures := fs.String("fixtures", "fixtures.local.json", "static fixtures JSON path")
	_ = fs.Parse(args)

	be := backend.NewLiveBackend(spec.BackendConfig{
		Type:         "live",
		ConfigDir:    *cfgDir,
		Profile:      *profile,
		FixturesPath: *fixtures,
	})
	rep, err := be.Doctor(ctx, *binary)
	if err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(raw))
	return nil
}

func cmdSeedStatic(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("seed-static", flag.ExitOnError)
	binary := fs.String("binary", "../lark-cli", "path to lark-cli binary")
	cfgDir := fs.String("config-dir", "~/.lark-cli-eval", "isolated LARKSUITE_CLI_CONFIG_DIR for test org")
	profile := fs.String("profile", "", "optional lark-cli profile")
	out := fs.String("out", "fixtures.local.json", "output static fixtures JSON path")
	_ = fs.Parse(args)

	be := backend.NewLiveBackend(spec.BackendConfig{
		Type:         "live",
		ConfigDir:    *cfgDir,
		Profile:      *profile,
		FixturesPath: *out,
	})
	fx, err := be.SeedStatic(ctx, *binary, *out)
	if err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(fx, "", "  ")
	fmt.Printf("Seeded static fixtures to %s:\n%s\n", *out, string(raw))
	return nil
}

func cmdSweep(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("sweep", flag.ExitOnError)
	binary := fs.String("binary", "../lark-cli", "path to lark-cli binary")
	cfgDir := fs.String("config-dir", "~/.lark-cli-eval", "isolated LARKSUITE_CLI_CONFIG_DIR for test org")
	profile := fs.String("profile", "", "optional lark-cli profile")
	_ = fs.Parse(args)

	be := backend.NewLiveBackend(spec.BackendConfig{
		Type:      "live",
		ConfigDir: *cfgDir,
		Profile:   *profile,
	})
	rep, err := be.Sweep(ctx, *binary, time.Hour)
	if err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(raw))
	return nil
}

func cmdListScenarios(args []string) error {
	fs := flag.NewFlagSet("list-scenarios", flag.ExitOnError)
	suite := fs.String("suite", "", "filter by suite")
	domain := fs.String("domain", "", "filter by domain")
	custom := fs.String("custom", "", "comma-separated custom YAML scenario files")
	_ = fs.Parse(args)

	sel := spec.ScenarioSelection{}
	if *suite != "" {
		sel.Suites = strings.Split(*suite, ",")
	}
	if *domain != "" {
		sel.Domains = strings.Split(*domain, ",")
	}
	if *custom != "" {
		sel.CustomFiles = strings.Split(*custom, ",")
	}
	list, err := scenarios.Select(sel)
	if err != nil {
		return err
	}
	fmt.Printf("%-5s %-15s %-22s %s\n", "ID", "SUITE", "DOMAINS", "TITLE")
	for _, sc := range list {
		fmt.Printf("%-5s %-15s %-22s %s\n", sc.ID, sc.Suite, strings.Join(sc.Domains, ","), sc.Title)
	}
	return nil
}

func cmdBench(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("bench", flag.ExitOnError)
	baseline := fs.String("baseline", "../lark-cli", "baseline CLI binary path")
	baseName := fs.String("baseline-name", "upstream", "baseline arm label")
	candidate := fs.String("candidate", "", "optional candidate CLI binary path for A/B comparison")
	candName := fs.String("candidate-name", "next", "candidate arm label")
	iters := fs.Int("iterations", 5, "iterations per probe")
	parity := fs.Bool("check-parity", false, "assert byte-for-byte stdout/stderr/exit parity")
	jsonOut := fs.String("json-out", "", "optional path to save raw JSON report")
	_ = fs.Parse(args)

	rep, err := bench.Run(ctx, bench.Options{
		BaselineBinary:  *baseline,
		BaselineName:    *baseName,
		CandidateBinary: *candidate,
		CandidateName:   *candName,
		Iterations:      *iters,
		CheckParity:     *parity,
	})
	if err != nil {
		return err
	}
	fmt.Println(bench.RenderMarkdown(rep))
	if *jsonOut != "" {
		raw, err := bench.RenderJSON(rep)
		if err != nil {
			return err
		}
		if err := os.WriteFile(*jsonOut, raw, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Saved JSON benchmark report to %s\n", *jsonOut)
	}
	return nil
}

func cmdRun(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	cfgPath := fs.String("config", "configs/example-matrix.yaml", "path to experiment matrix YAML")
	scenarioIDs := fs.String("scenarios", "", "override comma-separated scenario IDs (e.g. S1,L1,X1)")
	backendOverride := fs.String("backend", "", "override backend type (live | replay)")
	trials := fs.Int("trials", 0, "override trials per cell")
	outDir := fs.String("out", "", "override output directory")
	_ = fs.Parse(args)

	cfg, err := spec.LoadMatrixConfig(*cfgPath)
	if err != nil {
		return err
	}
	if *scenarioIDs != "" {
		cfg.Scenarios.IDs = strings.Split(*scenarioIDs, ",")
	}
	if *backendOverride != "" {
		cfg.Backend.Type = *backendOverride
	}
	if *trials > 0 {
		cfg.Trials = *trials
	}
	if *outDir != "" {
		cfg.OutputDir = *outDir
	}

	summary, err := runner.Run(ctx, cfg, os.Stderr)
	if err != nil {
		return err
	}
	md, _ := os.ReadFile(summary.MarkdownPath)
	fmt.Println(string(md))
	fmt.Fprintf(os.Stderr, "\nArtifacts written to: %s\n", summary.RunDir)
	return nil
}

func cmdCoverage(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("coverage", flag.ExitOnError)
	binary := fs.String("binary", "../lark-cli", "path to baseline CLI binary")
	candidate := fs.String("candidate", "", "optional candidate CLI binary for 100% parity verification")
	domains := fs.String("domains", "docs,im,sheets,base,mail", "comma-separated domains to audit (pass 'all' for every domain)")
	workers := fs.Int("workers", 16, "concurrent CLI inspection workers")
	checkErrors := fs.Bool("check-errors", true, "verify typed JSON error envelope on every leaf command")
	checkParity := fs.Bool("check-parity", false, "verify byte-for-byte help/error parity with candidate")
	cliE2EDir := fs.String("cli-e2e-dir", "../tests/cli_e2e", "path to upstream tests/cli_e2e for Layer-B accounting")
	resultsPath := fs.String("results", "", "optional results.jsonl path for Layer-C observed agent coverage")
	showGaps := fs.Bool("show-gaps", true, "list uncovered commands in Markdown output")
	failUnder := fs.Float64("fail-under", 0, "fail with exit 1 if Layer-A surface coverage % is below this threshold (e.g. 100)")
	jsonOut := fs.String("json-out", "", "optional path to write full JSON coverage ledger")
	_ = fs.Parse(args)

	var domList []string
	if strings.TrimSpace(*domains) != "" && strings.ToLower(strings.TrimSpace(*domains)) != "all" {
		for _, d := range strings.Split(*domains, ",") {
			if s := strings.TrimSpace(d); s != "" {
				domList = append(domList, s)
			}
		}
	}

	inv, err := coverage.DiscoverAndVerify(ctx, coverage.InventoryOptions{
		Binary:          *binary,
		CandidateBinary: *candidate,
		Domains:         domList,
		Workers:         *workers,
		CheckErrors:     *checkErrors,
		CheckParity:     *checkParity,
	})
	if err != nil {
		return err
	}
	rep, err := coverage.BuildReport(inv, *cliE2EDir, *resultsPath)
	if err != nil {
		return err
	}
	fmt.Println(coverage.RenderMarkdown(rep, *showGaps))
	if *jsonOut != "" {
		raw, _ := json.MarshalIndent(rep, "", "  ")
		if err := os.WriteFile(*jsonOut, raw, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Saved JSON coverage ledger to %s\n", *jsonOut)
	}
	if *failUnder > 0 && rep.SurfacePct < *failUnder {
		return fmt.Errorf("Layer-A surface coverage %.1f%% is below required threshold %.1f%%", rep.SurfacePct, *failUnder)
	}
	return nil
}

func cmdReport(args []string) error {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	baseline := fs.String("baseline", "upstream", "baseline target name for deltas")
	asJSON := fs.Bool("json", false, "output scorecard as JSON instead of Markdown")
	_ = fs.Parse(args)

	if fs.NArg() < 1 {
		return fmt.Errorf("usage: feishu-eval report [--baseline upstream] [--json] <results.jsonl>")
	}
	raw, err := report.LoadResultsJSONL(fs.Arg(0))
	if err != nil {
		return err
	}
	sc := report.BuildScorecard(raw, *baseline)
	if *asJSON {
		b, _ := json.MarshalIndent(sc, "", "  ")
		fmt.Println(string(b))
		return nil
	}
	fmt.Println(report.RenderMarkdown(sc, raw))
	return nil
}
