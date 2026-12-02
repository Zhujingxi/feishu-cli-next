package coverage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSubcommandsAndUpstreamCoverageMD(t *testing.T) {
	helpSample := `Document operations

Usage:
  lark-cli docs [command]

Available Commands:
  +create      Create a doc
  +fetch       Fetch a doc
  help         Help about any command

Flags:
  -h, --help   help for docs
`
	subs := parseSubcommands(helpSample)
	if len(subs) != 2 || subs[0] != "+create" || subs[1] != "+fetch" {
		t.Fatalf("unexpected subcommands: %v", subs)
	}

	dir := t.TempDir()
	domDir := filepath.Join(dir, "docs")
	if err := os.MkdirAll(domDir, 0o755); err != nil {
		t.Fatal(err)
	}
	covMD := `| Status | Cmd | Type |
| --- | --- | --- |
| ✓ | docs +create | shortcut |
| ✕ | docs +fetch | shortcut |
`
	if err := os.WriteFile(filepath.Join(domDir, "coverage.md"), []byte(covMD), 0o644); err != nil {
		t.Fatal(err)
	}

	inv := &Inventory{
		Binary:  "/bin/lark-cli",
		Domains: []string{"docs"},
		Leaves: []LeafCommand{
			{Domain: "docs", FullName: "docs +create", HelpExitOK: true, ErrorContractChecked: true, ErrorContractOK: true, HelpEstTokens: 400},
			{Domain: "docs", FullName: "docs +fetch", HelpExitOK: true, ErrorContractChecked: true, ErrorContractOK: true, HelpEstTokens: 350},
		},
	}
	rep, err := BuildReport(inv, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if rep.SurfaceVerified != 2 || rep.SurfacePct != 100.0 {
		t.Fatalf("expected 100%% surface coverage, got %d/%d (%.1f%%)", rep.SurfaceVerified, rep.TotalLeaves, rep.SurfacePct)
	}
	if rep.UpstreamE2E != 1 || rep.UpstreamE2EPct != 50.0 {
		t.Fatalf("expected 50%% upstream E2E coverage, got %d/%d", rep.UpstreamE2E, rep.TotalLeaves)
	}
	md := RenderMarkdown(rep, true)
	if !strings.Contains(md, "2 / 2 (100.0%)") {
		t.Fatalf("unexpected markdown:\n%s", md)
	}
}
