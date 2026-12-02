package harness

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

func TestCodexMatrixCommand(t *testing.T) {
	cfg, err := spec.LoadMatrixConfig("../../configs/codex-sol-low.yaml")
	if err != nil {
		t.Fatal(err)
	}
	model := cfg.Models[0]
	if model.ReasoningEffort != "low" || model.Model != "gpt-6.2-sol" {
		t.Fatal(model)
	}
	adapter := ExternalHarness{cfg: cfg.Harnesses[0]}
	input := RunInput{Model: model, Prompt: "--task\nwith spaces"}
	env := []string{"PATH=/tmp/eval dir/.eval-bin:/usr/bin"}
	command, args, parser := adapter.resolveCommand(input, "Use the \"CLI\".", env)
	want := []string{"exec", "--json", "--ephemeral", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox",
		"-c", "allow_login_shell=false", "-c", `developer_instructions="Use the \"CLI\"."`,
		"-m", "gpt-6.2-sol", "-c", `model_reasoning_effort="low"`,
		"-c", `shell_environment_policy.set.PATH="/tmp/eval dir/.eval-bin:/usr/bin"`, "--", input.Prompt}
	if command != "codex" || !slices.Equal(args, want) || parser != "codex-json" {
		t.Fatalf("%s %#v (%s)", command, args, parser)
	}
	input.Model.ReasoningEffort = ""
	_, args, _ = adapter.resolveCommand(input, "", env)
	want = []string{"exec", "--json", "--ephemeral", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox",
		"-c", "allow_login_shell=false", "-m", "gpt-6.2-sol",
		"-c", `shell_environment_policy.set.PATH="/tmp/eval dir/.eval-bin:/usr/bin"`, "--", input.Prompt}
	if !slices.Equal(args, want) {
		t.Fatalf("got %q, want %q", args, want)
	}
}

func TestCodexTrialHome(t *testing.T) {
	fixtures := t.TempDir()
	hostHome := filepath.Join(fixtures, "host")
	customCodexHome := filepath.Join(fixtures, "custom-codex")
	t.Setenv("HOME", hostHome)
	t.Setenv("PATH", fixtures+string(os.PathListSeparator)+os.Getenv("PATH"))

	writeFixture := func(path, content string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	writeFixture(filepath.Join(fixtures, "codex"), `#!/bin/sh
set -eu
printf '%s\n' "$HOME" "$CODEX_HOME" "$LARKSUITE_CLI_CONFIG_DIR" > child-env
printf '%s\n' '{"type":"turn.completed"}'
`, 0700)
	writeFixture(filepath.Join(hostHome, ".codex", "auth.json"), `{"source":"home"}`, 0644)
	writeFixture(filepath.Join(customCodexHome, "auth.json"), `{"source":"override"}`, 0644)
	for _, home := range []string{filepath.Join(hostHome, ".codex"), customCodexHome} {
		for _, name := range []string{"config.toml", "memories/note.md", "state.sqlite", "plugins/personal.json"} {
			writeFixture(filepath.Join(home, name), "host state", 0600)
		}
	}
	writeFixture(filepath.Join(hostHome, ".agents", "skills", "personal", "SKILL.md"), "personal skill", 0600)
	upstreamSkills := filepath.Join(fixtures, "upstream-skills")
	nextSkills := filepath.Join(fixtures, "next-skills")
	writeFixture(filepath.Join(upstreamSkills, "lark-doc", "SKILL.md"), "lark-doc", 0600)
	writeFixture(filepath.Join(upstreamSkills, "lark-im", "SKILL.md"), "lark-im", 0600)
	writeFixture(filepath.Join(nextSkills, "lark-next", "SKILL.md"), "lark-next", 0600)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relativeUpstream, err := filepath.Rel(cwd, upstreamSkills)
	if err != nil {
		t.Fatal(err)
	}

	adapter := ExternalHarness{cfg: spec.HarnessConfig{Name: "codex", Type: "Codex"}}
	for _, trial := range []struct {
		name, skillsDir, sourceHome, wantAuth string
		wantSkills                            []string
	}{
		{"upstream", relativeUpstream, "", `{"source":"home"}`, []string{"lark-doc", "lark-im"}},
		{"next", nextSkills, customCodexHome, `{"source":"override"}`, []string{"lark-next"}},
		{"no skills or auth", "", filepath.Join(fixtures, "missing"), "", nil},
	} {
		t.Run(trial.name, func(t *testing.T) {
			t.Setenv("CODEX_HOME", trial.sourceHome)
			workDir := t.TempDir()
			cliConfigDir := t.TempDir()
			_, err := adapter.Run(context.Background(), RunInput{
				WorkDir: workDir,
				Target:  spec.TargetConfig{Name: trial.name, Binary: filepath.Join(fixtures, "lark-cli"), SkillsDir: trial.skillsDir},
				Env: map[string]string{
					"HOME": hostHome, "CODEX_HOME": customCodexHome,
					"LARKSUITE_CLI_CONFIG_DIR": cliConfigDir,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			evalHome := filepath.Join(workDir, ".eval-home")
			codexHome := filepath.Join(evalHome, ".codex")
			childEnv, err := os.ReadFile(filepath.Join(workDir, "child-env"))
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.Join([]string{evalHome, codexHome, cliConfigDir, ""}, "\n"); string(childEnv) != want {
				t.Fatalf("child environment = %q, want %q", childEnv, want)
			}

			codexEntries, err := os.ReadDir(codexHome)
			if err != nil {
				t.Fatal(err)
			}
			if trial.wantAuth == "" {
				if len(codexEntries) != 0 {
					t.Fatalf("unexpected Codex home entries: %v", codexEntries)
				}
			} else {
				if len(codexEntries) != 1 || codexEntries[0].Name() != "auth.json" || codexEntries[0].Type() != 0 {
					t.Fatalf("expected only a regular auth.json in Codex home, got %v", codexEntries)
				}
				info, err := codexEntries[0].Info()
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode().Perm() != 0600 {
					t.Fatalf("auth.json permissions = %o, want 600", info.Mode().Perm())
				}
				auth, err := os.ReadFile(filepath.Join(codexHome, "auth.json"))
				if err != nil || string(auth) != trial.wantAuth {
					t.Fatalf("auth fixture = %q, error = %v", auth, err)
				}
			}

			skillsMount := filepath.Join(evalHome, ".agents", "skills")
			skills, err := os.ReadDir(skillsMount)
			if len(trial.wantSkills) == 0 {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("expected no skills mount, got entries %v, error %v", skills, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, skill := range skills {
				names = append(names, skill.Name())
			}
			if !slices.Equal(names, trial.wantSkills) {
				t.Fatalf("mounted skills = %q, want %q", names, trial.wantSkills)
			}
			for _, name := range names {
				content, err := os.ReadFile(filepath.Join(skillsMount, name, "SKILL.md"))
				if err != nil || string(content) != name {
					t.Fatalf("mounted skill %s content = %q, error = %v", name, content, err)
				}
			}
		})
	}
}

func TestCodexInvalidSkillsDir(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEX_HOME", filepath.Join(root, "no-auth"))
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, filepath.Join(root, "missing")} {
		t.Run(filepath.Base(path), func(t *testing.T) {
			home := filepath.Join(t.TempDir(), ".eval-home")
			err := prepareCodexHome(home, filepath.Join(home, ".codex"), path)
			if err == nil || !strings.Contains(err.Error(), path) {
				t.Fatalf("expected error naming invalid skills directory %q, got %v", path, err)
			}
		})
	}
}

func TestCodexJSONL(t *testing.T) {
	stream := `{"type":"thread.started","thread_id":"example"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"Checking."}}
{"type":"item.started","item":{"id":"item_1","type":"command_execution","status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"ls","aggregated_output":"` + strings.Repeat("x", 5<<20) + `","exit_code":0,"status":"completed"}}
{"type":"item.completed","item":{"id":"item_2","type":"reasoning","text":"Inspect the result"}}
{"type":"item.completed","item":{"id":"item_3","type":"agent_message","text":"First answer."}}
{"type":"turn.completed","usage":{"input_tokens":20,"cached_input_tokens":5,"output_tokens":7,"reasoning_output_tokens":1}}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_4","type":"mcp_tool_call","status":"failed"}}
{"type":"item.completed","item":{"id":"item_5","type":"agent_message","text":"Final answer.\n"}}
{"type":"turn.completed","usage":{"input_tokens":101,"cached_input_tokens":31,"cache_write_input_tokens":7,"output_tokens":16,"reasoning_output_tokens":4}}`
	var run HarnessRun
	err := parseExternalOutput("codex-json", stream, &run)
	if err != nil || run.FinalAnswer != "Final answer.\n" || run.Turns != 4 ||
		run.Tokens != (spec.TokenUsage{InputTokens: 101, CachedTokens: 31, OutputTokens: 16, TotalTokens: 117}) {
		t.Fatalf("parsed %+v, error %v", run, err)
	}
}

func TestCodexUnfinishedStream(t *testing.T) {
	for _, raw := range []string{`{"type":"turn.started"}`, `{"type":"turn.failed","error":{"message":"request failed"}}`, "incomplete {"} {
		if err := parseExternalOutput("codex-json", raw, &HarnessRun{}); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestShimSubshellFullOutput(t *testing.T) {
	dir := t.TempDir()
	stdout := strings.Repeat("a", 65535) + strings.Repeat("数据", 5000)
	stderr := strings.Repeat("failed\r\n", 1000) + "\xff"
	for name, text := range map[string]string{"out": stdout, "err": stderr} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(dir, "target $CLI")
	if err := os.WriteFile(target, []byte("#!/bin/sh\ncat out\ncat err >&2\nexit 7\n"), 0700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "calls.jsonl")
	bin, err := PrepareTargetBin(dir, target, log)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", `(lark-cli schema)`)
	cmd.Dir, cmd.Env = dir, MergeEnv(nil, bin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	var exit *exec.ExitError
	if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != 7 || out.String() != stdout || errOut.String() != stderr {
		t.Fatalf("shim forwarding failed: %v, stdout %d bytes, stderr %d bytes", err, out.Len(), errOut.Len())
	}
	var run HarnessRun
	loadCLITelemetry(log, &run)
	if run.ToolCalls != 1 || run.FailedCalls != 1 {
		t.Fatal(run)
	}
	call := run.ToolRecords[0]
	if call.StdoutHead != stdout[:512] || call.StderrHead != stderr[:512] || call.StdoutBytes != len(stdout) || call.StderrBytes != len(stderr) ||
		call.StdoutEstTk != spec.EstimateTokens(stdout) || call.StderrEstTk != spec.EstimateTokens(stderr) {
		t.Fatal(call)
	}
	piped := exec.Command("bash", "-o", "pipefail", "-c", "lark-cli schema | head -c 1")
	piped.Dir, piped.Env = dir, cmd.Env
	if err := piped.Run(); !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("shim changed exit code when the output pipe closed: %v", err)
	}
}
