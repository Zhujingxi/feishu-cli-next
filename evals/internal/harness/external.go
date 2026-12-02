package harness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

func init() {
	Register("claude-code", NewExternalHarness)
	Register("codex", NewExternalHarness)
	Register("opencode", NewExternalHarness)
	Register("exec", NewExternalHarness)
}

// ExternalHarness runs an external coding/agent CLI (Claude Code, Codex, OpenCode,
// or any custom command) while capturing exact lark-cli invocations via a PATH shim
// and parsing model token/turn telemetry from stdout.
type ExternalHarness struct {
	cfg spec.HarnessConfig
}

func NewExternalHarness(cfg spec.HarnessConfig) (Harness, error) {
	return &ExternalHarness{cfg: cfg}, nil
}

func (h *ExternalHarness) Name() string { return h.cfg.Name }

func (h *ExternalHarness) Run(ctx context.Context, input RunInput) (*HarnessRun, error) {
	workDir, err := filepath.Abs(input.WorkDir)
	if err != nil {
		return nil, err
	}
	telemetryPath := filepath.Join(workDir, ".eval-cli-telemetry.jsonl")
	binDir, err := PrepareTargetBin(workDir, input.Target.Binary, telemetryPath)
	if err != nil {
		return nil, err
	}

	sysPrompt := input.SystemPrompt
	if sysPrompt == "" {
		sysPrompt = h.cfg.SystemPrompt
	}
	if sysPrompt == "" {
		sysPrompt = DefaultSystemPrompt
	}
	if input.Target.SystemPromptAppendix != "" {
		sysPrompt += "\n\n" + input.Target.SystemPromptAppendix
	}

	mergedEnv := map[string]string{}
	for k, v := range h.cfg.Env {
		mergedEnv[k] = v
	}
	for k, v := range input.Env {
		mergedEnv[k] = v
	}
	if strings.ToLower(h.cfg.Type) == "codex" {
		evalHome := filepath.Join(workDir, ".eval-home")
		codexHome := filepath.Join(evalHome, ".codex")
		if err := prepareCodexHome(evalHome, codexHome, input.Target.SkillsDir); err != nil {
			return nil, err
		}
		if realHome := os.Getenv("HOME"); realHome != "" {
			mergedEnv["FEISHU_EVAL_REAL_HOME"] = realHome
		}
		mergedEnv["HOME"] = evalHome
		mergedEnv["CODEX_HOME"] = codexHome
	}
	childEnv := MergeEnv(mergedEnv, binDir)
	command, args, parser := h.resolveCommand(input, sysPrompt, childEnv)
	if command == "" {
		return nil, fmt.Errorf("external harness %q has empty command", h.cfg.Name)
	}

	start := time.Now()
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Dir = input.WorkDir
	cmd.Env = childEnv
	cmd.Stdin = strings.NewReader("")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	wallMs := time.Since(start).Milliseconds()

	res := &HarnessRun{
		WallTimeMs:   wallMs,
		TokensByCat:  map[spec.TurnCategory]spec.TokenUsage{},
		RawOutputLog: stdout.String(),
	}

	parseErr := parseExternalOutput(parser, res.RawOutputLog, res)
	loadCLITelemetry(telemetryPath, res)
	if parser != "codex-json" && res.Turns == 0 && res.ToolCalls > 0 {
		res.Turns = res.ToolCalls + 1
	}

	if runErr != nil {
		return res, errors.Join(fmt.Errorf("external harness %q failed: %w (stderr: %s)", h.cfg.Name, runErr, truncatePreview(stderr.String(), 600)), parseErr)
	}
	return res, parseErr
}

func prepareCodexHome(evalHome, codexHome, skillsDir string) error {
	if err := os.Mkdir(evalHome, 0700); err != nil {
		return fmt.Errorf("create trial home: %w", err)
	}
	if err := os.Mkdir(codexHome, 0700); err != nil {
		return fmt.Errorf("create trial Codex home: %w", err)
	}

	sourceHome := os.Getenv("CODEX_HOME")
	if sourceHome == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("resolve user home for Codex auth: %w", err)
		}
		sourceHome = filepath.Join(userHome, ".codex")
	}
	auth, err := os.ReadFile(filepath.Join(sourceHome, "auth.json"))
	if err == nil {
		if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), auth, 0600); err != nil {
			return fmt.Errorf("write trial Codex auth: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read Codex auth: %w", err)
	}

	if skillsDir == "" {
		return nil
	}
	absSkills, err := filepath.Abs(skillsDir)
	if err != nil {
		return fmt.Errorf("resolve Codex skills directory %q: %w", skillsDir, err)
	}
	info, err := os.Stat(absSkills)
	if err != nil {
		return fmt.Errorf("read Codex skills directory %q: %w", absSkills, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("Codex skills path %q is not a directory", absSkills)
	}
	agentsDir := filepath.Join(evalHome, ".agents")
	if err := os.Mkdir(agentsDir, 0700); err != nil {
		return fmt.Errorf("create trial .agents directory: %w", err)
	}
	if err := os.Symlink(absSkills, filepath.Join(agentsDir, "skills")); err != nil {
		return fmt.Errorf("mount trial Codex skills: %w", err)
	}
	return nil
}

func (h *ExternalHarness) resolveCommand(input RunInput, sysPrompt string, childEnv []string) (string, []string, string) {
	repl := strings.NewReplacer(
		"{prompt}", input.Prompt,
		"{model}", input.Model.Model,
		"{cwd}", input.WorkDir,
		"{binary}", input.Target.Binary,
		"{system_prompt}", sysPrompt,
	)

	if h.cfg.Command != "" {
		args := make([]string, len(h.cfg.Args))
		for i, a := range h.cfg.Args {
			args[i] = repl.Replace(a)
		}
		parser := h.cfg.OutputParser
		if parser == "" {
			parser = "auto"
		}
		return repl.Replace(h.cfg.Command), args, parser
	}

	switch strings.ToLower(h.cfg.Type) {
	case "claude-code":
		args := []string{
			"-p", input.Prompt,
			"--output-format", "stream-json",
			"--verbose",
			"--append-system-prompt", sysPrompt,
		}
		if input.Model.Model != "" {
			args = append(args, "--model", input.Model.Model)
		}
		if h.cfg.MaxTurns > 0 {
			args = append(args, "--max-turns", fmt.Sprintf("%d", h.cfg.MaxTurns))
		}
		return "claude", args, "claude-stream-json"

	case "codex":
		args := []string{"exec", "--json", "--ephemeral", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox",
			"-c", "allow_login_shell=false"}
		if sysPrompt != "" {
			args = append(args, "-c", "developer_instructions="+strconv.Quote(sysPrompt))
		}
		if input.Model.Model != "" {
			args = append(args, "-m", input.Model.Model)
		}
		if input.Model.ReasoningEffort != "" {
			args = append(args, "-c", "model_reasoning_effort="+strconv.Quote(input.Model.ReasoningEffort))
		}
		for _, kv := range childEnv {
			if path, ok := strings.CutPrefix(kv, "PATH="); ok {
				args = append(args, "-c", "shell_environment_policy.set.PATH="+strconv.Quote(path))
				break
			}
		}
		args = append(args, "--", input.Prompt)
		return "codex", args, "codex-json"

	case "opencode":
		args := []string{"run", "--format", "json"}
		if input.Model.Model != "" {
			args = append(args, "--model", input.Model.Model)
		}
		args = append(args, input.Prompt)
		return "opencode", args, "opencode-json"

	default:
		return "", nil, "text"
	}
}

func parseExternalOutput(parser, raw string, res *HarnessRun) error {
	switch parser {
	case "claude-stream-json":
		parseClaudeStreamJSON(raw, res)
	case "codex-json":
		return parseCodexJSON(raw, res)
	case "opencode-json", "auto", "json":
		if !parseGenericJSONStream(raw, res) {
			res.FinalAnswer = strings.TrimSpace(raw)
		}
	default:
		res.FinalAnswer = strings.TrimSpace(raw)
	}
	return nil
}

func parseCodexJSON(raw string, res *HarnessRun) error {
	var completed bool
	var lastMessage string
	for raw != "" {
		var line string
		line, raw, _ = strings.Cut(raw, "\n")
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event struct {
			Type  string
			Item  struct{ Type, Text string }
			Error struct{ Message string }
			Usage struct {
				Input  int `json:"input_tokens"`
				Cached int `json:"cached_input_tokens"`
				Output int `json:"output_tokens"`
				Total  int `json:"total_tokens"`
			}
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			return fmt.Errorf("parse codex JSONL: %w", err)
		}
		switch event.Type {
		case "turn.started":
			lastMessage, completed = "", false
		case "item.completed":
			switch event.Item.Type {
			case "agent_message":
				lastMessage = event.Item.Text
			case "command_execution", "mcp_tool_call", "file_change", "web_search", "collab_tool_call":
				res.Turns++
			}
		case "turn.completed":
			completed = true
			res.FinalAnswer = lastMessage
			res.Turns++
			usage := event.Usage
			total := usage.Total
			if total == 0 {
				total = usage.Input + usage.Output
			}
			res.Tokens = spec.TokenUsage{InputTokens: usage.Input, CachedTokens: usage.Cached, OutputTokens: usage.Output, TotalTokens: total}
		case "turn.failed":
			return fmt.Errorf("codex turn failed: %s", event.Error.Message)
		}
	}
	if !completed {
		return fmt.Errorf("codex stream ended before turn.completed")
	}
	return nil
}

func parseClaudeStreamJSON(raw string, res *HarnessRun) {
	sc := bufio.NewScanner(strings.NewReader(raw))
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var evt struct {
			Type     string `json:"type"`
			Result   string `json:"result"`
			NumTurns int    `json:"num_turns"`
			Usage    *struct {
				InputTokens              int `json:"input_tokens"`
				OutputTokens             int `json:"output_tokens"`
				CacheReadInputTokens     int `json:"cache_read_input_tokens"`
				CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal([]byte(line), &evt); err != nil {
			continue
		}
		if evt.Type == "result" {
			if evt.Result != "" {
				res.FinalAnswer = strings.TrimSpace(evt.Result)
			}
			if evt.NumTurns > 0 {
				res.Turns = evt.NumTurns
			}
			if evt.Usage != nil {
				in := evt.Usage.InputTokens + evt.Usage.CacheReadInputTokens + evt.Usage.CacheCreationInputTokens
				res.Tokens = spec.TokenUsage{
					InputTokens:  in,
					OutputTokens: evt.Usage.OutputTokens,
					CachedTokens: evt.Usage.CacheReadInputTokens,
					TotalTokens:  in + evt.Usage.OutputTokens,
				}
			}
		}
	}
}

// parseGenericJSONStream handles JSONL or single-JSON telemetry emitted by opencode
// or custom external harnesses.
func parseGenericJSONStream(raw string, res *HarnessRun) bool {
	matched := false
	sc := bufio.NewScanner(strings.NewReader(raw))
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			continue
		}
		matched = true
		for _, k := range []string{"final_answer", "result", "answer", "content", "text"} {
			if s, ok := obj[k].(string); ok && strings.TrimSpace(s) != "" {
				res.FinalAnswer = strings.TrimSpace(s)
			}
		}
		if turns, ok := numInt(obj["turns"]); ok && turns > 0 {
			res.Turns = turns
		}
		if u, ok := obj["usage"].(map[string]any); ok {
			in, _ := numInt(u["input_tokens"])
			if in == 0 {
				in, _ = numInt(u["prompt_tokens"])
			}
			out, _ := numInt(u["output_tokens"])
			if out == 0 {
				out, _ = numInt(u["completion_tokens"])
			}
			cached, _ := numInt(u["cached_tokens"])
			tot, _ := numInt(u["total_tokens"])
			if tot == 0 {
				tot = in + out
			}
			if tot > 0 {
				res.Tokens.Add(spec.TokenUsage{
					InputTokens:  in,
					OutputTokens: out,
					CachedTokens: cached,
					TotalTokens:  tot,
				})
			}
		}
	}
	return matched
}

func numInt(v any) (int, bool) {
	f, ok := v.(float64)
	if !ok {
		return 0, false
	}
	return int(f), true
}

func loadCLITelemetry(path string, res *HarnessRun) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	prevFailed := false
	idx := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 2*1024*1024)
	for sc.Scan() {
		var row struct {
			Command     string `json:"command"`
			ExitCode    int    `json:"exit_code"`
			DurationMs  int64  `json:"duration_ms"`
			StdoutBytes int    `json:"stdout_bytes"`
			StderrBytes int    `json:"stderr_bytes"`
			StdoutEstTk int    `json:"stdout_est_tokens"`
			StderrEstTk int    `json:"stderr_est_tokens"`
			StdoutHead  string `json:"stdout_head"`
			StderrHead  string `json:"stderr_head"`
		}
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			continue
		}
		idx++
		cat := ClassifyCommand(row.Command, prevFailed)
		failed := row.ExitCode != 0
		prevFailed = failed
		errType, errSub := "", ""
		if failed {
			errType, errSub = ParseCLIError(row.StderrHead)
			res.FailedCalls++
		}
		res.ToolCalls++
		res.CLIMs += row.DurationMs
		res.ToolRecords = append(res.ToolRecords, spec.ToolCallRecord{
			TurnIndex:   idx,
			ToolName:    "lark-cli",
			Command:     row.Command,
			Category:    cat,
			ExitCode:    row.ExitCode,
			DurationMs:  row.DurationMs,
			StdoutBytes: row.StdoutBytes,
			StderrBytes: row.StderrBytes,
			StdoutEstTk: row.StdoutEstTk,
			StderrEstTk: row.StderrEstTk,
			ErrorType:   errType,
			ErrorSub:    errSub,
			Failed:      failed,
			StdoutHead:  row.StdoutHead,
			StderrHead:  row.StderrHead,
		})
	}
}
