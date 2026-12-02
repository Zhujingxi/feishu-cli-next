package commands

import (
	"context"
	"slices"
	"strings"
	"unicode"

	"github.com/larksuite/cli/extension/command"
)

type guideArgs struct {
	Domain string `flag:"domain" schema:"optional;default=\"all\"" doc:"Comma-separated domains: docs, im, sheets, base, mail, drive, batch, or all"`
	Query  string `flag:"query" schema:"optional" doc:"Rank command examples by case-insensitive keyword matches"`
}

type guideResult struct {
	Guides map[string]string `json:"guides"`
}

var guides = map[string]string{
	"docs": `lark-cli docs +search --query Q (user only)
docs +fetch --doc T
docs +create --title N [--parent-token F] --doc-format markdown --content @body.md
docs +update --doc T --command block_insert_after --block-id ID --doc-format markdown --content @table.md
docs +update --doc T --command block_replace --block-id ID --content @block.xml
docs +update --doc T --command append --doc-format markdown --content @body.md [--revision-id N]
docs +update --doc T --command str_replace --pattern OLD --content NEW
docs +history-list --doc T
For large docs use --scope outline or --scope keyword --keyword 'a|b' first, or pipe +fetch to python3 -c.
For table/block edits or comments fetch --detail with-ids in default XML. Preserve sibling sections/tables. Check post-edit revision_id before drive +add-comment/+add-reply.
Pipe >10KB output or counts/aggregates over >10 rows to python3 -c.`,
	"im": `lark-cli im +chat-search --query WORD
im +chat-messages-list --chat-id C --page-all --no-reactions
im +threads-messages-list --thread om_OR_omt_ID [--page-all] [--no-reactions]
im +messages-search --query WORD [--chat-id oc_ID] [--no-reactions]
im +messages-send --chat-id oc_ID|--user-id ou_ID --text TEXT|--markdown MD [--as bot|user] [--idempotency-key KEY]
im +messages-reply --message-id om_ID [--reply-in-thread] --text TEXT|--markdown MD
im +flag-create --message-id om_ID (user only)
im reactions create --params '{"message_id":"om_ID"}' --data '{"reaction_type":{"emoji_type":"SMILE"}}'
Prefix lark-cli. Start chat/alert/edit audits with +chat-messages-list for edited alerts and thread IDs. Bots need chat access.`,
	"sheets": `lark-cli sheets +workbook-create --title N [--folder-token F] [--sheets '{"sheets":[{"name":"Tab","columns":["A"],"data":[[1]],"dtypes":{"A":"int64"}}]}']
spreadsheet_token + 6-char sheet_id (e.g. 40e8b1) or --sheet-name; never pass a sheet token to base.
+workbook-info
+sheet-create --title N
sheets +sheet-rename --spreadsheet-token T --sheet-id ID --title TAB
+table-get --range R
+cells-get --range R --include value,formula
Values inline. Formula/styled cells stay objects.
+cells-set --range R --cells '[[{"value":1,"cell_styles":{"font_weight":"bold"}},{"formula":"=A1"}]]'
sheets +formula-verify --spreadsheet-token T --sheet-name N --range R --exit-on-error
Use one +batch to write formulas → +formula-verify --exit-on-error → +cells-get --include value,formula. Numbers may be strings. SUM skips text (cell_styles.number_format == "@").
Pipe >10KB output or counts/aggregates over >10 rows to python3 -c.`,
	"base": `lark-cli base +base-create --name N --folder-token F
lark-cli base +table-create --base-token TOKEN --name Rollup --fields '[{"name":"Category","type":"text"},{"name":"Count","type":"number"}]'
+base-create --table-name deletes a table. The first field is primary.
IDs: base_token + tbl... table_id. --base-token T --table-id I
base +field-list # pre-write
base +view-list
base +field-create --json '{"name":"Status","type":"text"}'
base +record-list --format json --limit 100
+record-list compacts rows into records._rows with record_id in _cols[0].
base +record-batch-create --json '{"create_records":[{"Category":"Ops","Count":3}]}'
base +record-batch-update --json '{"update_records":{"recID":{"Col":1}}}'
base +record-upsert [--record-id R] --json '{"Count":3}'
Selects: {"Priority":["High"],"Status":["Open"]}. Numbers raw, checkboxes boolean.
Pipe >10KB output or counts/aggregates over >10 rows to python3 -c.`,
	"mail": `lark-cli mail +triage --query WORD [--max 10]
lark-cli mail +message --message-id ID
lark-cli mail +messages --message-ids ID1,ID2
lark-cli mail +send --to ADDRESS --subject SUBJECT --body BODY [--cc ADDRESS]
lark-cli mail +reply --message-id ID --body BODY
lark-cli mail +draft-edit --draft-id ID --set-subject SUBJECT
lark-cli mail +draft-edit --draft-id ID --inspect
Inspect before editing a draft body. Use --body BODY for a full body replacement or --patch-file FILE with set_reply_body to preserve quotes. Get its shape with --print-patch-template. +send and +reply save drafts by default. Use --confirm-send only after the user confirms recipients and content. Writes use --as user. --attach paths are relative.`,
	"drive": `lark-cli drive +add-comment --doc TOKEN --type docx --block-id ID --content '[{"type":"text","text":"Comment"}]' # Create a local comment
drive +add-reply --token TOKEN --type docx --comment-id ID --content '[{"type":"text","text":"Reply"}]' # Reply to a local comment
drive +batch-query-comments --token TOKEN --type docx --comment-ids ID1,ID2 --need-relation
drive +list-replies --token TOKEN --type docx --comment-id ID
drive +delete --file-token TOKEN --type docx
Prefix with lark-cli. Fetch the anchor with docs +fetch --detail with-ids. Use data.comment_id from +add-comment to reply. +list-replies includes the original comment first.
Exit 10: stop, report exit code 10, ask "Please confirm if you want me to proceed". Omit --yes. Use --dry-run directly for a single-command preview.`,
	"batch": `lark-cli next +batch --plan '{"steps":[{"id":"c","args":["docs","+create","--title","Notes"]},{"id":"u","args":["docs","+update","--doc","{{steps.c.data.document_id}}","--command","append","--content","<p>Updated</p>"]},{"id":"f","depends_on":["u"],"args":["docs","+fetch","--doc","{{steps.c.data.document_id}}"]},{"id":"h","depends_on":["u"],"args":["docs","+history-list","--doc","{{steps.c.data.document_id}}"]}]}'
Templates imply dependencies. Use depends_on for other ordering. ID aliases after .data. include document_id, spreadsheet_token, sheet_id, table_id, field_id, record_id, chat_id, message_id, thread_id, comment_id.
Pipe >10KB output or counts/aggregates over >10 rows to python3 -c. Read _full_output_file if spilled.
Exit 10: stop, report exit code 10, ask "Please confirm if you want me to proceed". Omit --yes. For a single-command preview pass --dry-run on that command.`,
}

func IsGuideDomain(name string) bool {
	_, ok := guides[name]
	return ok || name == "all"
}

func guideDefinition() command.Definition[guideArgs, guideResult] {
	return command.Definition[guideArgs, guideResult]{
		Metadata: metadata("+guide", "Show compact command examples for common workflows", command.RiskRead),
		Output: command.OutputDefinition{
			Mode: command.OutputFixedJSON, DisableHTMLEscaping: true,
			Data: command.DataDefinition{Shape: command.ObjectShape{Fields: []command.ValueField{{
				Name: "guides", Required: true, Description: "Command examples and gotchas keyed by domain",
				Shape: command.ObjectShape{AdditionalProperties: true, AdditionalPropertiesShape: command.StringShape{}},
			}}}},
		},
		Hooks: command.Hooks[guideArgs, guideResult]{
			Execute: func(_ context.Context, _ command.CommandContext, args *guideArgs) (command.Result[guideResult], error) {
				if strings.TrimSpace(args.Domain) == "" {
					return command.Success(findGuides(args.Query)), nil
				}
				domains := strings.Split(args.Domain, ",")
				for index, domain := range domains {
					domain = strings.TrimSpace(domain)
					if !IsGuideDomain(domain) {
						return command.Result[guideResult]{}, command.ValidationErrorf("unknown guide domain %q", domain).WithParam("--domain")
					}
					domains[index] = domain
				}
				return command.Success(findGuides(args.Query, domains...)), nil
			},
		},
	}
}

func findGuides(query string, domains ...string) guideResult {
	result := guideResult{Guides: make(map[string]string)}
	keywords := make(map[string]struct{})
	for _, keyword := range strings.FieldsFunc(strings.ToLower(query), func(char rune) bool {
		return unicode.IsSpace(char) || char == '_' || char == '-'
	}) {
		keywords[keyword] = struct{}{}
	}
	all := len(domains) == 0 || slices.Contains(domains, "all")
	highest := 0
	for name, guide := range guides {
		if !all && !slices.Contains(domains, name) {
			continue
		}
		if len(keywords) == 0 {
			result.Guides[name] = guide
			continue
		}
		var matches []string
		for _, line := range strings.Split(guide, "\n") {
			searchable := strings.ToLower(name + " " + line)
			score := 0
			for keyword := range keywords {
				if strings.Contains(searchable, keyword) {
					score++
				}
			}
			if score == 0 || score < highest {
				continue
			}
			if score > highest {
				highest = score
				clear(result.Guides)
				matches = matches[:0]
			}
			matches = append(matches, line)
		}
		if len(matches) > 0 {
			result.Guides[name] = strings.Join(matches, "\n")
		}
	}
	if len(result.Guides) == 0 && !all {
		for _, name := range domains {
			result.Guides[name] = guides[name]
		}
	}
	return result
}
