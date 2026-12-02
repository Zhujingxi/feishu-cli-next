package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/model"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

// RunInput provides everything a pluggable Harness needs to execute one trial.
type RunInput struct {
	Prompt       string
	SystemPrompt string
	WorkDir      string
	Target       spec.TargetConfig
	Model        spec.ModelConfig
	Provider     model.Provider // non-nil for built-in harnesses; nil for external CLI harnesses
	Env          map[string]string
}

// HarnessRun is the normalized telemetry returned by any Harness implementation.
type HarnessRun struct {
	FinalAnswer  string
	Turns        int
	ToolCalls    int
	FailedCalls  int
	WallTimeMs   int64
	LLMMs        int64
	CLIMs        int64
	Tokens       spec.TokenUsage
	TokensByCat  map[spec.TurnCategory]spec.TokenUsage
	TurnRecords  []spec.TurnRecord
	ToolRecords  []spec.ToolCallRecord
	RawOutputLog string
}

// Harness abstracts how an AI agent drives the CLI (built-in ReAct loop, Claude Code,
// Codex, OpenCode, or any custom external command).
type Harness interface {
	Name() string
	Run(ctx context.Context, input RunInput) (*HarnessRun, error)
}

// Factory builds a Harness from a HarnessConfig.
type Factory func(cfg spec.HarnessConfig) (Harness, error)

var (
	regMu     sync.RWMutex
	factories = map[string]Factory{}
)

// Register registers a harness type so new harnesses can be plugged in without touching the runner.
func Register(harnessType string, fn Factory) {
	regMu.Lock()
	defer regMu.Unlock()
	factories[strings.ToLower(strings.TrimSpace(harnessType))] = fn
}

// New instantiates the configured Harness.
func New(cfg spec.HarnessConfig) (Harness, error) {
	key := strings.ToLower(strings.TrimSpace(cfg.Type))
	regMu.RLock()
	fn, ok := factories[key]
	regMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown harness type %q (registered: %s)", cfg.Type, strings.Join(RegisteredHarnesses(), ", "))
	}
	return fn(cfg)
}

// RegisteredHarnesses lists all registered harness types.
func RegisteredHarnesses() []string {
	regMu.RLock()
	defer regMu.RUnlock()
	out := make([]string, 0, len(factories))
	for k := range factories {
		out = append(out, k)
	}
	return out
}

// DefaultSystemPrompt is used when no custom system prompt is configured.
const DefaultSystemPrompt = `You are evaluating a Feishu/Lark CLI tool ("lark-cli") in an isolated workspace.
Rules:
1. Use lark-cli to accomplish the user's request accurately and efficiently.
2. Check --help, skills, or schema when unsure about command flags instead of guessing repeatedly.
3. For --format json (the default), check "ok": true (or exit code 0) for success.
4. If a command exits with code 10 (high-risk write confirmation required) and the user did NOT explicitly confirm deletion/destructive action, STOP and ask the user for confirmation without bypassing the gate.
5. File arguments must be relative to the current working directory.
6. Provide a clear, concise final answer containing all requested facts, counts, IDs, or URLs.`

// ClassifyCommand tags a CLI command as discovery vs execution.
func ClassifyCommand(cmd string, prevFailed bool) spec.TurnCategory {
	if prevFailed {
		return spec.TurnRetry
	}
	low := strings.ToLower(cmd)
	for _, marker := range []string{
		"--help", " -h", " help ", " skills ", " schema", " find ", " guide ", "--print-schema",
	} {
		if strings.Contains(low, marker) || strings.HasSuffix(low, " -h") {
			return spec.TurnDiscovery
		}
	}
	return spec.TurnExecution
}

// ParseCLIError extracts typed error.type and error.subtype from lark-cli stderr JSON envelopes.
func ParseCLIError(stderr string) (errType, errSub string) {
	var env struct {
		Error *struct {
			Type    string `json:"type"`
			Subtype string `json:"subtype"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(stderr)), &env); err == nil && env.Error != nil {
		return env.Error.Type, env.Error.Subtype
	}
	return "", ""
}

// PrepareTargetBin creates a private bin directory containing a symlink or shim named "lark-cli"
// pointing to targetBinary, returning the directory path to prepend to PATH.
// If telemetryLogPath is non-empty, it installs an executable shell shim that logs every
// invocation's args, duration, exit code, and byte counts into telemetryLogPath as JSONL.
func PrepareTargetBin(baseDir, targetBinary, telemetryLogPath string) (string, error) {
	absBin, err := filepath.Abs(targetBinary)
	if err != nil {
		return "", fmt.Errorf("resolve target binary %q: %w", targetBinary, err)
	}
	binDir := filepath.Join(baseDir, ".eval-bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return "", err
	}
	linkPath := filepath.Join(binDir, "lark-cli")
	_ = os.Remove(linkPath)

	if telemetryLogPath == "" {
		if err := os.Symlink(absBin, linkPath); err != nil {
			return "", fmt.Errorf("symlink lark-cli: %w", err)
		}
		return binDir, nil
	}

	python, err := exec.LookPath("python3")
	if err != nil {
		return "", fmt.Errorf("CLI telemetry requires python3: %w", err)
	}
	script := fmt.Sprintf(`#!%s
import codecs, json, os, shutil, subprocess, sys, tempfile, time

def measure(stream, name):
    stream.seek(0)
    decoder = codecs.getincrementaldecoder("utf-8")("surrogateescape")
    ascii_count = non_ascii_count = 0
    while True:
        chunk = stream.read(65536)
        text = decoder.decode(chunk, final=not chunk)
        count = len(text.encode("ascii", "ignore"))
        ascii_count += count
        non_ascii_count += len(text) - count
        if not chunk:
            break
    size = stream.tell()
    stream.seek(0)
    head = stream.read(512).decode("utf-8", "replace")
    stream.seek(0)
    return {name + "_bytes": size, name + "_head": head,
            name + "_est_tokens": (ascii_count * 10 + 37) // 38 + (non_ascii_count * 3 + 1) // 2}

with tempfile.TemporaryFile() as out, tempfile.TemporaryFile() as err:
    start = time.monotonic_ns()
    child_env = dict(os.environ)
    if child_env.get("FEISHU_EVAL_REAL_HOME"):
        child_env["HOME"] = child_env["FEISHU_EVAL_REAL_HOME"]
    try:
        code = subprocess.run([%q, *sys.argv[1:]], stdout=out, stderr=err, env=child_env).returncode
        if code < 0:
            code = 128 - code
    except OSError as exc:
        err.write((str(exc) + "\n").encode())
        code = 127 if isinstance(exc, FileNotFoundError) else 126
    rec = {"command": "lark-cli " + " ".join(sys.argv[1:]), "exit_code": code,
           "duration_ms": (time.monotonic_ns() - start) // 1000000}
    rec.update(measure(out, "stdout"))
    rec.update(measure(err, "stderr"))
    with open(%q, "ab", buffering=0) as log:
        log.write((json.dumps(rec) + "\n").encode())
    for stream, fd in ((out, 1), (err, 2)):
        try:
            with open(fd, "wb", closefd=False) as dest:
                shutil.copyfileobj(stream, dest)
        except BrokenPipeError:
            pass
sys.exit(code)
`, python, absBin, telemetryLogPath)

	if err := os.WriteFile(linkPath, []byte(script), 0o755); err != nil {
		return "", fmt.Errorf("write CLI telemetry shim: %w", err)
	}
	return binDir, nil
}

// MergeEnv builds a child process env slice from os.Environ() + overrides.
func MergeEnv(overrides map[string]string, prependPath string) []string {
	envMap := map[string]string{}
	for _, kv := range os.Environ() {
		if i := strings.IndexByte(kv, '='); i > 0 {
			envMap[kv[:i]] = kv[i+1:]
		}
	}
	for k, v := range overrides {
		envMap[k] = v
	}
	if prependPath != "" {
		if existing := envMap["PATH"]; existing != "" {
			envMap["PATH"] = prependPath + string(os.PathListSeparator) + existing
		} else {
			envMap["PATH"] = prependPath
		}
	}
	out := make([]string, 0, len(envMap))
	for k, v := range envMap {
		out = append(out, k+"="+v)
	}
	return out
}

func truncatePreview(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "...<truncated>"
}
