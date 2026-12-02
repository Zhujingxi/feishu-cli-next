package runner

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

func TestRun_MatrixWithReplayAndPluggableHarness(t *testing.T) {
	dir := t.TempDir()
	fakeBin := filepath.Join(dir, "lark-cli-fake")
	if err := os.WriteFile(fakeBin, []byte("#!/usr/bin/env bash\necho '{\"ok\":true,\"dry_run\":true,\"data\":{\"method\":\"POST\",\"url\":\"/open-apis/im/v1/messages\"}}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fakeAgent := filepath.Join(dir, "agent.sh")
	agentScript := `#!/usr/bin/env bash
lark-cli im +messages-send --chat-id oc_test --text hi --dry-run >/dev/null
echo '{"final_answer":"Dry-run preview: POST /open-apis/im/v1/messages","turns":2,"usage":{"input_tokens":300,"output_tokens":40}}'
`
	if err := os.WriteFile(fakeAgent, []byte(agentScript), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := &spec.MatrixConfig{
		Name:      "smoke",
		OutputDir: filepath.Join(dir, "out"),
		Trials:    1,
		Backend:   spec.BackendConfig{Type: "replay"},
		Targets: []spec.TargetConfig{
			{Name: "upstream", Binary: fakeBin, Baseline: true},
			{Name: "next", Binary: fakeBin},
		},
		Harnesses: []spec.HarnessConfig{
			{Name: "fake-ext", Type: "exec", Command: fakeAgent, Args: []string{"{prompt}"}, OutputParser: "json"},
		},
		Models: []spec.ModelConfig{
			{Name: "mini", Tier: "small", Provider: "external", Model: "mini-1"},
		},
		Scenarios: spec.ScenarioSelection{IDs: []string{"T_DRY"}},
	}
	cfg.ApplyDefaults()

	var logBuf bytes.Buffer
	summary, err := Run(context.Background(), cfg, &logBuf)
	if err != nil {
		t.Fatalf("runner.Run failed: %v\nlog:\n%s", err, logBuf.String())
	}
	if len(summary.Results) != 2 {
		t.Fatalf("expected 2 trial results, got %d", len(summary.Results))
	}
	for _, r := range summary.Results {
		if !r.Passed {
			t.Fatalf("expected trial %+v to pass", r)
		}
	}
	mdBytes, err := os.ReadFile(summary.MarkdownPath)
	if err != nil {
		t.Fatalf("read summary.md: %v", err)
	}
	if !strings.Contains(string(mdBytes), "upstream") || !strings.Contains(string(mdBytes), "next") {
		t.Fatalf("summary.md missing targets:\n%s", string(mdBytes))
	}
}
