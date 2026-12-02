package skills

import (
	"io/fs"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestEntrySkill(t *testing.T) {
	data, err := fs.ReadFile(EmbeddedFS(), "lark-next/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	const maxBytes = 4500
	if len(data) > maxBytes {
		t.Fatalf("entry skill is %d bytes, maximum is %d", len(data), maxBytes)
	}
	if EntryPrompt() != string(data) {
		t.Fatal("entry prompt differs from embedded skill")
	}
	frontmatter, ok := strings.CutPrefix(string(data), "---\n")
	header, body, closed := strings.Cut(frontmatter, "\n---\n")
	if !ok || !closed {
		t.Fatalf("invalid entry skill frontmatter: %q", header)
	}
	var fields struct {
		Name        string            `yaml:"name"`
		Description yaml.Node         `yaml:"description"`
		Metadata    map[string]string `yaml:"metadata"`
	}
	if err := yaml.Unmarshal([]byte(header), &fields); err != nil {
		t.Fatal(err)
	}
	if fields.Name != "lark-next" || fields.Metadata["requires-bins"] != "lark-cli" {
		t.Fatalf("unexpected skill name or metadata: %q, %v", fields.Name, fields.Metadata)
	}
	if fields.Description.Style != yaml.SingleQuotedStyle {
		t.Fatal("expected a single-quoted YAML description")
	}
	const maxDescriptionBytes = 1024
	description := fields.Description.Value
	if !strings.Contains(header, "\ndescription: '"+strings.ReplaceAll(description, "'", "''")+"'\n") ||
		strings.TrimSpace(description) == "" || strings.ContainsAny(description, "\r\n") || len(description) > maxDescriptionBytes {
		t.Fatalf("expected a single-line description within %d bytes, got %d bytes", maxDescriptionBytes, len(description))
	}
	for _, signature := range []string{
		"Turn 1: run below", "SKILL.md once, no --help",
		"ONE +batch for 2+ reads, writes, or create->update/fetch->comment->reply",
		"lark-cli next +batch --plan - <<'EOF'",
		`[{"id":"a","cmd":"..."}]`, "{{steps.ID.data.document_id|revision_id|comment_id}}",
		"Pipe >10KB/>10-row counts to python3 -c (no head-count)", "Exit 10:ask",
		"docs:+fetch --doc T [--doc-format markdown|--detail with-ids]", "+create --title T --parent-token F",
		"+update --doc T --command str_replace --pattern P --content C", "+history-list",
		"im:+chat-search", "+chat-messages-list --chat-id C --page-all --no-reactions",
		"sheets:+workbook-info", "+table-get", "+cells-get", "+cells-set",
		"base:+field-list", "+view-list", "+table-create --name N --fields",
		"+record-list --format json --limit 100", `+record-batch-create --json '{"create_records":[...]}'`,
		`+record-batch-update;selects:["High"]`, "drive:+add-comment/+add-reply", "+delete --file-token T --type docx",
	} {
		if !strings.Contains(description, signature) {
			t.Errorf("entry skill description is missing %q", signature)
		}
	}
	for _, signature := range []string{
		"lark-cli next +batch --plan - <<'EOF'", `{{steps.c.data.document_id}}`,
		`"_const"`, `"_cols"`, `"_rows"`, "`_dict[col]`", `"_absent"`,
		"lark-cli next +guide --domain docs,im,sheets,base", "Skip unasked readback",
		"Pipe >10KB output or counts/aggregates over >10 rows to `python3 -c`", "`_full_output_file`",
		"--command block_insert_after|block_replace --block-id B --doc-format markdown",
		"`--detail with-ids` in default XML", "Preserve sibling sections/tables",
		"one `+batch` for independent final writes (Base+IM)", "`docs +fetch` → `drive +add-comment` → `drive +add-reply`",
		"{{steps.f.data.revision_id}}", "--comment-id {{steps.c.data.comment_id}}",
		"im +chat-messages-list --chat-id C --page-all --no-reactions",
		"im +threads-messages-list --thread",
		`im reactions create --params '{"message_id":"M"}'`,
		"sheets +sheet-rename --sheet-id S", "sheets +cells-set-style --range A1:C1 --font-weight bold",
		"--include value,formula", `--sheets '{"sheets":[{"name":`,
		"sheets +cells-set --range", `"cell_styles"`,
		"sheets +formula-verify --spreadsheet-token T --sheet-name N --range R --exit-on-error",
		"In one `+batch`, write formulas then run verify and cells-get above", `cell_styles.number_format == "@"`,
		"base +base-create --name N --folder-token F", "base +table-create --base-token T --name Tab --fields",
		`base +record-batch-create --json '{"create_records":`,
		"`base +record-list` outputs `records._rows` with `record_id` at `_cols[0]`",
		`{"Priority":["High"],"Status":["Open"]}`, "Number: `8`. Checkbox: `true`.",
		"mail +triage --query",
		"mail +draft-edit --draft-id",
		"drive +add-comment --doc T --type docx --block-id B",
		"drive +add-reply --token T --type docx --comment-id I",
		"drive +batch-query-comments --token T --type docx --comment-ids I",
		"drive +list-replies --token T --type docx --comment-id I",
		`report exit code 10, ask "Please confirm if you want me to proceed". Omit ` + "`--yes`",
		"Preview with `--dry-run`",
	} {
		if !strings.Contains(body, signature) {
			t.Errorf("entry skill is missing %q", signature)
		}
	}
}
