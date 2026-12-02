package coverage

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/report"
	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

// DomainSummary aggregates 3-layer coverage across one domain.
type DomainSummary struct {
	Domain             string   `json:"domain"`
	TotalLeaves        int      `json:"total_leaves"`
	SurfaceVerified    int      `json:"surface_verified"` // Layer A: --help + (optional) typed error contract passed
	ErrorContractOK    int      `json:"error_contract_ok"`
	DryRunSupported    int      `json:"dry_run_supported"`
	UpstreamE2ECovered int      `json:"upstream_e2e_covered"` // Layer B: covered in tests/cli_e2e/<domain>/coverage.md
	AgentObserved      int      `json:"agent_observed"`       // Layer C: actually invoked in agent eval results.jsonl
	CandidatePresent   int      `json:"candidate_present"`
	TotalHelpTokens    int      `json:"total_help_tokens"`
	CandHelpTokens     int      `json:"candidate_help_tokens"`
	SurfacePct         float64  `json:"surface_pct"`
	UpstreamE2EPct     float64  `json:"upstream_e2e_pct"`
	AgentObservedPct   float64  `json:"agent_observed_pct"`
	MissingSurface     []string `json:"missing_surface,omitempty"`
	MissingUpstreamE2E []string `json:"missing_upstream_e2e,omitempty"`
	MissingCandidate   []string `json:"missing_candidate,omitempty"`
}

// Report is the unified 3-layer 100%-coverage ledger.
type Report struct {
	Binary           string          `json:"binary"`
	CandidateBinary  string          `json:"candidate_binary,omitempty"`
	TotalLeaves      int             `json:"total_leaves"`
	SurfaceVerified  int             `json:"surface_verified"`
	UpstreamE2E      int             `json:"upstream_e2e"`
	AgentObserved    int             `json:"agent_observed"`
	SurfacePct       float64         `json:"surface_pct"`
	UpstreamE2EPct   float64         `json:"upstream_e2e_pct"`
	AgentObservedPct float64         `json:"agent_observed_pct"`
	Domains          []DomainSummary `json:"domains"`
	Leaves           []LeafCommand   `json:"leaves"`
}

// BuildReport cross-references the live binary Inventory with optional upstream
// `tests/cli_e2e/<domain>/coverage.md` files and optional agent `results.jsonl` traces.
func BuildReport(inv *Inventory, cliE2EDir string, resultsJSONL string) (*Report, error) {
	e2eCovered := map[string]bool{}
	if cliE2EDir != "" {
		for _, dom := range inv.Domains {
			parsed := parseUpstreamCoverageMD(filepath.Join(cliE2EDir, dom, "coverage.md"))
			for cmd := range parsed {
				e2eCovered[cmd] = true
			}
		}
	}

	agentInvoked := map[string]bool{}
	if resultsJSONL != "" {
		trials, err := report.LoadResultsJSONL(resultsJSONL)
		if err != nil {
			return nil, fmt.Errorf("load results.jsonl: %w", err)
		}
		for _, tr := range trials {
			for _, rec := range tr.ToolRecords {
				for _, leaf := range inv.Leaves {
					if commandInvokesLeaf(rec.Command, leaf.FullName) {
						agentInvoked[leaf.FullName] = true
					}
				}
			}
		}
	}

	byDomain := map[string]*DomainSummary{}
	for _, dom := range inv.Domains {
		byDomain[dom] = &DomainSummary{Domain: dom}
	}

	rep := &Report{
		Binary:          inv.Binary,
		CandidateBinary: inv.CandidateBinary,
		Leaves:          inv.Leaves,
	}

	for _, lc := range inv.Leaves {
		ds := byDomain[lc.Domain]
		if ds == nil {
			ds = &DomainSummary{Domain: lc.Domain}
			byDomain[lc.Domain] = ds
		}
		ds.TotalLeaves++
		rep.TotalLeaves++
		ds.TotalHelpTokens += lc.HelpEstTokens
		if lc.HasDryRun {
			ds.DryRunSupported++
		}

		surfaceOK := lc.HelpExitOK && (!lc.ErrorContractChecked || lc.ErrorContractOK)
		if surfaceOK {
			ds.SurfaceVerified++
			rep.SurfaceVerified++
		} else {
			ds.MissingSurface = append(ds.MissingSurface, lc.FullName)
		}
		if lc.ErrorContractOK {
			ds.ErrorContractOK++
		}
		if lc.CandidatePresent != nil {
			if *lc.CandidatePresent {
				ds.CandidatePresent++
			} else {
				ds.MissingCandidate = append(ds.MissingCandidate, lc.FullName)
			}
		}
		if lc.CandidateHelpTokens != nil {
			ds.CandHelpTokens += *lc.CandidateHelpTokens
		}

		if e2eCovered[lc.FullName] {
			ds.UpstreamE2ECovered++
			rep.UpstreamE2E++
		} else {
			ds.MissingUpstreamE2E = append(ds.MissingUpstreamE2E, lc.FullName)
		}
		if agentInvoked[lc.FullName] {
			ds.AgentObserved++
			rep.AgentObserved++
		}
	}

	domNames := make([]string, 0, len(byDomain))
	for d := range byDomain {
		domNames = append(domNames, d)
	}
	sort.Strings(domNames)
	for _, d := range domNames {
		ds := byDomain[d]
		ds.SurfacePct = pct(ds.SurfaceVerified, ds.TotalLeaves)
		ds.UpstreamE2EPct = pct(ds.UpstreamE2ECovered, ds.TotalLeaves)
		ds.AgentObservedPct = pct(ds.AgentObserved, ds.TotalLeaves)
		rep.Domains = append(rep.Domains, *ds)
	}
	rep.SurfacePct = pct(rep.SurfaceVerified, rep.TotalLeaves)
	rep.UpstreamE2EPct = pct(rep.UpstreamE2E, rep.TotalLeaves)
	rep.AgentObservedPct = pct(rep.AgentObserved, rep.TotalLeaves)
	return rep, nil
}

// RenderMarkdown formats the 3-layer coverage table and lists any uncovered gaps.
func RenderMarkdown(rep *Report, showGaps bool) string {
	var sb strings.Builder
	sb.WriteString("# Function Coverage Report (Auto-Discovered Live Command Tree)\n\n")
	fmt.Fprintf(&sb, "- **Binary**: `%s`\n", rep.Binary)
	if rep.CandidateBinary != "" {
		fmt.Fprintf(&sb, "- **Candidate**: `%s`\n", rep.CandidateBinary)
	}
	fmt.Fprintf(&sb, "- **Total Leaf Commands**: **%d**\n", rep.TotalLeaves)
	fmt.Fprintf(&sb, "- **Layer A — Surface Contract (`--help` + error envelope)**: **%d / %d (%.1f%%)**\n", rep.SurfaceVerified, rep.TotalLeaves, rep.SurfacePct)
	fmt.Fprintf(&sb, "- **Layer B — Live E2E (`tests/cli_e2e`)**: **%d / %d (%.1f%%)**\n", rep.UpstreamE2E, rep.TotalLeaves, rep.UpstreamE2EPct)
	fmt.Fprintf(&sb, "- **Layer C — Observed in Agent Eval (`results.jsonl`)**: **%d / %d (%.1f%%)**\n\n", rep.AgentObserved, rep.TotalLeaves, rep.AgentObservedPct)

	sb.WriteString("| Domain | Leaves | Layer A Surface | Dry-Run Cap | Layer B Live E2E | Layer C Agent | Total Help Est. Tokens |\n")
	sb.WriteString("|---|---:|---:|---:|---:|---:|---:|\n")
	for _, d := range rep.Domains {
		fmt.Fprintf(&sb, "| `%s` | %d | %d/%d (%.1f%%) | %d | %d/%d (%.1f%%) | %d/%d (%.1f%%) | %d |\n",
			d.Domain, d.TotalLeaves,
			d.SurfaceVerified, d.TotalLeaves, d.SurfacePct,
			d.DryRunSupported,
			d.UpstreamE2ECovered, d.TotalLeaves, d.UpstreamE2EPct,
			d.AgentObserved, d.TotalLeaves, d.AgentObservedPct,
			d.TotalHelpTokens,
		)
	}

	if showGaps {
		for _, d := range rep.Domains {
			if len(d.MissingSurface) > 0 {
				fmt.Fprintf(&sb, "\n### `%s` — Surface Contract Failures (%d)\n", d.Domain, len(d.MissingSurface))
				for _, c := range d.MissingSurface {
					fmt.Fprintf(&sb, "- `%s`\n", c)
				}
			}
			if len(d.MissingCandidate) > 0 {
				fmt.Fprintf(&sb, "\n### `%s` — Missing in Candidate Binary (%d)\n", d.Domain, len(d.MissingCandidate))
				for _, c := range d.MissingCandidate {
					fmt.Fprintf(&sb, "- `%s`\n", c)
				}
			}
		}
	}
	return sb.String()
}

var reCoverageTableRow = regexp.MustCompile(`^\|\s*✓\s*\|\s*([^|]+?)\s*\|`)

// parseUpstreamCoverageMD extracts ✓-marked leaf commands from upstream tests/cli_e2e/<domain>/coverage.md.
func parseUpstreamCoverageMD(path string) map[string]bool {
	out := map[string]bool{}
	raw, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(raw), "\n") {
		m := reCoverageTableRow.FindStringSubmatch(strings.TrimSpace(line))
		if len(m) >= 2 {
			cmd := strings.TrimSpace(strings.Trim(m[1], "`"))
			cmd = strings.TrimPrefix(cmd, "lark-cli ")
			if cmd != "" {
				out[cmd] = true
			}
		}
	}
	return out
}

func commandInvokesLeaf(shellCmd, leafFullName string) bool {
	norm := strings.Join(strings.Fields(shellCmd), " ")
	return strings.Contains(norm, "lark-cli "+leafFullName)
}

func pct(num, den int) float64 {
	if den == 0 {
		return 100.0
	}
	return (float64(num) / float64(den)) * 100.0
}

// Keep unused import check satisfied if spec is referenced only in inventory.go.
var _ = spec.EstimateTokens
