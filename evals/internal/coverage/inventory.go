package coverage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

// LeafCommand captures one discovered executable leaf command in a CLI binary
// plus the results of automated Layer-A contract & parity probes.
type LeafCommand struct {
	Domain         string   `json:"domain"`
	Path           []string `json:"path"`
	FullName       string   `json:"full_name"` // e.g. "docs +create" or "im messages delete"
	Kind           string   `json:"kind"`      // "shortcut" | "api" | "builtin"
	Risk           string   `json:"risk,omitempty"`
	HasDryRun      bool     `json:"has_dry_run"`
	HasPrintSchema bool     `json:"has_print_schema"`

	// Layer-A automated surface verification
	HelpExitOK    bool  `json:"help_exit_ok"`
	HelpBytes     int   `json:"help_bytes"`
	HelpEstTokens int   `json:"help_est_tokens"`
	HelpMs        int64 `json:"help_ms"`

	// Typed invalid-flag contract probe (--__eval_unknown_flag__)
	ErrorContractChecked bool   `json:"error_contract_checked,omitempty"`
	ErrorContractOK      bool   `json:"error_contract_ok,omitempty"`
	ErrorContractNote    string `json:"error_contract_note,omitempty"`

	// Optional candidate comparison (upstream vs fork)
	CandidatePresent     *bool `json:"candidate_present,omitempty"`
	CandidateHelpTokens  *int  `json:"candidate_help_tokens,omitempty"`
	CandidateHelpParity  *bool `json:"candidate_help_parity,omitempty"`
	CandidateErrorParity *bool `json:"candidate_error_parity,omitempty"`
}

// InventoryOptions controls command discovery and Layer-A surface verification.
type InventoryOptions struct {
	Binary          string
	CandidateBinary string
	Domains         []string // empty = all root domains
	Workers         int
	CheckErrors     bool // run invalid-flag typed-error check on every leaf
	CheckParity     bool // compare help & error outputs byte-for-byte with CandidateBinary
	CandidateEnv    map[string]string
}

// Inventory holds the complete discovered leaf command surface and probe results.
type Inventory struct {
	Timestamp       time.Time     `json:"timestamp"`
	Binary          string        `json:"binary"`
	CandidateBinary string        `json:"candidate_binary,omitempty"`
	Domains         []string      `json:"domains"`
	Leaves          []LeafCommand `json:"leaves"`
}

var (
	reSectionHeader = regexp.MustCompile(`^(Available Commands|Lark domains|Agent tooling|CLI management|Shortcuts|API Resources|Subcommands):`)
	reCmdLine       = regexp.MustCompile(`^\s{2}(\S+)\s+(.*)$`)
	reRiskLine      = regexp.MustCompile(`(?m)^Risk:\s*(\S+)`)
)

// DiscoverAndVerify walks the live CLI command tree concurrently and runs
// Layer-A automated verification against every discovered leaf command.
func DiscoverAndVerify(ctx context.Context, opts InventoryOptions) (*Inventory, error) {
	if opts.Binary == "" {
		return nil, fmt.Errorf("binary path is required")
	}
	absBin, err := filepath.Abs(opts.Binary)
	if err != nil {
		return nil, err
	}
	var absCand string
	if opts.CandidateBinary != "" {
		absCand, err = filepath.Abs(opts.CandidateBinary)
		if err != nil {
			return nil, err
		}
	}
	workers := opts.Workers
	if workers <= 0 {
		workers = 16
	}

	tmpCfg, err := os.MkdirTemp("", "feishu-eval-cov-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpCfg)

	baseEnv := makeEvalEnv(tmpCfg, nil)
	candEnv := makeEvalEnv(tmpCfg, opts.CandidateEnv)

	domains := opts.Domains
	if len(domains) == 0 {
		rootOut, _, err := runBinary(ctx, absBin, []string{"--help"}, baseEnv)
		if err != nil {
			return nil, fmt.Errorf("inspect root --help: %w", err)
		}
		domains = parseSubcommands(rootOut)
	}
	sort.Strings(domains)

	// Walk each domain tree concurrently to collect all leaf command paths.
	type leafTask struct {
		domain  string
		path    []string
		helpOut string
		helpOK  bool
		helpMs  int64
	}
	var (
		tasksMu sync.Mutex
		tasks   []leafTask
		sem     = make(chan struct{}, workers)
		wg      sync.WaitGroup
	)

	var walk func(domain string, path []string)
	walk = func(domain string, path []string) {
		defer wg.Done()
		sem <- struct{}{}
		start := time.Now()
		args := append(append([]string(nil), path...), "--help")
		out, code, _ := runBinary(ctx, absBin, args, baseEnv)
		dur := time.Since(start).Milliseconds()
		<-sem

		subs := parseSubcommands(out)
		if len(subs) == 0 {
			tasksMu.Lock()
			tasks = append(tasks, leafTask{
				domain:  domain,
				path:    path,
				helpOut: out,
				helpOK:  code == 0,
				helpMs:  dur,
			})
			tasksMu.Unlock()
			return
		}
		for _, sub := range subs {
			child := make([]string, len(path)+1)
			copy(child, path)
			child[len(path)] = sub
			wg.Add(1)
			go walk(domain, child)
		}
	}

	for _, d := range domains {
		wg.Add(1)
		go walk(d, []string{d})
	}
	wg.Wait()

	// Sort deterministically before running per-leaf checks.
	sort.Slice(tasks, func(i, j int) bool {
		return strings.Join(tasks[i].path, " ") < strings.Join(tasks[j].path, " ")
	})

	leaves := make([]LeafCommand, len(tasks))
	var verifyWG sync.WaitGroup
	for i, t := range tasks {
		verifyWG.Add(1)
		go func(idx int, lt leafTask) {
			defer verifyWG.Done()
			lc := LeafCommand{
				Domain:         lt.domain,
				Path:           lt.path,
				FullName:       strings.Join(lt.path, " "),
				Kind:           classifyKind(lt.path),
				Risk:           extractRisk(lt.helpOut),
				HasDryRun:      strings.Contains(lt.helpOut, "--dry-run"),
				HasPrintSchema: strings.Contains(lt.helpOut, "--print-schema"),
				HelpExitOK:     lt.helpOK,
				HelpBytes:      len(lt.helpOut),
				HelpEstTokens:  spec.EstimateTokens(lt.helpOut),
				HelpMs:         lt.helpMs,
			}

			var baseErrOut string
			var baseErrCode int
			if opts.CheckErrors {
				sem <- struct{}{}
				errArgs := append(append([]string(nil), lt.path...), "--__eval_unknown_flag__")
				_, stderrStr, ec := runBinaryFull(ctx, absBin, errArgs, baseEnv)
				<-sem
				baseErrOut = stderrStr
				baseErrCode = ec
				lc.ErrorContractChecked = true
				lc.ErrorContractOK, lc.ErrorContractNote = validateErrorContract(ec, stderrStr)
			}

			if absCand != "" {
				sem <- struct{}{}
				helpArgs := append(append([]string(nil), lt.path...), "--help")
				candHelpOut, candCode, _ := runBinary(ctx, absCand, helpArgs, candEnv)
				<-sem
				present := candCode == 0 && len(candHelpOut) > 0
				candTok := spec.EstimateTokens(candHelpOut)
				lc.CandidatePresent = &present
				lc.CandidateHelpTokens = &candTok
				if opts.CheckParity {
					hp := candCode == 0 && candHelpOut == lt.helpOut
					lc.CandidateHelpParity = &hp
				}
				if opts.CheckErrors {
					sem <- struct{}{}
					errArgs := append(append([]string(nil), lt.path...), "--__eval_unknown_flag__")
					_, candErrStr, candErrCode := runBinaryFull(ctx, absCand, errArgs, candEnv)
					<-sem
					ep := candErrCode == baseErrCode && (!opts.CheckParity || candErrStr == baseErrOut)
					lc.CandidateErrorParity = &ep
				}
			}

			leaves[idx] = lc
		}(i, t)
	}
	verifyWG.Wait()

	return &Inventory{
		Timestamp:       time.Now().UTC(),
		Binary:          absBin,
		CandidateBinary: absCand,
		Domains:         domains,
		Leaves:          leaves,
	}, nil
}

func parseSubcommands(helpText string) []string {
	var out []string
	seen := map[string]bool{}
	inSection := false
	for _, line := range strings.Split(helpText, "\n") {
		trimmed := strings.TrimSpace(line)
		if reSectionHeader.MatchString(trimmed) {
			inSection = true
			continue
		}
		if inSection {
			if trimmed == "" {
				inSection = false
				continue
			}
			m := reCmdLine.FindStringSubmatch(line)
			if len(m) >= 2 {
				name := m[1]
				if name == "help" || name == "completion" || seen[name] {
					continue
				}
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	return out
}

func classifyKind(path []string) string {
	if len(path) >= 2 && strings.HasPrefix(path[len(path)-1], "+") {
		return "shortcut"
	}
	if len(path) >= 3 {
		return "api"
	}
	return "builtin"
}

func extractRisk(helpText string) string {
	m := reRiskLine.FindStringSubmatch(helpText)
	if len(m) >= 2 {
		return m[1]
	}
	return ""
}

func validateErrorContract(exitCode int, stderr string) (bool, string) {
	if exitCode == 0 {
		return false, "expected non-zero exit code for unknown flag"
	}
	trimmed := strings.TrimSpace(stderr)
	if trimmed == "" {
		return false, fmt.Sprintf("exit %d with empty stderr", exitCode)
	}
	var env struct {
		OK    *bool `json:"ok"`
		Error *struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(trimmed), &env); err == nil && env.OK != nil && !*env.OK && env.Error != nil && env.Error.Type != "" {
		return true, ""
	}
	return false, fmt.Sprintf("exit %d without typed JSON error envelope", exitCode)
}

func makeEvalEnv(tmpCfg string, extra map[string]string) []string {
	env := append(os.Environ(),
		"LARKSUITE_CLI_CONFIG_DIR="+tmpCfg,
		"LARKSUITE_CLI_APP_ID=cli_eval_cov_app",
		"LARKSUITE_CLI_USER_ACCESS_TOKEN=u-eval-cov-token",
		"LARKSUITE_CLI_TENANT_ACCESS_TOKEN=t-eval-cov-token",
	)
	for k, v := range extra {
		env = append(env, k+"="+v)
	}
	return env
}

func runBinary(ctx context.Context, binary string, args []string, env []string) (string, int, error) {
	stdout, _, code := runBinaryFull(ctx, binary, args, env)
	if code == -1 {
		return "", -1, fmt.Errorf("failed to execute %s %v", binary, args)
	}
	return stdout, code, nil
}

func runBinaryFull(ctx context.Context, binary string, args []string, env []string) (stdout, stderr string, exitCode int) {
	cmdCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, binary, args...)
	cmd.Env = env
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return outBuf.String(), errBuf.String(), ee.ExitCode()
		}
		return outBuf.String(), errBuf.String(), -1
	}
	return outBuf.String(), errBuf.String(), 0
}
