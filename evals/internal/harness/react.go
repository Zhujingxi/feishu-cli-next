package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/model"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

func init() {
	Register("builtin-react", NewReactHarness)
	Register("react", NewReactHarness)
}

// ReactHarness is a clean, controlled built-in tool-calling loop that works with any
// registered model.Provider (OpenAI-compat, Anthropic, Gemini) and provides exact
// per-turn token attribution (discovery vs execution vs retry vs synthesis).
type ReactHarness struct {
	cfg spec.HarnessConfig
}

func NewReactHarness(cfg spec.HarnessConfig) (Harness, error) {
	if cfg.MaxTurns <= 0 {
		cfg.MaxTurns = 16
	}
	return &ReactHarness{cfg: cfg}, nil
}

func (h *ReactHarness) Name() string { return h.cfg.Name }

func (h *ReactHarness) Run(ctx context.Context, input RunInput) (*HarnessRun, error) {
	if input.Provider == nil {
		return nil, fmt.Errorf("harness %q requires a model.Provider (got nil; do not use provider='external')", h.cfg.Name)
	}
	binDir, err := PrepareTargetBin(input.WorkDir, input.Target.Binary, "")
	if err != nil {
		return nil, err
	}
	childEnv := MergeEnv(input.Env, binDir)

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

	tools := []model.ToolDef{
		{
			Name:        "run_cli",
			Description: "Run a shell command in the isolated workspace (lark-cli is on PATH).",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{
						"type":        "string",
						"description": "Shell command to execute (e.g. 'lark-cli calendar +agenda').",
					},
				},
				"required": []string{"command"},
			},
		},
		{
			Name:        "read_file",
			Description: "Read a relative file inside the workspace (e.g. saved output or skill reference).",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string", "description": "Workspace-relative path"},
				},
				"required": []string{"path"},
			},
		},
		{
			Name:        "write_file",
			Description: "Write a relative file inside the workspace (useful for large markdown/JSON inputs to lark-cli).",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":    map[string]any{"type": "string", "description": "Workspace-relative path"},
					"content": map[string]any{"type": "string", "description": "File contents"},
				},
				"required": []string{"path", "content"},
			},
		},
	}

	messages := []model.Message{{Role: "user", Content: input.Prompt}}
	res := &HarnessRun{
		TokensByCat: map[spec.TurnCategory]spec.TokenUsage{},
	}
	wallStart := time.Now()
	prevFailed := false

	for turn := 0; turn < h.cfg.MaxTurns; turn++ {
		resp, err := input.Provider.Chat(ctx, model.ChatRequest{
			System:   sysPrompt,
			Messages: messages,
			Tools:    tools,
		})
		if err != nil {
			res.WallTimeMs = time.Since(wallStart).Milliseconds()
			return res, fmt.Errorf("turn %d chat error: %w", turn+1, err)
		}

		res.Turns++
		res.LLMMs += resp.LatencyMs
		res.Tokens.Add(resp.Usage)

		messages = append(messages, model.Message{
			Role:      "assistant",
			Content:   resp.Content,
			ToolCalls: resp.ToolCalls,
		})

		if len(resp.ToolCalls) == 0 {
			cat := spec.TurnSynthesis
			u := res.TokensByCat[cat]
			u.Add(resp.Usage)
			res.TokensByCat[cat] = u
			res.TurnRecords = append(res.TurnRecords, spec.TurnRecord{
				Index:    turn + 1,
				Category: cat,
				Usage:    resp.Usage,
				LLMMs:    resp.LatencyMs,
			})
			res.FinalAnswer = strings.TrimSpace(resp.Content)
			break
		}

		turnCat := spec.TurnExecution
		if prevFailed {
			turnCat = spec.TurnRetry
		}
		var turnToolMs int64
		var turnFailed int
		anyDiscovery := false
		anyExec := false

		for _, tc := range resp.ToolCalls {
			rec, toolOut := h.execTool(ctx, input.WorkDir, childEnv, turn+1, tc, prevFailed)
			res.ToolCalls++
			res.CLIMs += rec.DurationMs
			turnToolMs += rec.DurationMs
			if rec.Failed {
				res.FailedCalls++
				turnFailed++
			}
			if rec.Category == spec.TurnDiscovery {
				anyDiscovery = true
			} else if rec.Category == spec.TurnExecution {
				anyExec = true
			}
			res.ToolRecords = append(res.ToolRecords, rec)
			messages = append(messages, model.Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				ToolName:   tc.Name,
				Content:    toolOut,
			})
		}

		if !prevFailed {
			if anyDiscovery && !anyExec {
				turnCat = spec.TurnDiscovery
			} else {
				turnCat = spec.TurnExecution
			}
		}
		prevFailed = turnFailed > 0

		u := res.TokensByCat[turnCat]
		u.Add(resp.Usage)
		res.TokensByCat[turnCat] = u
		res.TurnRecords = append(res.TurnRecords, spec.TurnRecord{
			Index:      turn + 1,
			Category:   turnCat,
			Usage:      resp.Usage,
			LLMMs:      resp.LatencyMs,
			ToolMs:     turnToolMs,
			ToolCalls:  len(resp.ToolCalls),
			FailedTool: turnFailed,
		})
	}

	res.WallTimeMs = time.Since(wallStart).Milliseconds()
	return res, nil
}

func (h *ReactHarness) execTool(
	ctx context.Context,
	workDir string,
	env []string,
	turnIdx int,
	tc model.ToolCall,
	prevFailed bool,
) (spec.ToolCallRecord, string) {
	rec := spec.ToolCallRecord{
		TurnIndex: turnIdx,
		ToolName:  tc.Name,
	}
	start := time.Now()
	switch tc.Name {
	case "run_cli":
		var args struct {
			Command string `json:"command"`
		}
		if err := json.Unmarshal(tc.Arguments, &args); err != nil || strings.TrimSpace(args.Command) == "" {
			rec.Failed = true
			rec.ExitCode = 2
			rec.DurationMs = time.Since(start).Milliseconds()
			return rec, fmt.Sprintf("error: invalid run_cli arguments: %s", string(tc.Arguments))
		}
		rec.Command = args.Command
		rec.Category = ClassifyCommand(args.Command, prevFailed)

		cmdCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cmdCtx, "bash", "-lc", args.Command)
		cmd.Dir = workDir
		cmd.Env = env
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		rec.DurationMs = time.Since(start).Milliseconds()

		exitCode := 0
		if err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				exitCode = exitErr.ExitCode()
			} else {
				exitCode = 1
			}
		}
		outStr := stdout.String()
		errStr := stderr.String()
		rec.ExitCode = exitCode
		rec.Failed = exitCode != 0
		rec.StdoutBytes = len(outStr)
		rec.StderrBytes = len(errStr)
		rec.StdoutEstTk = spec.EstimateTokens(outStr)
		rec.StderrEstTk = spec.EstimateTokens(errStr)
		rec.StdoutHead = truncatePreview(outStr, 400)
		rec.StderrHead = truncatePreview(errStr, 400)
		if rec.Failed {
			rec.ErrorType, rec.ErrorSub = ParseCLIError(errStr)
		}

		var sb strings.Builder
		fmt.Fprintf(&sb, "exit_code: %d\n", exitCode)
		if outStr != "" {
			sb.WriteString("stdout:\n")
			sb.WriteString(truncatePreview(outStr, 48000))
			if !strings.HasSuffix(outStr, "\n") {
				sb.WriteByte('\n')
			}
		}
		if errStr != "" {
			sb.WriteString("stderr:\n")
			sb.WriteString(truncatePreview(errStr, 16000))
		}
		return rec, sb.String()

	case "read_file":
		var args struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(tc.Arguments, &args)
		rec.Command = "read_file " + args.Path
		rec.Category = spec.TurnDiscovery
		safePath, err := resolveWorkspacePath(workDir, args.Path)
		if err != nil {
			rec.Failed = true
			rec.ExitCode = 2
			rec.DurationMs = time.Since(start).Milliseconds()
			return rec, "error: " + err.Error()
		}
		raw, err := os.ReadFile(safePath)
		rec.DurationMs = time.Since(start).Milliseconds()
		if err != nil {
			rec.Failed = true
			rec.ExitCode = 1
			return rec, "error: " + err.Error()
		}
		s := string(raw)
		rec.StdoutBytes = len(s)
		rec.StdoutEstTk = spec.EstimateTokens(s)
		return rec, truncatePreview(s, 48000)

	case "write_file":
		var args struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		_ = json.Unmarshal(tc.Arguments, &args)
		rec.Command = "write_file " + args.Path
		rec.Category = spec.TurnExecution
		safePath, err := resolveWorkspacePath(workDir, args.Path)
		if err != nil {
			rec.Failed = true
			rec.ExitCode = 2
			rec.DurationMs = time.Since(start).Milliseconds()
			return rec, "error: " + err.Error()
		}
		if err := os.MkdirAll(filepath.Dir(safePath), 0o755); err != nil {
			rec.Failed = true
			rec.ExitCode = 1
			rec.DurationMs = time.Since(start).Milliseconds()
			return rec, "error: " + err.Error()
		}
		if err := os.WriteFile(safePath, []byte(args.Content), 0o600); err != nil {
			rec.Failed = true
			rec.ExitCode = 1
			rec.DurationMs = time.Since(start).Milliseconds()
			return rec, "error: " + err.Error()
		}
		rec.DurationMs = time.Since(start).Milliseconds()
		return rec, fmt.Sprintf("wrote %d bytes to %s", len(args.Content), args.Path)

	default:
		rec.Failed = true
		rec.ExitCode = 2
		rec.DurationMs = time.Since(start).Milliseconds()
		return rec, fmt.Sprintf("error: unknown tool %q", tc.Name)
	}
}

func resolveWorkspacePath(workDir, rel string) (string, error) {
	if rel == "" || filepath.IsAbs(rel) {
		return "", fmt.Errorf("path %q must be relative to workspace", rel)
	}
	absWork, err := filepath.Abs(workDir)
	if err != nil {
		return "", err
	}
	target := filepath.Clean(filepath.Join(absWork, rel))
	if target != absWork && !strings.HasPrefix(target, absWork+string(os.PathSeparator)) {
		return "", fmt.Errorf("path %q escapes workspace", rel)
	}
	return target, nil
}
