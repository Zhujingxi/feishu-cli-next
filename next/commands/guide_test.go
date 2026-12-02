package commands

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/larksuite/cli/errs"
	"github.com/larksuite/cli/extension/command"
	"github.com/larksuite/cli/extension/command/commandtest"
)

func TestGuideDefinition(t *testing.T) {
	execution, err := commandtest.Execute(context.Background(), commandtest.New(t), command.IdentityUser,
		guideDefinition(), &guideArgs{Domain: "all"})
	if err != nil {
		t.Fatal(err)
	}
	const maxGuideBytes = 920
	for _, domain := range []string{"docs", "im", "sheets", "base", "mail", "drive", "batch"} {
		guide := execution.Data.Guides[domain]
		if !strings.HasPrefix(guide, "lark-cli ") || len(guide) > maxGuideBytes {
			t.Errorf("%q guide missing command examples or too large (%d bytes)", domain, len(guide))
		}
	}
}

func TestGuideDomainSelection(t *testing.T) {
	run := func(domain, query string) (guideResult, error) {
		execution, err := commandtest.Execute(context.Background(), commandtest.New(t), command.IdentityUser,
			guideDefinition(), &guideArgs{Domain: domain, Query: query})
		return execution.Data, err
	}
	for _, sample := range []struct {
		domain, query string
		want          map[string]string
	}{
		{"", "", guides},
		{"all", "", guides},
		{"docs, im,sheets,base,docs", "", map[string]string{"docs": guides["docs"], "im": guides["im"], "sheets": guides["sheets"], "base": guides["base"]}},
		{"docs,im", "unknownkeyword", map[string]string{"docs": guides["docs"], "im": guides["im"]}},
		{"docs,sheets", "rename sheet tab", map[string]string{"sheets": "sheets +sheet-rename --spreadsheet-token T --sheet-id ID --title TAB"}},
	} {
		result, err := run(sample.domain, sample.query)
		if err != nil || !maps.Equal(result.Guides, sample.want) {
			t.Errorf("domain %q query %q = %#v, %v", sample.domain, sample.query, result, err)
		}
	}
	for _, domain := range []string{"docs,unknown,im", "all,unknown", "docs,,im"} {
		_, err := run(domain, "")
		var validation *errs.ValidationError
		if !errors.As(err, &validation) || validation.Subtype != errs.SubtypeInvalidArgument || validation.Param != "--domain" {
			t.Errorf("domain %q returned %v, want invalid argument for --domain", domain, err)
		}
	}
}

func TestGuideBaseTableSchema(t *testing.T) {
	guide := findGuides("", "base").Guides["base"]
	const example = `lark-cli base +table-create --base-token TOKEN --name Rollup --fields '[{"name":"Category","type":"text"},{"name":"Count","type":"number"}]'`
	if !strings.Contains(guide, example) || !strings.Contains(guide, "The first field is primary.") {
		t.Errorf("Base guide is missing the primary text and number field example:\n%s", guide)
	}
}

func TestGuideWorkflowGuardrails(t *testing.T) {
	for domain, signatures := range map[string][]string{
		"docs":   {"--detail with-ids in default XML", "Preserve sibling", "post-edit revision_id before drive +add-comment/+add-reply", "--scope outline or --scope keyword --keyword 'a|b' first, or pipe +fetch to python3 -c"},
		"im":     {"im +chat-messages-list --chat-id C --page-all --no-reactions", "Start chat/alert/edit audits"},
		"sheets": {"sheets +formula-verify --spreadsheet-token T --sheet-name N --range R --exit-on-error", "one +batch to write formulas → +formula-verify --exit-on-error → +cells-get --include value,formula", `cell_styles.number_format == "@"`, "6-char sheet_id (e.g. 40e8b1)", "never pass a sheet token to base"},
		"base":   {"base +base-create --name N --folder-token F", "base +table-create --base-token", `{"Priority":["High"],"Status":["Open"]}`, "checkboxes boolean", `base +record-batch-update --json '{"update_records":{"recID":{"Col":1}}}'`, "base_token + tbl... table_id", "records._rows with record_id in _cols[0]"},
		"batch":  {"report exit code 10", "Please confirm if you want me to proceed", "Omit --yes", "pass --dry-run on that command"},
	} {
		for _, signature := range signatures {
			if !strings.Contains(guides[domain], signature) {
				t.Errorf("%s guide missing %q", domain, signature)
			}
		}
	}
	for _, domain := range []string{"docs", "sheets", "base", "batch"} {
		if !strings.Contains(guides[domain], "Pipe >10KB output or counts/aggregates over >10 rows to python3 -c") {
			t.Errorf("%s guide missing large-output handling", domain)
		}
	}
}

func TestGuideSearch(t *testing.T) {
	result := findGuides("CELLS GET", "all")
	if len(result.Guides) != 1 || !strings.Contains(result.Guides["sheets"], "+cells-get") ||
		strings.Contains(result.Guides["sheets"], "+cells-set") {
		t.Fatalf("cross-domain search = %#v", result)
	}
	for _, sample := range []struct {
		domain, query, signature string
	}{
		{"docs", "update revision-id", "--command append"},
		{"im", "threads no-reactions", "--thread"},
		{"im", "reactions emoji_type", `"reaction_type":{"emoji_type":"SMILE"}`},
		{"sheets", "workbook-create dtypes", `--sheets '{"sheets":[{"name":"Tab","columns":["A"],"data":[[1]],"dtypes":{"A":"int64"}}]}'`},
		{"sheets", "cells-set font_weight", `"cell_styles":{"font_weight":"bold"}`},
		{"base", "record-batch-create create_records", `--json '{"create_records":[{"Category":"Ops","Count":3}]}'`},
		{"mail", "draft-edit subject", "--draft-id ID --set-subject SUBJECT"},
	} {
		result := findGuides(sample.query, "all")
		if len(result.Guides) != 1 || !strings.Contains(result.Guides[sample.domain], sample.signature) {
			t.Errorf("search %q = %#v, want %s guide containing %q", sample.query, result, sample.domain, sample.signature)
		}
	}
}

func TestGuideSearchPartialMatches(t *testing.T) {
	for _, sample := range []struct {
		domain, query, wantDomain string
		signatures                []string
	}{
		{"all", "local comment create quote reply verify", "drive", []string{"+add-comment --doc", "+add-reply --token"}},
		{"sheets", "rename sheet tab", "sheets", []string{"+sheet-rename --spreadsheet-token T --sheet-id ID --title TAB"}},
		{"docs", "update block_insert_after table markdown", "docs", []string{"--command block_insert_after --block-id ID --doc-format markdown"}},
	} {
		t.Run(sample.query, func(t *testing.T) {
			result := findGuides(sample.query, sample.domain)
			remaining := result.Guides[sample.wantDomain]
			for _, signature := range sample.signatures {
				_, rest, found := strings.Cut(remaining, signature)
				if !found {
					t.Fatalf("search = %#v, want %q in order", result, signature)
				}
				remaining = rest
			}
			if len(result.Guides) != 1 || strings.Contains(result.Guides[sample.wantDomain], "+delete ") {
				t.Errorf("search returned lower-ranked results: %#v", result)
			}
		})
	}
}

func TestGuideSearchDistinctKeywords(t *testing.T) {
	want := findGuides("local comment create reply", "all").Guides
	got := findGuides("LOCAL-comment_create reply REPLY", "all").Guides
	if !maps.Equal(got, want) || !strings.Contains(got["drive"], "+add-comment") ||
		!strings.Contains(got["drive"], "+add-reply") {
		t.Fatalf("search with duplicate and delimited keywords = %#v, want %#v", got, want)
	}
}

func TestGuideSearchFallback(t *testing.T) {
	full := findGuides("", "mail").Guides
	if len(full) != 1 || !strings.Contains(full["mail"], "--confirm-send") {
		t.Fatalf("mail guide = %#v", full)
	}
	if got := findGuides("rename sheet tab", "mail").Guides; !maps.Equal(got, full) {
		t.Errorf("mail search without matches = %#v, want full mail guide", got)
	}
	if got := findGuides("unknownkeyword", "all").Guides; len(got) != 0 {
		t.Errorf("cross-domain search without matches = %#v, want empty", got)
	}
}

func TestGuideBatchExample(t *testing.T) {
	line := findGuides("history-list", "batch").Guides["batch"]
	raw, found := strings.CutPrefix(line, "lark-cli next +batch --plan '")
	if !found || !strings.HasSuffix(raw, "'") {
		t.Fatalf("missing inline batch plan: %q", line)
	}
	plan, err := parseBatchPlan(strings.TrimSuffix(raw, "'"))
	if err != nil {
		t.Fatal(err)
	}
	instructions := findGuides("aliases", "batch").Guides["batch"]
	for _, alias := range []string{
		"document_id", "spreadsheet_token", "sheet_id", "table_id", "field_id",
		"record_id", "chat_id", "message_id", "thread_id", "comment_id",
	} {
		if !strings.Contains(instructions, alias) {
			t.Errorf("batch guide is missing alias %q", alias)
		}
	}
	dependencies := map[string]string{"c": "", "u": "c", "f": "u,c", "h": "u,c"}
	results := map[string]stepResult{
		"c": {Data: map[string]any{"document": map[string]any{"document_id": "docx123"}}},
	}
	if len(plan.Steps) != len(dependencies) {
		t.Fatalf("batch example has %d steps, want %d", len(plan.Steps), len(dependencies))
	}
	for _, step := range plan.Steps {
		want, known := dependencies[step.ID]
		if !known || strings.Join(step.DependsOn, ",") != want {
			t.Errorf("step %q depends on %v, want %q", step.ID, step.DependsOn, want)
		}
		if step.ID == "c" {
			continue
		}
		args, err := resolveStepArgs(step.Args, results)
		if err != nil {
			t.Fatal(err)
		}
		if len(args) < 4 || args[2] != "--doc" || args[3] != "docx123" {
			t.Errorf("step %q args = %q, want --doc docx123", step.ID, args)
		}
	}
}
