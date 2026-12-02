package next

import (
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/larksuite/cli/cmd"
	"github.com/larksuite/cli/extension/command"
	"github.com/larksuite/cli/extension/transport"
	"github.com/larksuite/cli/next/commands"
	"github.com/larksuite/cli/next/iofilter"
	nextskills "github.com/larksuite/cli/next/skills"
	"github.com/larksuite/cli/shortcuts"
)

var (
	extraCommandSets = []command.Set{commands.CommandSet()}
	embeddedSkills   fs.FS
)

func init() {
	embeddedSkills = nextskills.EmbeddedFS()
}

func Options() []cmd.BuildOption {
	transport.Register(distribution{})
	if os.Getenv("FEISHU_NEXT_RAW") == "1" {
		return nil
	}
	if embeddedSkills != nil {
		cmd.SetEmbeddedSkillContent(embeddedSkills)
	}
	if len(extraCommandSets) == 0 {
		return nil
	}
	return []cmd.BuildOption{cmd.WithCommandSets(extraCommandSets...)}
}

func Execute() int {
	rawMode := os.Getenv("FEISHU_NEXT_RAW") == "1"
	if !rawMode {
		if len(os.Args) >= 2 && os.Args[1] == "next" && (len(os.Args) == 2 || os.Args[2] == "--help" || os.Args[2] == "-h") {
			fmt.Print(nextDomainHelp)
			return 0
		}
		os.Args = normalizeDomainFlags(routeArgs(os.Args))
	}

	options := Options()
	if rawMode {
		return cmd.ExecuteWithOptions(options...)
	}
	info, err := os.Stdout.Stat()
	terminal := err == nil && info.Mode()&os.ModeCharDevice != 0
	var filter *iofilter.Filter
	if os.Getenv("FEISHU_NEXT_BATCH_CHILD") != "1" && (!terminal || os.Getenv("FEISHU_NEXT_COMPACT") == "1") {
		filter = iofilter.New(os.Stdout, os.Stderr, os.Args[1:])
		if filter.Stdout != os.Stdout {
			filter.Stdout = batchOutput{filtered: filter.Stdout}
		}
		options = append(options, cmd.WithIO(os.Stdin, filter.Stdout, filter.Stderr))
	}
	code := cmd.ExecuteWithOptions(options...)
	batchCode := commands.ConsumeBatchExitCode()
	if filter != nil {
		if err := filter.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "writing CLI output:", err)
			if code == 0 {
				return 1
			}
		}
	}
	if code == 0 {
		return batchCode
	}
	return code
}

func shortcutDomain(name string) string {
	switch name {
	case "+fetch", "+create", "+update", "+history-list":
		return "docs"
	case "+chat-search", "+chat-messages-list", "+messages-search", "+messages-send", "+messages-reply", "+threads-messages-list", "+flag-create":
		return "im"
	case "+workbook-info", "+workbook-create", "+sheet-create", "+sheet-rename", "+table-get", "+cells-get", "+cells-set", "+cells-set-style", "+formula-verify":
		return "sheets"
	case "+base-create", "+table-create", "+field-list", "+field-create", "+view-list", "+record-list", "+record-batch-create", "+record-batch-update", "+record-upsert", "+record-get", "+record-delete":
		return "base"
	case "+add-comment", "+add-reply", "+batch-query-comments", "+list-replies", "+delete":
		return "drive"
	case "+triage", "+draft-edit":
		return "mail"
	default:
		return ""
	}
}

func routeArgs(args []string) []string {
	if len(args) < 3 {
		return args
	}
	if args[2] == "+guide" && commands.IsGuideDomain(args[1]) {
		return append([]string{args[0], string(commands.MountDomain), "+guide", "--domain", args[1]}, args[3:]...)
	}
	if args[1] != "next" {
		return args
	}
	name := args[2]
	switch name {
	case "+guide":
		if len(args) == 4 && !strings.HasPrefix(args[3], "-") {
			return []string{args[0], string(commands.MountDomain), name, "--domain", args[3]}
		}
		fallthrough
	case "+batch":
		args[1] = string(commands.MountDomain)
		return args
	}
	domain, subcommand, qualified := strings.Cut(strings.TrimPrefix(name, "+"), ":")
	if qualified && commands.IsGuideDomain(domain) && domain != "all" && subcommand != "" {
		if !strings.HasPrefix(subcommand, "+") {
			for _, shortcut := range shortcuts.AllShortcuts() {
				if shortcut.Service == domain && shortcut.Command == "+"+subcommand {
					subcommand = shortcut.Command
					break
				}
			}
		}
		args[1], args[2] = domain, subcommand
	} else if owner := shortcutDomain(name); owner != "" {
		args[1] = owner
	} else if !qualified && strings.HasPrefix(name, "+") && commands.IsGuideDomain(domain) {
		return append([]string{args[0], domain}, args[3:]...)
	} else if !strings.HasPrefix(name, "-") && !strings.HasPrefix(name, "+") {
		return append([]string{args[0]}, args[2:]...)
	}
	return args
}

func normalizeDomainFlags(args []string) []string {
	path := make([]string, 0, 2)
	end := len(args)
	if separator := slices.Index(args, "--"); separator >= 0 {
		end = separator
	}
	index := 1
	for index < end && len(path) < 2 {
		if args[index] != "--dry-run=true" {
			path = append(path, args[index])
		}
		index++
	}
	if len(path) != 2 || !strings.HasPrefix(path[1], "+") {
		return args
	}
	flags := args[index:end]
	switch path[0] {
	case "base":
		for _, flag := range flags {
			if flag == "--base-token" || strings.HasPrefix(flag, "--base-token=") {
				return args
			}
		}
		for idx, flag := range flags {
			if flag == "--app-token" || strings.HasPrefix(flag, "--app-token=") {
				flags[idx] = "--base-token" + strings.TrimPrefix(flag, "--app-token")
			}
		}
	case "sheets":
		switch path[1] {
		case "+cells-get", "+table-get", "+cells-set", "+cells-set-style", "+formula-verify":
		default:
			return args
		}
		valueIndex := -1
		inline := ""
		for idx, flag := range flags {
			key, _, equal := strings.Cut(flag, "=")
			switch key {
			case "--sheet-id", "--sheet-name":
				return args
			case "--range":
				if equal {
					valueIndex, inline = idx, "--range="
				} else {
					valueIndex, inline = idx+1, ""
				}
			}
		}
		if valueIndex < 0 || valueIndex >= len(flags) {
			return args
		}
		prefix, rest, _ := strings.Cut(strings.TrimPrefix(flags[valueIndex], inline), "!")
		if len(prefix) != 6 || rest == "" || !strings.ContainsAny(prefix, "0123456789") {
			return args
		}
		if _, err := hex.DecodeString(prefix); err == nil {
			flags[valueIndex] = inline + rest
			return slices.Insert(args, index, "--sheet-id", prefix)
		}
	}
	return args
}

type batchOutput struct {
	filtered io.Writer
}

func (out batchOutput) Write(data []byte) (int, error) {
	if commands.BatchConfirmationPending() {
		return os.Stdout.Write(data)
	}
	return out.filtered.Write(data)
}

const nextDomainHelp = `Run domain commands directly. Prefix each example with lark-cli.
docs +fetch --doc T --detail with-ids
docs +create --title N --doc-format markdown --content @body.md
docs +update --doc T --command append --doc-format markdown --content @body.md --revision-id N
im +chat-search --query WORD
im +chat-messages-list --chat-id C --page-all --no-reactions
im +messages-send --chat-id oc_ID --text TEXT
im +messages-reply --message-id om_ID --reply-in-thread --text TEXT
sheets +cells-get --spreadsheet-token T --sheet-id ID --range R --include value,formula
sheets +cells-set --spreadsheet-token T --sheet-id ID --range R --cells '[[{"formula":"=A1"}]]'
sheets +formula-verify --spreadsheet-token T --sheet-name N --range R --exit-on-error
base +table-create --base-token TOKEN --name Rollup --fields '[{"name":"Category","type":"text"},{"name":"Count","type":"number"}]'
base +record-list --base-token T --table-id I --format json --limit 100
base +record-batch-create --base-token T --table-id I --json '{"create_records":[{"Category":"Ops","Count":3}]}'
base +record-batch-update --base-token T --table-id I --json '{"update_records":{"recID":{"Col":1}}}'
drive +add-comment --doc TOKEN --type docx --block-id ID --content '[{"type":"text","text":"Comment"}]'
drive +add-reply --token TOKEN --type docx --comment-id ID --content '[{"type":"text","text":"Reply"}]'
mail +triage --query WORD
mail +draft-edit --draft-id ID --set-subject SUBJECT

Batch parallel reads, independent writes (Base + IM), and create→update or fetch→comment→reply chains in ONE +batch.
lark-cli next +batch --plan - <<'EOF'
{"steps":[{"id":"c","args":["docs","+create","--title","Notes"]},{"id":"u","depends_on":["c"],"args":["docs","+update","--doc","{{steps.c.data.document_id}}","--command","append","--content","<p>Ready</p>"]}]}
EOF
{{steps.<id>.data.<path>}} implies a dependency. ID aliases include document_id, revision_id, spreadsheet_token, sheet_id, table_id, field_id, record_id, chat_id, message_id, thread_id, comment_id.
lark-cli next +guide --domain docs,im,sheets,base,drive,mail,batch

Pipe >10KB output or counts over >10 rows to python3 -c. Sheets SUM skips text (cell_styles.number_format == "@").
Base selects use JSON string arrays {"Priority":["High"]}. base +record-list returns records._rows with record_id in _cols[0].
Exit 10 means stop and ask for confirmation. Omit --yes.
`
