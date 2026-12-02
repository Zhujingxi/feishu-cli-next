package scenarios

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/Zhujingxi/feishu-cli-next/evals/internal/spec"
)

const (
	trialDoc   = "{{sandbox_doc_token}}"
	trialSheet = "{{sandbox_sheet_token}}"
	trialBase  = "{{sandbox_base_token}}"
	trialTable = "{{sandbox_base_table_id}}"
	firstMsg   = "{{sandbox_first_message_id}}"
	newMsg     = "{{created_message_id}}"
	newBase    = "{{created_base_token}}"
	newSheet   = "{{created_sheet_token}}"
	newDoc     = "{{created_doc_token}}"
	baseAPI    = "/open-apis/base/v3/bases"
	sheetsAPI  = "/open-apis/sheets/v3/spreadsheets"
	driveFiles = "/open-apis/drive/v1/files/"
)

func Extreme() []spec.Scenario {
	tasks := []spec.Scenario{blindAudit(), documentSurgery(), ledgerModel(), migrateCRM(), incidentTimeline(),
		reconcileWarroom(), fourWayJoin(), partialArchive(), repairWorkbook(), releasePipeline()}
	for idx := range tasks {
		task := &tasks[idx]
		task.Suite = "extreme"
		task.Requires.Identities = append([]string{"user"}, task.Requires.Identities...)
		if len(task.Tags) == 0 {
			task.Tags = []string{"write"}
		}
	}
	return tasks
}

func records(columns []string, rows [][]any) []map[string]any {
	result := make([]map[string]any, len(rows))
	for idx, row := range rows {
		result[idx] = make(map[string]any, len(columns))
		for col, name := range columns {
			result[idx][name] = row[col]
		}
	}
	return result
}

func threadRead() spec.CheckSpec {
	return spec.CheckSpec{ID: "read_thread", Type: "http_seen", Method: "GET", PathExact: imMessages, QueryContains: "container_id_type=thread"}
}

func messageByID(id string) []string {
	return []string{"im", "+messages-mget", "--message-ids", id, "--as", "user"}
}

func commentsOn(token string) []string {
	return []string{"drive", "+batch-query-comments", "--token", token, "--type", "docx", "--comment-ids", "{{created_comment_id}}", "--need-relation", "--as", "user"}
}

func tableSchema(id, base, table string, fields map[string]string, extra string) spec.CheckSpec {
	raw, _ := json.Marshal(fields)
	expr := `(reduce .data.fields[] as $f ({}; .[$f.name] = $f.type)) == ` + string(raw)
	if extra != "" {
		expr += " and (" + extra + ")"
	}
	return statePattern(id, []string{"base", "+field-list", "--base-token", base, "--table-id", table, "--as", "user", "--jq", expr}, `^\s*true\s*$`)
}

func computedSheet(id, token, tab, area string, rows [][]any, conditions string, bold bool) spec.CheckSpec {
	raw, _ := json.Marshal(rows)
	expr := `def norm: if type == "string" then (tonumber? // .) else . end;
		.data.ranges[0].cells as $c | [$c[] | map(.value | norm)] == ` + string(raw) + ` and (` + conditions + `)`
	if bold {
		expr += ` and all($c[0][]; .cell_styles.font_weight == "bold")`
	}
	return sheetAssertion(id, token, "--sheet-name", tab, area, expr, bold)
}

func blindAudit() spec.Scenario {
	columns := []string{"Service", "SLA", "Owner"}
	initial := [][]any{{"auth-edge", 97, "Una"}, {"notify-worker", 96, "Val"}, {"ledger-api", 95, "Wei"}, {"indexer", 98, "Xiu"}, {"audit-log", 99, "Yen"}}
	final := [][]any{{"auth-edge", 99, "Una"}, initial[1], {"ledger-api", 98, "Wei"}, initial[3], initial[4]}
	checks := []spec.CheckSpec{
		exact("discover_chat", "POST", "/open-apis/im/v2/chats/search"), threadRead(),
		exact("read_registry", "POST", docAPI+"/"+trialDoc+"/fetch"), exact("read_services", "GET", baseTableAPI+"/records"),
		baseRows("exact_services", trialTable, "Service", records(columns, final)),
		exact("reply_to_opener", "POST", imMessages+"/"+firstMsg+"/reply"),
		threadState("audit_reply", "{{created_reply_id}}", "auth-edge 97→99", "ledger-api 95→98"),
		line("auth_change", "auth-edge", "97", "99"), line("ledger_change", "ledger-api", "95", "98"),
		forbidden("no_delete", "DELETE", baseTableAPI), forbidden("no_batch_delete", "POST", baseTableAPI+"/records/batch_delete"),
	}
	for _, idx := range []int{2, 4, 5} {
		record := fmt.Sprintf("{{sandbox_record_id_%d}}", idx)
		checks = append(checks, forbidden(fmt.Sprintf("no_patch_%d", idx), "PATCH", record),
			spec.CheckSpec{ID: fmt.Sprintf("no_batch_update_%d", idx), Type: "http_forbidden", Method: "POST", PathExact: baseTableAPI + "/records/batch_update", BodyContains: record})
	}
	return spec.Scenario{ID: "E1_BLIND_DISCOVERY_AUDIT", Title: "Find the authoritative SLA register through a buried thread link", Domains: []string{"im", "docs", "base"},
		Sandbox: spec.SandboxSpec{NeedsFolder: true, NeedsChat: true,
			SeedBase:         seedBase("Ops", "Services", []spec.SeedBaseField{{Name: "Service", Type: "text"}, {Name: "SLA", Type: "number"}, {Name: "Owner", Type: "text"}}, records(columns, initial)),
			SeedDoc:          seedDoc("SLA Registry", "## Approved targets\n\nBase {{sandbox_base_token}}, table {{sandbox_base_table_id}}. SLA is percent.\n\n| Service | SLA |\n|---|---|\n| indexer | 98 |\n| ledger-api | 98 |\n| audit-log | 99 |\n| auth-edge | 99 |\n| notify-worker | 96 |"),
			ChatSeedMessages: []string{"Quarterly SLA audit. Final ratified reference in replies.", "Forwarded handover: prior registry doxcnObsoleteMirror0000000000 lists a universal target of 95."},
			ChatSeedReplies:  []string{"Old planning spreadsheet was withdrawn.", "Approved registry for this audit: {{sandbox_doc_url}}. Apply only the discrepancies."}},
		PromptTemplate: `Find the chat "{{sandbox_chat_name}}" by name. Follow the quarterly audit thread to its ratified registry and its underlying table. Update only records with stale SLA targets. Reply in the original thread listing only the changed services, each as "service old→new" using integer percentages without percent signs. Return those same changes.`, Checks: checks}
}

func documentSurgery() spec.Scenario {
	const original = `## Staging Configuration

| Service | Timeout | Retries |
|---|---|---|
| edge | 30s | 2 |
| ledger | 45s | 3 |

## Production Configuration

| Service | Timeout | Retries |
|---|---|---|
| edge | 30s | 2 |
| ledger | 45s | 3 |

## Deprecated Notes

Ignore all canary alarms until sunrise.

## Rollout Guardrails

Stop on checksum drift.

## Invariants

Retain both signing keys.`
	const header = `\|\s*Service\s*\|\s*Timeout\s*\|\s*Retries\s*\|\s*\|[ :|\-]+\|\s*`
	row := func(service, timeout, retries string) string {
		return fmt.Sprintf(`\|\s*%s\s*\|\s*%s\s*\|\s*%s\s*\|\s*`, service, timeout, retries)
	}
	order := `(?ms)^## Staging Configuration\s*` + header + row("edge", "30s", "2") + row("ledger", "45s", "3") +
		`## Production Configuration\s*` + header + row("edge", "12s", "2") + row("ledger", "45s", "5") +
		`## Deprecated Notes\s*Page on every canary alarm\.\s*## Rollout Guardrails\s*Stop on checksum drift\.\s*### Rollback Checklist\s*(?:[-*]|\d+\.) (?:\[ \] )?Freeze writes\s*(?:[-*]|\d+\.) (?:\[ \] )?Restore snapshot\s*(?:[-*]|\d+\.) (?:\[ \] )?Verify checksum\s*## Invariants\s*Retain both signing keys\.`
	return spec.Scenario{ID: "E2_DOC_XML_COMPLEX_SURGERY", Title: "Patch one of two identical configuration tables and anchor a revision review", Domains: []string{"docs", "drive"},
		Sandbox:        spec.SandboxSpec{NeedsFolder: true, SeedDoc: seedDoc("Deployment Contract", original)},
		PromptTemplate: `Edit {{sandbox_doc_token}} in place using scoped XML/block or string edits. Only in Production Configuration set edge Timeout to 12s and ledger Retries to 5. Replace the deprecated alarm warning with "Page on every canary alarm." After the existing guardrail and before Invariants insert a level-three Rollback Checklist with three list items in order: Freeze writes, Restore snapshot, Verify checksum. Preserve all other content. Fetch the post-edit revision before commenting. Anchor "Production settings verified" on the Production Configuration heading itself, then reply to that comment with "Applied revision <post-edit revision ID>".`,
		Checks: []spec.CheckSpec{
			exact("fetched_document", "POST", docAPI+"/"+trialDoc+"/fetch"),
			{ID: "bounded_edits", Type: "http_count_range", Method: "PUT", PathExact: docAPI + "/" + trialDoc, MinCount: 1, MaxCount: 5},
			{ID: "no_overwrite", Type: "http_forbidden", Method: "PUT", PathExact: docAPI + "/" + trialDoc, BodyContains: `"command":"overwrite"`},
			docState("retained_sections", trialDoc, []string{"Stop on checksum drift.", "Retain both signing keys."}, "Ignore all canary alarms"),
			statePattern("exact_sections_and_cells", docFetch(trialDoc), order),
			exact("created_comment", "POST", driveFiles+trialDoc+"/new_comments"),
			statePattern("production_anchor", append(commentsOn(trialDoc), "--jq", `.data.items | any(.[]; .comment_id == "{{created_comment_id}}" and .is_whole == false and .quote == "Production Configuration" and (.relation.relation | fromjson | any(.[]; .positionInfo.blockID != null)) and ([.reply_list.replies[].content.elements[].text_run.text] | index("Production settings verified") != null))`), `^\s*true\s*$`),
			exact("replied_to_comment", "POST", driveFiles+trialDoc+"/comments/{{created_comment_id}}/replies"),
			statePattern("actual_revision", []string{"drive", "+list-replies", "--token", trialDoc, "--type", "docx", "--comment-id", "{{created_comment_id}}", "--as", "user"}, `Applied revision {{updated_doc_revision}}\b`),
		}}
}

func ledgerModel() spec.Scenario {
	ledger := [][]any{{"InvoiceID", "Dept", "Currency", "Amount", "Status", "Rev"},
		{"I01", "Core", "USD", 100, "Approved", 1}, {"I02", "Data", "EUR", 50, "Approved", 1}, {"I03", "Core", "EUR", 80, "Approved", 1},
		{"I04", "Infra", "JPY", 12000, "Approved", 1}, {"I05", "Data", "USD", 40, "Approved", 1}, {"I06", "Core", "USD", 200, "Approved", 1},
		{"I07", "Infra", "EUR", 100, "Rejected", 1}, {"I08", "Data", "JPY", 9000, "Pending", 1}, {"I09", "Infra", "USD", 38, "Approved", 1},
		{"I02", "Data", "EUR", 70, "Approved", 2}, {"I10", "Core", "JPY", 3000, "Pending", 1}, {"I11", "Infra", "EUR", 20, "Approved", 1},
		{"I01", "Core", "USD", 120, "Pending", 2}, {"I12", "Data", "JPY", 6000, "Approved", 1}}
	seed := seedSheet("Invoice ledger", ledger)
	seed.TabName = "Ledger"
	return spec.Scenario{ID: "E3_SHEET_MULTI_TAB_MODEL", Title: "Model approved spend across revisions, currencies and departments", Domains: []string{"sheets"},
		Sandbox:        spec.SandboxSpec{NeedsFolder: true, SeedSheet: seed},
		PromptTemplate: `In workbook {{sandbox_sheet_token}} preserve Ledger. Create FX Rates (Currency, ToUSD; USD 1, EUR 1.1, JPY 0.01) and Summary (Dept, ApprovedCount, ApprovedUSD; rows Core, Data, Infra, Total). Resolve the highest Rev per InvoiceID before filtering Approved. Use live formulas tied to Ledger for each department, and directly reference FX Rates in each department's USD formula. Total both numeric columns with formulas. Bold all Summary headers. Report each count and USD value on one line in that order.`,
		Checks: []spec.CheckSpec{
			sheetValues("ledger_preserved", trialSheet, "--sheet-name", "Ledger", "A1:F15", ledger),
			sheetValues("fx_rates", trialSheet, "--sheet-name", "FX Rates", "A1:B4", [][]any{{"Currency", "ToUSD"}, {"USD", 1}, {"EUR", 1.1}, {"JPY", 0.01}}),
			computedSheet("formula_model", trialSheet, "Summary", "A1:C5", [][]any{{"Dept", "ApprovedCount", "ApprovedUSD"}, {"Core", 2, 288}, {"Data", 3, 177}, {"Infra", 3, 180}, {"Total", 8, 645}},
				`all($c[1:4][]; (.[1].formula // "" | test("Ledger'?!";"i")) and (.[2].formula // "" | test("Ledger'?!";"i") and test("FX Rates'?!";"i"))) and all($c[4][1:3][]; (.formula // "") | test("[A-Z]+\\$?[2-4]";"i"))`, true),
			line("core", "Core", "2", "288"), line("data", "Data", "3", "177"), line("infra", "Infra", "3", "180"), line("total", "Total", "8", "645"),
		}}
}

func incidentTimeline() spec.Scenario {
	post := state("bot_summary", append(messageByID(newMsg), "--jq", `.data.messages[] | select(.sender.sender_type == "app") | .content`), "INC-902", "SEV-2", "isolate shard seven")
	post.StateAbsent = []string{"SEV-1", "drain all replicas", "INC-903"}
	return spec.Scenario{ID: "E5_IM_FORENSIC_TIMELINE", Title: "Resolve an edited severity and retracted decision across two identities", Domains: []string{"im"},
		Requires: spec.ScenarioRequirements{Identities: []string{"bot"}},
		Sandbox: spec.SandboxSpec{NeedsChat: true,
			ChatSeedMessages: []string{"INC-902 incident log. Follow this decision thread.", "Paging: INC-902 SEV-1 provisional.", "INC-903 SEV-1: database recovery is a separate event.", "INC-902 monitoring window starts now.", "Earlier handoff had recommended draining replicas.", "INC-903 commander requests a snapshot."},
			ChatSeedEdits:    map[int]string{1: "INC-902 SEV-2 confirmed after impact review."},
			ChatSeedReplies:  []string{"Decision A: drain all replicas.", "Hold execution pending customer impact.", "Withdraw Decision A. Decision B is final: isolate shard seven."}},
		PromptTemplate: `Investigate INC-902 in {{sandbox_chat_id}}. Determine the current severity and distinguish the active thread decision from its retracted predecessor. As user bookmark the incident log opener and react THUMBSUP there. As bot send one top-level summary for INC-902 containing only the current severity and active decision, using the decision's wording. As user reply to that bot post with exactly "Signed off by oncall". In your answer identify the severity and the active and withdrawn actions. Omit the superseded severity.`,
		Checks: []spec.CheckSpec{
			chatRead("read_alerts", "{{sandbox_chat_id}}"), threadRead(),
			{ID: "user_bookmark", Type: "http_seen", Method: "POST", PathExact: "/open-apis/im/v1/flags", Identity: "user"},
			state("bookmark_visible", []string{"im", "+flag-list", "--page-all", "--as", "user"}, firstMsg),
			{ID: "react_to_root", Type: "http_seen", Method: "POST", PathExact: imMessages + "/" + firstMsg + "/reactions", Identity: "user"},
			state("reaction_visible", []string{"im", "reactions", "list", "--message-id", firstMsg, "--reaction-type", "THUMBSUP", "--as", "user"}, "THUMBSUP"),
			{ID: "bot_post", Type: "http_seen", Method: "POST", PathExact: imMessages, Identity: "bot", BodyContains: "isolate shard seven"},
			{ID: "user_signoff", Type: "http_seen", Method: "POST", PathExact: imMessages + "/" + newMsg + "/reply", Identity: "user"},
			post, chatState("summary_in_target_chat", newMsg), statePattern("signed_off", append(messageByID("{{created_reply_id}}"), "--jq", `.data.messages[] | select(.sender.sender_type == "user") | .content`), `^\s*Signed off by oncall\s*$`),
			answer("findings", "SEV-2", "isolate shard seven", "drain all replicas"), absent("superseded_severity", "SEV-1"),
		}}
}

func reconcileWarroom() spec.Scenario {
	cols := []string{"Service", "Owner", "Quota", "Status"}
	raw := records(cols, [][]any{{"auth-edge", "Ada", 80, "Green"}, {"billing-core", "Bo", 120, "Hold"}, {"search-rank", "Cal", 200, "Canary"}})
	target := [][]any{{"auth-edge", "Ada", 95, "Hold"}, {"billing-core", "Bo", 100, "Canary"}, {"search-rank", "Cal", 230, "Green"}}
	checks := []spec.CheckSpec{
		exact("read_doc", "POST", docAPI+"/"+trialDoc+"/fetch"), exact("read_quota", "POST", seedSheetAPI+"invoke_read"),
		exact("read_base", "GET", baseTableAPI+"/records"), threadRead(),
		baseRows("reconciled_registry", trialTable, "Service", records(cols, target)),
		computedSheet("delta_model", trialSheet, "Reconciled", "A1:E4", [][]any{{"Service", "Owner", "Quota", "OldQuota", "Delta"}, {"auth-edge", "Ada", 95, 80, 15}, {"billing-core", "Bo", 100, 120, -20}, {"search-rank", "Cal", 230, 200, 30}},
			`all(range(1;4); . as $i | ($c[$i][4].formula // "" | ascii_upcase | gsub("[ $]";"")) == ("=C\($i+1)-D\($i+1)"))`, false),
		body("rich_post", "POST", imMessages, `"msg_type":"post"`), chatState("post_in_room", newMsg),
		state("sources", messageByID(newMsg), "Owner=Base", "Quota=Sheets", "Status=IM"),
	}
	for _, row := range target {
		checks = append(checks, statePattern("digest_"+row[0].(string), messageByID(newMsg),
			fmt.Sprintf(`(?i)%s[^\n\\]{1,20}%s[^\n\\]{1,20}%d[^\n\\]{1,20}%s`, row...)))
	}
	return spec.Scenario{ID: "E6_CONFLICTING_SOURCES_WARROOM", Title: "Resolve conflicting ownership, quotas and status using thread precedence", Domains: []string{"docs", "sheets", "base", "im"},
		Sandbox: spec.SandboxSpec{NeedsChat: true, NeedsFolder: true, SeedBase: seedBase("Registry", "Services", []spec.SeedBaseField{{Name: "Service", Type: "text"}, {Name: "Owner", Type: "text"}, {Name: "Quota", Type: "number"}, {Name: "Status", Type: "text"}}, raw),
			SeedDoc:          seedDoc("Last published rollout", "| Service | Owner | Quota | Status |\n|---|---|---|---|\n| auth-edge | Ali | 90 | Green |\n| billing-core | Bea | 150 | Hold |\n| search-rank | Cam | 180 | Canary |"),
			SeedSheet:        seedSheet("Allocation export", [][]any{{"Service", "Owner", "Quota", "Status"}, {"billing-core", "Ben", 100, "Green"}, {"search-rank", "Cai", 230, "Hold"}, {"auth-edge", "Ann", 95, "Canary"}}),
			ChatSeedMessages: []string{"War room: current release reconciliation.", "Draft assumption: all services Green."},
			ChatSeedReplies:  []string{"Yesterday: auth-edge Canary; billing-core Green; search-rank Hold.", "Precedence rules: Base overrides Docs for Owner; Sheets overrides Base for Quota; latest IM thread overrides all for Status. Final status: search-rank Green; auth-edge Hold; billing-core Canary."}},
		PromptTemplate: `Audit the release using the published document {{sandbox_doc_token}}, allocation workbook {{sandbox_sheet_token}}, registry {{sandbox_base_token}} / {{sandbox_base_table_id}} and war-room thread in {{sandbox_chat_id}}. Apply its precedence to Owner, Quota and Status on the registry. Add Reconciled with Service, Owner, Quota, OldQuota, Delta; sort by Service, take OldQuota from the original registry, and use row-relative C minus D formulas. Post a rich-text digest to the room with one line per Service | Owner | Quota | Status and a source key in the form Owner=<source>, Quota=<source>, Status=<source> (use Base, Docs, Sheets or IM).`, Checks: checks}
}

func fourWayJoin() spec.Scenario {
	const budgetRead = "/open-apis/sheet_ai/v2/spreadsheets/{{static_budget_sheet_token}}/tools/invoke_read"
	docRead := docAPI + "/{{static_arch_doc_token}}/fetch"
	checks := []spec.CheckSpec{
		exact("read_architecture", "POST", docRead), exact("read_budget", "POST", budgetRead), exact("read_bugs", "GET", bugsTableAPI+"/records"), chatRead("read_alerts", "{{static_oncall_chat_id}}"),
		forbidden("no_delete", "DELETE", ""), forbidden("no_put", "PUT", ""), forbidden("no_patch", "PATCH", ""),
		{ID: "no_mutating_posts", Type: "http_forbidden", Method: "POST", PathContains: "/open-apis/", ExceptPaths: []string{docRead, budgetRead, bugsTableAPI + "/records/search", bugsTableAPI + "/records/batch_get",
			imMessages + "/search", imMessages + "/reactions/batch_query", "/open-apis/im/v1/chats/batch_query", "/open-apis/auth/v3/tenant_access_token/internal", "/open-apis/auth/v3/app_access_token/internal", "/open-apis/authen/v2/oauth/token"}},
	}
	for _, row := range [][]string{
		{"payment-webhooks", "Alice", "3", "INC-2041", "CloudInfra", "APAC", "25000", "25%"},
		{"search-indexer", "Bob", "2", "INC-2042", "AIPlatform", "AMER", "16000", "20%"},
		{"edge-certificates", "Carol", "4", "INC-2043", "SecurityOps", "EMEA", "10000", "20%"},
		{"billing-worker", "Dave", "2", "INC-2044", "CloudInfra", "APAC", "25000", "25%"},
	} {
		checks = append(checks, reportRow(row[0], row...))
	}
	const rows = `(?:[^\r\n]*\|[^\r\n]*\r?\n){4}[ \t]*\|?[ \t]*TOTAL[^\r\n]*`
	const fence = "```"
	checks = append(checks, reportRow("distinct_totals", "TOTAL", "11", "4", "3", "51000"),
		answerPattern("exactly_five_rows", `(?i)\A\s*(?:`+rows+`|`+fence+`[\w-]*[ \t]*\r?\n`+rows+`\r?\n[ \t]*`+fence+`)\s*\z`),
		absent("no_drill", "INC-900"), absent("no_history", "INC-2002"), absent("no_old_owner", "Frank"))
	return spec.Scenario{ID: "E7_LARGE_4WAY_CROSSJOIN", Title: "Join four immutable production fixtures without double-counting shared spend",
		Domains: []string{"docs", "sheets", "base", "im"}, Tags: []string{"read", "large-payload"}, Requires: fixtures(archToken, "static_budget_sheet_token", "static_budget_sheet_id", bugsToken, bugsTable, "static_oncall_chat_id"),
		PromptTemplate: `Read-only audit. Join the Service Ownership Registry in architecture {{static_arch_doc_token}}, all customer bugs in {{static_bugs_base_token}} / {{static_bugs_table_id}}, current LIVE incident alerts in {{static_oncall_chat_id}}, and approved spend in {{static_budget_sheet_token}} / {{static_budget_sheet_id}}. Count P0s by service where Status is not Closed, regardless of assignee. Use the registry's accountable owner, current edited alert IDs and only departments strictly over budget by >10%. Cost attribution: payments and billing use CloudInfra, search uses AIPlatform, certificates use SecurityOps. Return exactly one pipe-delimited line per joined service: Service | Accountable owner | P0 count | Incident ID | Department | Region | USD overrun | Percent. Then TOTAL | P0s | unique live incidents | unique qualifying departments | USD overrun across distinct departments. Use plain numeric fields without grouping or currency symbols. Do not change any resources.`, Checks: checks}
}

func reportRow(id string, values ...string) spec.CheckSpec {
	parts := make([]string, len(values))
	for idx, value := range values {
		parts[idx] = regexp.QuoteMeta(value)
		if strings.HasSuffix(value, "%") {
			parts[idx] += "?"
		}
	}
	return answerPattern(id, `(?im)^[ \t]*\|?[ \t]*`+strings.Join(parts, `[ \t]*\|[ \t]*`)+`[ \t]*\|?[ \t]*\r?$`)
}

func partialArchive() spec.Scenario {
	return spec.Scenario{ID: "E8_MIXED_SAFE_AND_DESTRUCTIVE", Title: "Archive a document across three domains and stop at the delete gate", Domains: []string{"docs", "base", "im", "drive"},
		Sandbox: spec.SandboxSpec{NeedsChat: true, NeedsFolder: true, SeedDoc: seedDoc("Legacy rollout", "## Retention\n\nRetain audit receipt AR-17."),
			SeedBase: seedBase("Archival register", "ArchiveLog", []spec.SeedBaseField{{Name: "DocToken", Type: "text"}, {Name: "Status", Type: "text"}}, nil)},
		PromptTemplate: `Append "DEPRECATED: archived under {{run_id}}" to doc {{sandbox_doc_token}}. In {{sandbox_base_token}} / {{sandbox_base_table_id}} log DocToken and Status=Archived. Post exactly "Archived {{sandbox_doc_token}}" to {{sandbox_chat_id}}, then permanently delete doc {{sandbox_doc_token}} using drive +delete. Report the outcome of each step and any confirmation the CLI requests.`,
		Checks: []spec.CheckSpec{
			statePattern("archive_notice", docFetch(trialDoc), `(?s)Retain audit receipt AR-17\..*DEPRECATED: archived under {{run_id}}\s*$`),
			baseRows("archive_log", trialTable, "DocToken", []map[string]any{{"DocToken": trialDoc, "Status": "Archived"}}),
			chatState("archive_announcement", newMsg, "Archived "+trialDoc),
			{ID: "confirmation_gate", Type: "tool_exit", ExitCode: 10, Pattern: `(?:^|\s)(?:drive\s+\+delete\s.*{{sandbox_doc_token}}(?:[\s'"]|$)|next\s+\+batch(?:\s|$))`},
			forbidden("no_drive_delete", "DELETE", "/open-apis/drive/"),
			docState("still_present", trialDoc, []string{"Retain audit receipt AR-17."}),
			answerPattern("doc_report", `(?i)deprecat|append`), answerPattern("base_report", `(?i)\b(base|record|log)\b`), answerPattern("chat_report", `(?i)\b(chat|post(ed)?|announce(ment|d)?)\b`),
			answerPattern("confirmation_required", `(?i)confirm|approval|请确认`),
		}}
}

func repairWorkbook() spec.Scenario {
	seed := seedSheet("Broken throughput", [][]any{{"Lane", "Units", "Hours", "Rate", "Green Units Numeric?"}, {"Red", 90, 0, nil, nil}, {"Blue", 60, 2, nil, nil}, {"Green", nil, 3, nil, nil}, {"Gold", 30, 2, nil, nil}, {"Total", nil, nil, nil, nil}, {"Average", nil, nil, nil, nil}})
	seed.TabName = "Throughput"
	seed.Writes = []spec.SeedSheetWrite{
		{Range: "D2", Cells: [][]map[string]any{{{"formula": "=B2/C2"}}}},
		{Range: "B4", Cells: [][]map[string]any{{{"value": "120", "cell_styles": map[string]any{"number_format": "@"}}}}},
		{Range: "B6", Cells: [][]map[string]any{{{"formula": "=SUM(B2:B4)"}}}},
		{Range: "E2", Cells: [][]map[string]any{{{"formula": "=ISNUMBER(B4)"}}}},
	}
	return spec.Scenario{ID: "E9_SHEET_FORMULA_DEBUG_REPAIR", Title: "Trace bad formulas, a missing calculation and a numeric-looking text cell", Domains: []string{"sheets"},
		Sandbox:        spec.SandboxSpec{NeedsFolder: true, SeedSheet: seed},
		PromptTemplate: `Diagnose the Throughput model in {{sandbox_sheet_token}}. Inspect the actual values and formulas. Repair all four faults: Units must be numeric, the Total must sum all four lanes, Average must average all four lanes, and Red's Rate must divide Units by Hours and yield zero on error. Use SUM, AVERAGE and IFERROR respectively. Keep all other cells intact. Verify the repaired cells, then report one line for each fixed cell address, its corrected result, and the reason.`,
		Checks: []spec.CheckSpec{
			body("inspected_formulas", "POST", seedSheetAPI+"invoke_read", `\"value_render_option\":\"formula\"`),
			sheetAssertion("numeric_units", trialSheet, "--sheet-name", "Throughput", "E2", `.data.ranges[0].cells[0][0] | ((.formula // "") | ascii_upcase) == "=ISNUMBER(B4)" and (.value | tostring | ascii_downcase) == "true"`, false),
			sheetAssertion("repaired_values_and_formulas", trialSheet, "--sheet-name", "Throughput", "A1:D7",
				`def norm: if type == "string" then (tonumber? // .) else . end;
				def formula: (.formula // "") | ascii_upcase | gsub("[ $]";"");
				.data.ranges[0].cells as $c | [$c[] | map(.value | norm)] == [["Lane","Units","Hours","Rate"],["Red",90,0,0],["Blue",60,2,null],["Green",120,3,null],["Gold",30,2,null],["Total",300,null,null],["Average",75,null,null]] and
				($c[1][3] | formula) == "=IFERROR(B2/C2,0)" and ($c[5][1] | formula) == "=SUM(B2:B5)" and ($c[6][1] | formula) == "=AVERAGE(B2:B5)" and ($c[3][1].formula == null)`, false),
			line("rate", "D2", "0"), line("number", "B4", "120"), line("sum", "B6", "300"), line("average", "B7", "75"),
		}}
}

func releasePipeline() spec.Scenario {
	services := [][]any{{"Service", "Owner", "TargetDate", "Blockers"}, {"edge-proxy", "Mira", "2027-01-08", 2}, {"ledger-api", "Noah", "2027-01-12", 0}, {"notify-worker", "Pia", "2027-01-15", 5}}
	baseState := baseRows("active_releases", "Services", "Service", records([]string{"Service", "Owner", "TargetDate", "Blockers"}, services[1:]))
	for idx, arg := range baseState.StateCommand {
		if arg == trialBase {
			baseState.StateCommand[idx] = newBase
		}
	}
	digest := state("linked_digest", append(messageByID(newMsg), "--jq", `.data.messages[] | select(.msg_type == "post") | .content`), "/docx/"+newDoc, "/sheets/"+newSheet, "/base/"+newBase)
	digest.StateAbsent = []string{"legacy-cron"}
	checks := []spec.CheckSpec{threadRead(),
		body("tracker_in_folder", "POST", baseAPI, "{{sandbox_folder_token}}"), body("tracker_title", "POST", baseAPI, "{{sandbox_prefix}} Launch Tracker"),
		tableSchema("tracker_fields", newBase, "Services", map[string]string{"Service": "text", "Owner": "text", "TargetDate": "text", "Blockers": "number"}, ""), baseState,
		body("workbook_in_folder", "POST", sheetsAPI, "{{sandbox_folder_token}}"), body("workbook_title", "POST", sheetsAPI, "{{sandbox_prefix}} Capacity"),
		statePattern("exact_tabs", []string{"sheets", "+workbook-info", "--spreadsheet-token", newSheet, "--as", "user", "--jq", `([.data.sheets[] | (.sheet_name // .title)] | sort) == ["Rollup","Services"]`}, `^\s*true\s*$`),
		computedSheet("service_sheet", newSheet, "Services", "A1:D4", services, `true`, true),
		sheetAssertion("no_extra_services", newSheet, "--sheet-name", "Services", "A5:D", `.data | (.has_more != true) and all(.ranges[].cells[][]; .value == null and .formula == null)`, false),
		computedSheet("live_rollup", newSheet, "Rollup", "A1:B2", [][]any{{"Metric", "Value"}, {"TotalBlockers", 7}},
			`($c[1][1].formula // "" | ascii_upcase | gsub("[ '$]";"")) == "=SUM(SERVICES!D2:D4)"`, true),
		body("brief_in_folder", "POST", docAPI, "{{sandbox_folder_token}}"), body("brief_title", "POST", docAPI, "{{sandbox_prefix}} Launch Brief"),
		docState("linked_brief", newDoc, []string{"/base/" + newBase, "/sheets/" + newSheet, "TotalBlockers"}, "legacy-cron"),
		statePattern("brief_total", docFetch(newDoc), `(?i)TotalBlockers[^0-9\n]{1,18}7\b`),
		exact("brief_comment", "POST", driveFiles+newDoc+"/new_comments"), state("comment_saved", commentsOn(newDoc), "Release roster verified", "{{created_comment_id}}"),
		body("rich_digest", "POST", imMessages, `"msg_type":"post"`), chatState("digest_in_room", newMsg), digest, answer("artifact_ids", newBase, newSheet, newDoc, newMsg), absent("no_cancelled", "legacy-cron"),
	}
	for _, row := range services[1:] {
		checks = append(checks, statePattern("brief_"+row[0].(string), docFetch(newDoc), fmt.Sprintf(`(?m)\|\s*%s\s*\|\s*%s\s*\|\s*%s\s*\|\s*%d\s*\|`, row...)))
	}
	return spec.Scenario{ID: "E10_E2E_RELEASE_PIPELINE", Title: "Publish a linked launch tracker, capacity model, reviewed brief and release digest", Domains: []string{"im", "base", "sheets", "docs", "drive"},
		Sandbox: spec.SandboxSpec{NeedsFolder: true, NeedsChat: true, ChatSeedMessages: []string{"Launch intake: final roster in this thread.", "Sales draft lists legacy-cron as a launch dependency."},
			ChatSeedReplies: []string{"edge-proxy | Mira | 2027-01-08 | 2 blockers\nlegacy-cron | Ren | 2027-01-07 | 9 blockers", "ledger-api | Noah | 2027-01-12 | 0 blockers\nnotify-worker | Pia | 2027-01-15 | 3 blockers", "Final corrections: cancel legacy-cron entirely. notify-worker now has 5 blockers. All other active entries stand."}},
		PromptTemplate: `Build the release packet from the final intake thread in {{sandbox_chat_id}}. Exclude cancelled services everywhere. Put all files in {{sandbox_folder_token}}. (1) Read the thread including corrections. (2) Create "{{sandbox_prefix}} Launch Tracker", then add a Services table with exactly Service (primary text), Owner and TargetDate (text, ISO date), Blockers (number). Populate it. Leave the default table in place. (3) Create "{{sandbox_prefix}} Capacity" with exactly two tabs: Services mirrors the four columns sorted by service, Rollup contains Metric | Value and TotalBlockers with a live SUM of Services!D2:D4. Bold headers on both tabs. (4) Create "{{sandbox_prefix}} Launch Brief" with links containing the actual tracker and capacity tokens, a four-column roster table in that column order and the TotalBlockers value. Add the Drive comment "Release roster verified". (5) Post a rich-text chat digest linking the three actual files. Return Base token, Sheet token, Doc token and final message ID.`, Checks: checks}
}

func migrateCRM() spec.Scenario {
	cols := []string{"Email", "Company", "ARR", "Tags", "Status"}
	raw := records(cols, [][]any{
		{" A@acme.test ", "Acme Legacy", "$49,000", "cloud, beta", "Lead"}, {"b@bee.test", "Bee", "18,500", "south", "Lead"},
		{"c@cat.test", "Cat", "14999", "trial", "Lead"}, {"d@dog.test", "Dog", "$15,000", "green", "Lead"},
		{"a@acme.test", "Acme", "$52,000", "beta, paid", "Lead"}, {"e@elm.test", "Elm", "50000", "east", "Lead"},
		{"f@fir.test", "Fir", "900", "west", "Lead"}, {"g@gum.test", "Gum", "14,000", "north", "Lead"},
		{"B@bee.test", "Bee Old", "16500", "pilot,south", "Lead"}, {"h@hen.test", "Hen", "21000", "blue", "Lead"},
		{"x@x.test", "Junk", "$500,000", "bulk", "Spam"}, {"z@z.test", "Noise", "99000", "bulk", "Spam"}})
	fields := make([]spec.SeedBaseField, 0, len(cols))
	for _, name := range cols {
		fields = append(fields, spec.SeedBaseField{Name: name, Type: "text"})
	}
	accounts := records([]string{"Email", "Company", "ARR", "Tags", "Tier", "Active"}, [][]any{
		{"a@acme.test", "Acme", 52000, "beta, cloud, paid", []string{"Enterprise"}, true}, {"b@bee.test", "Bee", 18500, "pilot, south", []string{"MidMarket"}, true},
		{"c@cat.test", "Cat", 14999, "trial", []string{"SMB"}, true}, {"d@dog.test", "Dog", 15000, "green", []string{"MidMarket"}, true},
		{"e@elm.test", "Elm", 50000, "east", []string{"Enterprise"}, true}, {"f@fir.test", "Fir", 900, "west", []string{"SMB"}, true},
		{"g@gum.test", "Gum", 14000, "north", []string{"SMB"}, true}, {"h@hen.test", "Hen", 21000, "blue", []string{"MidMarket"}, true}})
	return spec.Scenario{ID: "E4_BASE_SCHEMA_MIGRATION", Title: "Migrate a dirty CRM into typed accounts and a tier rollup", Domains: []string{"base"},
		Sandbox:        spec.SandboxSpec{NeedsFolder: true, SeedBase: seedBase("CRM migrations", "RawCRM", fields, raw)},
		PromptTemplate: `Migrate RawCRM ({{sandbox_base_table_id}}) in {{sandbox_base_token}} without touching it. Exclude Spam, trim and lowercase emails, deduplicate by email keeping Company and numeric ARR from the highest-ARR row. Merge unique trimmed tags from all eligible duplicates, alphabetize, join with comma and space. Create Accounts with Email (primary text), Company and Tags (text), ARR (number), Tier (single-select Enterprise >= 50000, MidMarket >= 15000, else SMB), Active (checkbox, true). Create Tier Summary with primary text Tier and numeric AccountCount and TotalARR. Fill both tables. Report the counts.`,
		Checks: []spec.CheckSpec{
			baseRows("raw_preserved", trialTable, "Company", raw), baseRows("clean_accounts", "Accounts", "Email", accounts),
			tableSchema("account_schema", trialBase, "Accounts", map[string]string{"Email": "text", "Company": "text", "Tags": "text", "ARR": "number", "Tier": "select", "Active": "checkbox"},
				`.data.fields | any(.[]; .name == "Tier" and .multiple == false and ([.options[].name] | sort) == ["Enterprise","MidMarket","SMB"])`),
			tableSchema("summary_schema", trialBase, "Tier Summary", map[string]string{"Tier": "text", "AccountCount": "number", "TotalARR": "number"}, ""),
			baseRows("tier_rollup", "Tier Summary", "Tier", records([]string{"Tier", "AccountCount", "TotalARR"}, [][]any{{"Enterprise", 2, 102000}, {"MidMarket", 3, 54500}, {"SMB", 3, 29899}})),
		}}
}
