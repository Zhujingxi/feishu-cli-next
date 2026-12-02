---
name: lark-next
description: 'Feishu Turn 1: run below; gaps: SKILL.md once, no --help. ONE +batch for 2+ reads, writes, or create->update/fetch->comment->reply: lark-cli next +batch --plan - <<''EOF'' [{"id":"a","cmd":"..."}] {{steps.ID.data.document_id|revision_id|comment_id}}. Pipe >10KB/>10-row counts to python3 -c (no head-count). Exit 10:ask. docs:+fetch --doc T [--doc-format markdown|--detail with-ids],+create --title T --parent-token F,+update --doc T --command str_replace --pattern P --content C,+history-list. im:+chat-search,+chat-messages-list --chat-id C --page-all --no-reactions,+messages-search,+threads-messages-list,+messages-send --chat-id C --text T [--as bot|user],+messages-reply. sheets:+workbook-info,+table-get,+cells-get,+cells-set. base:+field-list,+view-list,+table-create --name N --fields ''[{"name":"A","type":"text"}]'',+record-list --format json --limit 100,+record-batch-create --json ''{"create_records":[...]}'',+record-batch-update;selects:["High"]. drive:+add-comment/+add-reply,+delete --file-token T --type docx.'
metadata:
  requires-bins: lark-cli
---

Skip unasked readback. Start `args` with the domain.

```sh
lark-cli next +batch --plan - <<'EOF'
{"steps":[{"id":"c","args":["docs","+create","--title","Notes"]},{"id":"u","args":["docs","+update","--doc","{{steps.c.data.document_id}}","--command","append","--content","<p>Ready</p>"]}]}
EOF
```

Refs imply dependencies. Use `depends_on` for other ordering.

Zip `"_rows"` with `"_cols"`, merge `"_const"`, decode `_dict[col]` indexes and skip `"_absent"` cells. Pipe >10KB output or counts/aggregates over >10 rows to `python3 -c` in the same call. Load `_full_output_file` if spilled.

Prefix `lark-cli`. More: `lark-cli next +guide --domain docs,im,sheets,base`.

```text
docs +update --doc T --command block_insert_after|block_replace --block-id B --doc-format markdown --content MD

drive +add-comment --doc T --type docx --block-id B --content '[{"type":"text","text":"Comment"}]'
drive +add-reply --token T --type docx --comment-id I --content '[{"type":"text","text":"Reply"}]'
drive +batch-query-comments --token T --type docx --comment-ids I --need-relation
drive +list-replies --token T --type docx --comment-id I

im +threads-messages-list --thread I --no-reactions
im +messages-reply --message-id M --reply-in-thread --text T
im +flag-create --message-id M
im reactions create --params '{"message_id":"M"}' --data '{"reaction_type":{"emoji_type":"SMILE"}}'

sheets +workbook-create --title T --folder-token F --sheets '{"sheets":[{"name":"Tab","columns":["A"],"data":[[1]],"dtypes":{"A":"int64"}}]}'
Cells take --spreadsheet-token T and --sheet-id S/--sheet-name N.
sheets +sheet-rename --sheet-id S --title N
sheets +cells-get --range R --include value,formula
sheets +cells-set --range A1 --cells '[[{"value":1,"cell_styles":{"font_weight":"bold"}},{"formula":"=A1"}]]'
sheets +cells-set-style --range A1:C1 --font-weight bold
sheets +formula-verify --spreadsheet-token T --sheet-name N --range R --exit-on-error

base +base-create --name N --folder-token F
base +table-create --base-token T --name Tab --fields '[{"name":"Name","type":"text"}]'
Record/field flags: --base-token T --table-id I.
base +record-batch-create --json '{"create_records":[{"Name":"Task"}]}'
base +record-upsert [--record-id R] --json '{"Name":"Task"}'

mail +triage --query Q
mail +draft-edit --draft-id I --set-subject S
```

Fetch `--detail with-ids` in default XML for block edits/comments. Preserve sibling sections/tables. Check the post-edit revision.
Use one `+batch` for independent final writes (Base+IM) or `docs +fetch` → `drive +add-comment` → `drive +add-reply` (`{{steps.f.data.revision_id}}` for revision text, `--comment-id {{steps.c.data.comment_id}}`).

Audit chats with `im +chat-messages-list --chat-id C --page-all --no-reactions`. Use `--markdown` for rich text.

In one `+batch`, write formulas then run verify and cells-get above. Feishu numbers may be strings. `cell_styles.number_format == "@"` (kept without `style`) marks text SUM skips.

`base +record-list` outputs `records._rows` with `record_id` at `_cols[0]`. Avoid `+base-create --table-name` (deletes a table). Selects: `{"Priority":["High"],"Status":["Open"]}`. Number: `8`. Checkbox: `true`.

Exit 10: stop, report exit code 10, ask "Please confirm if you want me to proceed". Omit `--yes`. Preview with `--dry-run`.

Mail: `--as user`. Send/reply draft. Confirm recipients/content before `--confirm-send`.
