package iofilter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func output(t *testing.T, stdout, stderr string, args ...string) (string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	filter := New(&out, &errOut, args)
	for _, stream := range []struct {
		writer io.Writer
		text   string
	}{{filter.Stdout, stdout}, {filter.Stderr, stderr}} {
		for start := 0; start < len(stream.text); start += 7 {
			if _, err := io.WriteString(stream.writer, stream.text[start:min(start+7, len(stream.text))]); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := filter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := filter.Close(); err != nil {
		t.Fatal(err)
	}
	return out.String(), errOut.String()
}

func TestCompactFields(t *testing.T) {
	t.Setenv("FEISHU_NEXT_MAX_BYTES", "0")
	got, _ := output(t, `{
		"ok":true, "verification_hint":"outside", "_notice":{"text":"ignored"}, "data":{
			"verification_hint":"boilerplate","approx_char_count":123,
			"blank":"","has_more":false,"page_token":"","revision_id":9007199254740993,
			"open_id":null,"url":[],"content":{"avatar":"user content","extra":null},
			"values":[null,{},[]],"formulas":[],"fields":{"avatar":null,"tenant_key":"user column","verification_hint":"user column"},
			"sender":{"sender_i18n_names":{"a":"b"},"avatar_url":"noise","tenant_key":"noise","name":"A"},
			"null":null,"empty":{},"list":[],"nested":{"only_missing":null}
		}}`, "")
	want := `{"data":{"blank":"","content":{"avatar":"user content","extra":null},"fields":{"avatar":null,"tenant_key":"user column","verification_hint":"user column"},"formulas":[],"has_more":false,"open_id":null,"page_token":"","revision_id":9007199254740993,"sender":{"name":"A"},"url":[],"values":[null,{},[]]},"ok":true,"verification_hint":"outside"}` + "\n"
	if got != want {
		t.Fatalf("stdout = %s, want %s", got, want)
	}
}

func TestStderrEnvelope(t *testing.T) {
	_, got := output(t, "", `{
		"ok":false,"_notice":null,"error":{"type":"auth","subtype":"scope","code":9007199254740995,
		"message":"failure","hint":"recover","missing_scopes":[],"params":[{"avatar":null}],
		"troubleshooter":"remove","console_url":"https://example.test/?a=b&c=d"}}`)
	want := `{"_notice":null,"error":{"code":9007199254740995,"console_url":"https://example.test/?a=b&c=d","hint":"recover","message":"failure","missing_scopes":[],"params":[{"avatar":null}],"subtype":"scope","type":"auth"},"ok":false}` + "\n"
	if got != want {
		t.Fatalf("stderr = %s", got)
	}
}

type wireTable struct {
	Cols  []string         `json:"_cols"`
	Rows  [][]any          `json:"_rows"`
	Const map[string]any   `json:"_const"`
	Dict  map[string][]any `json:"_dict"`
}

func (table wireTable) record(t *testing.T, index int) map[string]any {
	t.Helper()
	record := make(map[string]any)
	maps.Copy(record, table.Const)
	for col, cell := range table.Rows[index] {
		if reflect.DeepEqual(cell, map[string]any{"_absent": true}) {
			continue
		}
		key := table.Cols[col]
		if values, ok := table.Dict[key]; ok && cell != nil {
			slot, ok := cell.(float64)
			if !ok || slot < 0 || slot >= float64(len(values)) || slot != float64(int(slot)) {
				t.Fatalf("row %d, column %s has invalid dictionary index %v", index, key, cell)
			}
			cell = values[int(slot)]
		}
		record[key] = cell
	}
	return record
}

func TestTableFixtures(t *testing.T) {
	t.Setenv("FEISHU_NEXT_MAX_BYTES", "0")
	for _, domain := range []string{"im", "base"} {
		t.Run(domain, func(t *testing.T) {
			items := make([]map[string]any, 40)
			for index := range items {
				id := fmt.Sprintf("%03d", index)
				if domain == "im" {
					items[index] = map[string]any{"message_id": "om_" + id, "chat_id": "oc_demo", "msg_type": "text", "create_time": id, "content": "hello"}
				} else {
					items[index] = map[string]any{"record_id": "rec" + id, "last_modified_time": id, "created_time": id, "fields": map[string]any{"Name": id}}
				}
			}
			raw, err := json.Marshal(map[string]any{"data": map[string]any{"items": items}})
			if err != nil {
				t.Fatal(err)
			}
			got, _ := output(t, string(raw), "", domain)
			if len(got)*10 > len(raw)*7 {
				t.Fatalf("packed %d of %d bytes", len(got), len(raw))
			}
			t.Logf("%d → %d bytes (%.1f%% saved)", len(raw), len(got), 100*(1-float64(len(got))/float64(len(raw))))
			var result struct {
				Data struct {
					Items wireTable
				}
			}
			if err := json.Unmarshal([]byte(got), &result); err != nil {
				t.Fatal(err)
			}
			table := result.Data.Items
			if len(table.Rows) != len(items) {
				t.Fatalf("got %d rows", len(table.Rows))
			}
			for index := range table.Rows {
				record := table.record(t, index)
				if !reflect.DeepEqual(record, items[index]) {
					t.Fatalf("row %d = %#v", index, record)
				}
			}
		})
	}
}

func TestTableEligibility(t *testing.T) {
	record := map[string]any{"very_long_field_name": "v", "another_long_field_name": "a", "some_other_field_name": "b"}
	items := make([]any, 8)
	for index := range items {
		items[index] = record
	}
	items[0] = map[string]any{"very_long_field_name": "v", "another_long_field_name": "a", "some_other_field_name": "b", "optional_token": nil}
	packed, ok := prune(items, true).(map[string]any)
	if !ok {
		t.Fatal("expected table")
	}
	rows := packed["_rows"].([][]any)
	if len(rows[0]) != 1 || rows[0][0] != nil || len(rows[1]) != 0 {
		t.Fatalf("missing and null must be distinct: %#v", rows)
	}
	for _, input := range []any{prune(items, false), prune(items[:7], true), prune(append(items, 42), true),
		prune(bytesToObjects(t, "["+strings.Repeat(`{"k":"`+strings.Repeat("v", 100)+`"},`, 7)+`{"k":"x"}]`), true)} {
		if _, ok := input.([]any); !ok {
			t.Fatalf("ineligible array transformed to %T", input)
		}
	}
	items = make([]any, 8)
	for index := range items {
		row := map[string]any{"common_long_field_one": 1, "common_long_field_two": 2}
		if index < 6 {
			row["mostly_present_long_field"] = nil
		}
		items[index] = row
	}
	if _, ok := table(items).(map[string]any); !ok {
		t.Fatal("column present in exactly 75% of rows should qualify")
	}
	delete(items[0].(map[string]any), "mostly_present_long_field")
	if _, ok := table(items).([]any); !ok {
		t.Fatal("two core columns should not qualify")
	}
}

func TestDictionaryColumnTypes(t *testing.T) {
	items := make([]any, 24)
	for index := range items {
		value := map[string]any{"name": strings.Repeat("repeated", 10)}
		row := map[string]any{
			"common": map[string]any{"nested": []any{true, nil}}, "number": float64(index % 2),
			"boolean": index%2 == 0, "tiny": fmt.Sprint(index % 20), "mixed": value, "optional": value,
			"zz_tail": fmt.Sprint(index), "record_id": "rec1",
		}
		items[index] = row
	}
	items[0].(map[string]any)["optional"] = nil
	delete(items[1].(map[string]any), "optional")
	delete(items[2].(map[string]any), "zz_tail")
	items[3].(map[string]any)["mixed"] = float64(0)
	var packed wireTable
	if err := json.Unmarshal(encode(table(items)), &packed); err != nil {
		t.Fatal(err)
	}
	if len(packed.Dict) != 1 || len(packed.Dict["optional"]) != 1 || len(packed.Const) != 1 ||
		!slices.Contains(packed.Cols, "record_id") || len(packed.Rows) != len(items) {
		t.Fatalf("unexpected dictionaries %v, constants %v or row count %d", packed.Dict, packed.Const, len(packed.Rows))
	}
	for index := range items {
		if record := packed.record(t, index); !reflect.DeepEqual(record, items[index]) {
			t.Fatalf("row %d = %#v, want %#v", index, record, items[index])
		}
	}
	items[0].(map[string]any)["optional"] = map[string]any{"_absent": true}
	if _, ok := table(items).([]any); !ok {
		t.Fatal("user object collides with absence marker")
	}
}

func TestTableModestSavings(t *testing.T) {
	items := make([]any, 12)
	for index := range items {
		items[index] = map[string]any{"sequence": index, "second": index, "detail": strings.Repeat("x", 120) + fmt.Sprint(index)}
	}
	packed, ok := table(items).(map[string]any)
	original, compact := len(encode(items)), len(encode(packed))
	if !ok || compact*4 <= original*3 || compact*10 > original*9 {
		t.Fatalf("expected a table saving 10–25%%, got %d of %d bytes", compact, original)
	}
	for _, key := range []string{"_const", "_dict"} {
		if _, ok := packed[key]; ok {
			t.Fatalf("unexpected %s", key)
		}
	}
}

func bytesToObjects(t *testing.T, input string) []any {
	t.Helper()
	var result []any
	if err := json.Unmarshal([]byte(input), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestSpill(t *testing.T) {
	prev, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(prev); err != nil {
			t.Error(err)
		}
	})
	t.Setenv("FEISHU_NEXT_MAX_BYTES", "")
	for _, size := range []int{25000, 65536, 65537} {
		raw := `{"data":"` + strings.Repeat("x", size-len("{\"data\":\"\"}\n")) + "\"}\n"
		got, _ := output(t, raw, "", "application", "+batch")
		if size <= 65536 && got != raw || size > 65536 && !strings.Contains(got, `"_truncated":true`) {
			t.Fatalf("incorrect spill decision at %d bytes", size)
		}
	}
	t.Setenv("FEISHU_NEXT_MAX_BYTES", "1000")
	text := strings.Repeat("测试", 1900)
	raw := `{"ok":false,"data":"` + text + `"}`
	full := `{"data":"` + text + `","ok":false}` + "\n"
	got, _ := output(t, raw, "", "schema")
	var preview struct {
		OK        bool
		Truncated bool   `json:"_truncated"`
		Path      string `json:"_full_output_file"`
		Size      int    `json:"_full_bytes"`
		Preview   string
	}
	if err := json.Unmarshal([]byte(got), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.OK || !preview.Truncated || preview.Size != len(full) || filepath.Dir(preview.Path) != ".lark-next-out" ||
		filepath.Ext(preview.Path) != ".json" || !strings.HasPrefix(full, preview.Preview) || len(preview.Preview) == 0 || len(got) > 1000 {
		t.Fatalf("unexpected envelope %s", got)
	}
	stored, err := os.ReadFile(preview.Path)
	if err != nil || string(stored) != full {
		t.Fatalf("spill bytes = %d, err = %v", len(stored), err)
	}
	t.Setenv("FEISHU_NEXT_MAX_BYTES", "0")
	if got, _ := output(t, raw, ""); got != full {
		t.Fatal("disabled cap truncated output")
	}
	t.Setenv("FEISHU_NEXT_MAX_BYTES", "1000")
	if err := os.Rename(".lark-next-out", "saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(".lark-next-out", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if fallback, _ := output(t, raw, ""); fallback != full {
		t.Fatal("failed spill lost data")
	}
}

func TestPassThrough(t *testing.T) {
	for _, input := range []string{" {\"a\":1}\n{\"b\":2}\n", "x,y\r\n1,2\r\n", "plain text\n\n", "\xff\x00\x82", "{broken data"} {
		out, errOut := output(t, input, input, "im")
		if out != input || errOut != input {
			t.Fatalf("changed bytes for %q", input)
		}
	}
	for _, args := range [][]string{{"--format=ndjson"}, {"--format", "csv"}, {"-q", ".data"}, {"--output", "-"}, {"event", "consume"}, {"event", "_bus"}, {"im", "+subscribe"}} {
		var out bytes.Buffer
		filter := New(&out, io.Discard, args)
		input := "{ \"x\": null }\n"
		if _, err := io.WriteString(filter.Stdout, input); err != nil || out.String() != input {
			t.Fatalf("%v must immediately emit original bytes, err=%v", args, err)
		}
	}
}

func TestBatchCompaction(t *testing.T) {
	items := strings.Repeat(`{"message_id":"om","message_position":"0","msg_type":"text","message_app_link":"noise"},`, 8)
	raw := `{"data": {"steps": {"avatar": {"ok":true,"exit_code":0,"data":{"items":[` + strings.TrimSuffix(items, ",") + `]}},
		"other":{"data":{"ranges":[{"start":1}],"warning_message":"keep"}},
		"failed":{"ok":false,"exit_code":3,"data":null,"error":{"type":"api","hint":null}}},
		"summary":{"total":3,"succeeded":2,"failed":1}},"_notice":{},"ok":true}`
	got, _ := output(t, raw, "", "application", "+batch")
	rows := strings.TrimSuffix(strings.Repeat(`[],`, 8), ",")
	want := `{"data":{"steps":{"avatar":{"data":{"items":{"_cols":[],"_const":{"message_id":"om","message_position":"0","msg_type":"text"},"_rows":[` + rows +
		`]}},"exit_code":0,"ok":true},"failed":{"data":null,"error":{"hint":null,"type":"api"},"exit_code":3,"ok":false},"other":{"data":{"ranges":[{"start":1}],"warning_message":"keep"}}},"summary":{"failed":1,"succeeded":2,"total":3}},"ok":true}` + "\n"
	if got != want {
		t.Fatalf("batch output = %s", got)
	}
}

func TestBaseRecordList(t *testing.T) {
	t.Setenv("FEISHU_NEXT_MAX_BYTES", "0")
	const metadata = `"field_id_list":["fldA","fldB"],"field_type_list":["text","select"],"fields":["Name","Status"],"has_more":false,"page_token":"","rev":3,"timezone":"UTC"`
	const page = `{"data":[["same",null],["same",[]],[{},["Open"]],[{"avatar":null},""],[false,0]],"record_id_list":["rec5","rec1","rec4","rec3","rec2"],` + metadata + `}`
	const records = `"records":{"_cols":["record_id","Name","Status"],"_rows":[["rec5","same",null],["rec1","same",[]],["rec4",{},["Open"]],["rec3",{"avatar":null},""],["rec2",false,0]]}`
	for _, sample := range []struct {
		name, input, want string
		args              []string
	}{
		{"direct", `{"data":` + page + `}`, `{"data":{` + metadata + `,` + records + `}}`, []string{"base", "+record-list"}},
		{"batch", `{"data":{"steps":{"read":{"ok":true,"data":` + page + `}}}}`, `{"data":{"steps":{"read":{"ok":true,"data":{` + metadata + `,` + records + `}}}}}`, []string{"next", "+batch"}},
		{"empty", `{"data":{"data":[],"fields":[],"field_id_list":[],"record_id_list":[]}}`, `{"data":{"fields":[],"field_id_list":[],"records":{"_cols":["record_id"],"_rows":[]}}}`, []string{"base", "+record-list"}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			got, _ := output(t, sample.input, "", sample.args...)
			var actual, want any
			if err := json.Unmarshal([]byte(got), &actual); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(sample.want), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(actual, want) {
				t.Errorf("got %s, want %s", got, sample.want)
			}
		})
	}
}

func TestBaseRecordListShapeMismatch(t *testing.T) {
	for _, page := range []string{
		`{"data":[["A"],["B"]]}`,
		`{"data":[["A"]],"fields":["Name"],"record_id_list":["one","two"]}`,
		`{"data":[["A"]],"fields":["Name"],"record_id_list":[1]}`,
		`{"data":[["A"]],"fields":[42],"record_id_list":["one"]}`,
		`{"data":["A"],"fields":["Name"],"record_id_list":["one"]}`,
	} {
		raw := `{"data":` + page + `}`
		if got, _ := output(t, raw, "", "next", "+guide"); got != raw+"\n" {
			t.Errorf("got %s, want %s", got, raw)
		}
	}
}

func TestBaseRecordListRaggedAndDuplicateColumns(t *testing.T) {
	cells := []any{}
	ids := []string{}
	want := [][]any{}
	for index := range 8 {
		row := []any{"same", "business ID", index, "other"}
		if index%2 == 0 {
			row = append(row, nil, "extra cell")
		}
		cells = append(cells, row)
		ids = append(ids, "rec1")
		want = append(want, append([]any{"rec1"}, row[1:]...))
	}
	page := map[string]any{"fields": []string{"Team", "record_id", "Tag", "Tag", "Note"}, "data": cells, "record_id_list": ids}
	got, _ := output(t, string(encode(map[string]any{"data": page})), "", "base", "+record-list")
	var result struct {
		Data struct{ Records wireTable }
	}
	if err := json.Unmarshal([]byte(got), &result); err != nil {
		t.Fatal(err)
	}
	records := result.Data.Records
	if !slices.Equal(records.Cols, []string{"record_id", "record_id", "Tag", "Tag", "Note"}) ||
		!reflect.DeepEqual(records.Const, map[string]any{"Team": "same"}) ||
		len(records.Dict) != 0 || !bytes.Equal(encode(records.Rows), encode(want)) {
		t.Fatalf("unexpected packed rows: %s", got)
	}
}

func TestBaseRecordListRoundTrip(t *testing.T) {
	t.Setenv("FEISHU_NEXT_MAX_BYTES", "0")
	fields := []string{"Priority", "Status", "Owner", "Team", "Details", "Done", "Points", "Note"}
	ids := make([]string, 60)
	cells := make([][]any, len(ids))
	for index := range ids {
		ids[index] = fmt.Sprintf("rec%03d", 100-index)
		cells[index] = []any{
			[]any{fmt.Sprintf("P%d", index%3)}, []any{"Open"}, []any{[]string{"Alice", "Bob"}[index%2]},
			[]string{"Infrastructure", "Operations"}[index%2], map[string]any{"avatar": nil, "rank": float64(index % 3)},
			index%3 == 0, float64(index), nil,
		}
		if index%7 == 0 {
			cells[index][2] = nil
		}
	}
	raw := string(encode(map[string]any{"ok": true, "data": map[string]any{
		"data": cells, "record_id_list": ids, "fields": fields, "has_more": false,
	}})) + "\n"
	got, _ := output(t, raw, "", "base", "+record-list")
	t.Logf("60 Base records: %d → %d bytes (including newline)", len(raw), len(got))
	if len(got)*10 > len(raw)*7 {
		t.Fatalf("expected at least 30%% savings")
	}
	var result struct {
		Data struct{ Records wireTable }
	}
	if err := json.Unmarshal([]byte(got), &result); err != nil {
		t.Fatal(err)
	}
	table := result.Data.Records
	if len(table.Rows) != len(ids) || len(table.Cols) == 0 || table.Cols[0] != "record_id" ||
		!reflect.DeepEqual(table.Const, map[string]any{"Status": []any{"Open"}, "Note": nil}) {
		t.Fatalf("unexpected columns %v, constants %v or row count %d", table.Cols, table.Const, len(table.Rows))
	}
	if len(table.Dict) != 1 || len(table.Dict["Details"]) != 3 {
		t.Fatalf("only Details objects should use a dictionary, got %v", table.Dict)
	}
	for index, row := range cells {
		record := table.record(t, index)
		if table.Rows[index][0] != ids[index] || len(record) != len(fields)+1 {
			t.Fatalf("row %d lost ID or fields: %#v", index, record)
		}
		for col, field := range fields {
			value, present := record[field]
			if !present || !reflect.DeepEqual(value, row[col]) {
				t.Fatalf("%s, %s = %#v, want %#v", ids[index], field, value, row[col])
			}
		}
	}
}

func TestIMListFixture(t *testing.T) {
	t.Setenv("FEISHU_NEXT_MAX_BYTES", "0")
	const chatID = "oc_11111111111111111111111111111111"
	messages := make([]map[string]any, 42)
	want := make([]map[string]any, len(messages))
	for index := range messages {
		messageID := fmt.Sprintf("om_%032x", index)
		message := map[string]any{
			"message_id": messageID, "chat_id": chatID, "create_time": fmt.Sprintf("2026-12-01 12:%02d", index/30),
			"message_position": fmt.Sprint(index), "msg_type": "text",
			"content": fmt.Sprintf("第 %d 条：请确认表格中每个字段的值和消息列表的顺序。核对完成后，请在群里回复结果。", index),
		}
		switch index {
		case 0, 1:
			message["msg_type"] = "system"
		case 2, 3:
			message["updated"], message["update_time"] = true, "2026-12-01 13:00"
			message["thread_id"] = "omt_fixture"
			message["mentions"] = []any{"ou_fixture"}
			message["sender"] = map[string]any{"id": "cli_bot", "id_type": "app_id", "name": "机器人", "sender_type": "app", "is_agent": true}
		case 4:
			message["deleted"], message["thread_id"] = true, nil
			message["sender"] = map[string]any{"id": "external_fixture", "id_type": "open_id", "name": "李", "sender_type": "user"}
		default:
			message["sender"] = map[string]any{"id": "ou_22222222222222222222222222222222", "name": "王小明", "sender_type": "user"}
		}
		want[index] = maps.Clone(message)
		if sender, ok := message["sender"].(map[string]any); ok {
			full := maps.Clone(sender)
			if _, ok := full["id_type"]; !ok {
				full["id_type"] = "open_id"
			}
			if _, ok := full["is_agent"]; !ok {
				full["is_agent"] = false
			}
			message["sender"] = full
		} else {
			message["sender"] = map[string]any{"id": "", "id_type": "", "sender_type": ""}
		}
		message["message_app_link"] = "https://example.test/chat?chat_id=" + chatID + "&message_id=" + messageID
		for _, key := range []string{"updated", "deleted"} {
			if _, ok := message[key]; !ok {
				message[key] = false
			}
		}
		messages[index] = message
	}
	raw := encode(map[string]any{"data": map[string]any{"messages": messages, "has_more": false}, "ok": true})
	got, _ := output(t, string(raw), "", "im", "+chat-messages-list")
	t.Logf("42 messages: %d → %d bytes", len(raw), len(got))
	var result struct {
		Data struct {
			Messages wireTable
		}
	}
	if err := json.Unmarshal([]byte(got), &result); err != nil {
		t.Fatal(err)
	}
	table := result.Data.Messages
	if len(table.Rows) != len(messages) || len(got) > 9000 || table.Const["chat_id"] != chatID ||
		slices.Contains(table.Cols, "chat_id") || len(table.Dict) != 1 || len(table.Dict["sender"]) != 3 {
		t.Fatalf("unexpected packing: %d bytes, %d rows, constants %v, cols %v", len(got), len(table.Rows), table.Const, table.Cols)
	}
	for index := range table.Rows {
		for _, key := range []string{"content", "create_time", "msg_type"} {
			col := slices.Index(table.Cols, key)
			if col < 0 || table.Rows[index][col] != want[index][key] {
				t.Fatalf("message %d missing literal %s", index, key)
			}
		}
		if record := table.record(t, index); !reflect.DeepEqual(record, want[index]) {
			t.Fatalf("message %d = %#v, want %#v", index, record, want[index])
		}
	}
}

func TestSheetsCellsFixture(t *testing.T) {
	t.Setenv("FEISHU_NEXT_MAX_BYTES", "0")
	rows := make([][]map[string]any, 80)
	for row := range rows {
		for col := 0; col < 6; col++ {
			cell := map[string]any{"value": fmt.Sprintf("R%dC%d", row, col), "cell_styles": map[string]any{"font_size": 10, "vertical_alignment": "middle"}}
			rows[row] = append(rows[row], cell)
		}
	}
	rows[0][0]["formula"] = "=1+1"
	rows[0][1]["value"] = map[string]any{"cell_styles": nil, "warning_message": false}
	rows[0][2]["cell_styles"] = map[string]any{"custom": nil}
	sheetRange := map[string]any{"range": "A1:F80", "cells": rows}
	data := map[string]any{"ranges": []any{sheetRange}, "warning_message": strings.Repeat("提示请核对范围", 9), "has_more": false}
	document := map[string]any{"ok": true, "data": data}
	raw := string(encode(document))
	for _, args := range [][]string{
		{"sheets", "+cells-get", "--include=value,style"}, {"sheets", "+cells-get", "--include", "value", "--include", "style"},
		{"sheets", "+cells-get", "--include=conditional_format"}, {"sheets", "+cond-format-result-get"},
		{"im", "+chat-search", "--query", "sheets"},
	} {
		if got, _ := output(t, raw, "", args...); got != raw+"\n" {
			t.Errorf("metadata changed for %v", args)
		}
	}
	got, _ := output(t, raw, "", "sheets", "+cells-get")
	t.Logf("80×6 cells: %d → %d bytes", len(raw), len(got))
	if withInclude, _ := output(t, raw, "", "--profile", "fixture", "sheets", "+cells-get", "--include=value,formula"); withInclude != got {
		t.Fatal("requesting only values and formulas changed metadata selection")
	}
	delete(data, "warning_message")
	want := make([][]any, len(rows))
	for index, row := range rows {
		for _, cell := range row {
			want[index] = append(want[index], cell["value"])
		}
	}
	want[0][0] = map[string]any{"value": "R0C0", "formula": "=1+1"}
	want[0][2] = rows[0][2]
	sheetRange["cells"] = want
	if got != string(encode(document))+"\n" || len(got)*2 >= len(raw) {
		t.Fatal("unexpected cells or retained metadata")
	}
}

func TestSheetsTrimSparseRanges(t *testing.T) {
	t.Setenv("FEISHU_NEXT_MAX_BYTES", "0")
	rows := make([][]map[string]any, 200)
	rowIndices := make([]int, len(rows))
	colIndices := make([]string, 20)
	for col := range colIndices {
		colIndices[col] = string(rune('A' + col))
	}
	for row := range rows {
		rowIndices[row] = row + 1
		rows[row] = make([]map[string]any, len(colIndices))
		for col := range rows[row] {
			cell := map[string]any{}
			switch {
			case row < 10 && col < 5 && row != 4 && (row != 2 || col != 1):
				cell["value"] = fmt.Sprintf("%s%d", colIndices[col], rowIndices[row])
			case col%3 == 1:
				cell["value"] = nil
			case col%3 == 2:
				cell["value"] = ""
			}
			rows[row][col] = cell
		}
	}
	rows[0][4] = map[string]any{"formula": ""}
	rows[1][4] = map[string]any{"value": false}
	rows[2][4] = map[string]any{"value": 0}
	rows[3][4] = map[string]any{"note": "keep"}
	rows[199][19]["cell_styles"] = map[string]any{
		"font_weight": "bold", "number_format": "#,##0.00", "font_color": "#f00",
		"border_styles": map[string]any{"top": map[string]any{"style": "solid"}},
	}
	area := map[string]any{"range": "A1:T200", "cells": rows, "row_indices": rowIndices, "col_indices": colIndices}
	doc := map[string]any{"ok": true, "data": map[string]any{"ranges": []any{area}}}
	raw := string(encode(doc)) + "\n"
	for _, include := range []string{"style", "conditional_format"} {
		if got, _ := output(t, raw, "", "sheets", "+cells-get", "--include", include); got != raw {
			t.Errorf("changed styled range for --include %s", include)
		}
	}
	got, _ := output(t, raw, "", "sheets", "+cells-get", "--include", "value")
	t.Logf("200×20 cells: %d → %d bytes", len(raw), len(got))
	if len(got)*5 >= len(raw) {
		t.Fatalf("expected over 80%% reduction, got %d of %d bytes", len(got), len(raw))
	}
	wantRows := make([][]any, len(rows))
	for row := range rows {
		wantRows[row] = []any{}
		switch {
		case row < 10 && row != 4:
			for _, cell := range rows[row][:5] {
				wantRows[row] = append(wantRows[row], cell["value"])
			}
		case row == 199:
			for _, cell := range rows[row] {
				wantRows[row] = append(wantRows[row], cell["value"])
			}
		}
	}
	wantRows[0][4], wantRows[3][4], wantRows[199][19] = rows[0][4], rows[3][4], rows[199][19]
	area["cells"] = wantRows
	if got != string(encode(doc))+"\n" {
		t.Fatalf("incorrect cells or indices: %s", got)
	}
}

func TestSheetsGridCompaction(t *testing.T) {
	t.Setenv("FEISHU_NEXT_MAX_BYTES", "0")
	defaults := map[string]any{
		"font_size": 10, "vertical_alignment": "middle", "font_weight": "normal", "font_style": "normal",
		"horizontal_alignment": "left", "font_line": "none", "background_color": "", "font_color": "",
	}
	rows := make([][]map[string]any, 80)
	wantRows := make([][]any, 70)
	for row := range rows {
		for col := range 6 {
			value := ""
			if row < len(wantRows) && col < 5 {
				value = fmt.Sprintf("R%dC%d", row+1, col+1)
				wantRows[row] = append(wantRows[row], value)
			}
			rows[row] = append(rows[row], map[string]any{"value": value, "cell_styles": defaults})
		}
	}
	for row, values := range [][]string{{"Lane", "Units", "Hours", "Rate"}, {"Red", "90", "0", "#DIV/0!"}} {
		wantRows[row] = wantRows[row][:4]
		for col, value := range values {
			rows[row][col]["value"], wantRows[row][col] = value, value
		}
		rows[row][4]["value"] = ""
	}
	rows[1][3]["formula"] = "=B2/C2"
	wantRows[1][3] = map[string]any{"value": "#DIV/0!", "formula": "=B2/C2"}
	rows[2][2], wantRows[2][2] = map[string]any{}, nil
	rows[3][1]["value"] = "120"
	textStyle := maps.Clone(defaults)
	textStyle["number_format"] = "@"
	rows[3][1]["cell_styles"] = textStyle
	wantRows[3][1] = map[string]any{"value": "120", "cell_styles": map[string]any{"number_format": "@"}}
	rows[4][3]["value"], rows[4][3]["formula"] = "300", "=SUM(B2:B5)"
	wantRows[4][3] = map[string]any{"value": "300", "formula": "=SUM(B2:B5)"}
	data := map[string]any{"ranges": []any{map[string]any{"cells": rows}}, "warning_message": "range guidance"}
	want := map[string]any{"ranges": []any{map[string]any{"cells": wantRows}}}
	for _, args := range [][]string{{"sheets", "+cells-get"}, {"next", "+batch"}} {
		t.Run(args[1], func(t *testing.T) {
			envelope := func(payload any) string {
				if args[1] == "+batch" {
					payload = map[string]any{"steps": map[string]any{"read": map[string]any{"ok": true, "exit_code": 0, "data": payload}}}
				}
				return string(encode(map[string]any{"data": payload, "ok": true})) + "\n"
			}
			raw := envelope(data)
			got, _ := output(t, raw, "", args...)
			t.Logf("80×6 cells: %d → %d bytes", len(raw), len(got))
			if len(got) >= 4000 || got != envelope(want) {
				t.Fatalf("unexpected compacted grid: %s", got)
			}
		})
	}
}

func TestSheetsTrimRangeBoundaries(t *testing.T) {
	raw := `{"data":{"ranges":[
		{"cells":[[{}],[{},{"value":["x"]},{},{"value":{}},{}],[null,{"avatar":"pruned"}],[{}]],"row_indices":[8],"col_indices":["C","D"]},
		{"cells":[[{}],[{"value":""}]],"row_indices":[11,12],"col_indices":["B"]},
		{"cells":[[{"value":null}],null],"row_indices":[1,2]}
	]}}`
	got, _ := output(t, raw, "", "sheets", "+cells-get")
	want := `{"data":{"ranges":[{"cells":[[],[null,["x"],null,{}],[null,{"avatar":"pruned"}]],"col_indices":["C","D"],"row_indices":[8]},{"cells":[],"col_indices":["B"],"row_indices":[]},{"cells":[[{"value":null}],null],"row_indices":[1,2]}]}}` + "\n"
	if got != want {
		t.Fatalf("range boundaries = %s, want %s", got, want)
	}
}

func TestSheetsExplicitStylesPreserveWideRows(t *testing.T) {
	cell := `{"cell_styles":{"font_size":10},"formula":"=A1","value":"10"}`
	row := strings.TrimSuffix(strings.Repeat(cell+",", 8), ",")
	raw := `{"data":{"ranges":[{"cells":[[` + row + `]]}],"warning_message":"keep"}}` + "\n"
	for _, include := range []string{"style", "conditional_format"} {
		if got, _ := output(t, raw, "", "sheets", "+cells-get", "--include", include); got != raw {
			t.Fatalf("--include %s changed cell objects: %s", include, got)
		}
	}
}

func TestHelp(t *testing.T) {
	const content = "Usage:\n  lark-cli im\n\n\nAvailable Commands:\n  send  Send a message\n\nRisk: write\nFlags:\n  --mode string  required a|b (default a)\n\n"
	const footer = "Use \"lark-cli im [command] --help\" for more information about a command.\n"
	out, _ := output(t, content+footer, "", "im", "--help")
	if want := strings.NewReplacer("\n\n\n", "\n\n", "send  Send", "send Send").Replace(strings.TrimSpace(content)) + "\n"; out != want {
		t.Fatalf("help = %q", out)
	}
	if out, _ := output(t, content+footer, "", "im"); out != content+footer {
		t.Fatal("ordinary text mistaken for help")
	}
	const tip = "Usage:\n  cmd\n\nTips:\n  • Please note that --mode accepts a|b.\n\nFlags:\n      --mode string        required a|b (default a)\n"
	if got, _ := output(t, tip, "", "--help"); !strings.Contains(got, "  • --mode accepts a|b.") ||
		!strings.Contains(got, "  --mode string  required a|b (default a)") {
		t.Fatalf("unexpected compact help %q", got)
	}
}

func TestHelpCommandDescriptions(t *testing.T) {
	desc := "Read messages; user-only; " + strings.Repeat("细", 70)
	content := "Usage:\n  lark-cli im\n\nAvailable Commands:\n  +read      " + desc + "\n  +edit    Edit messages; bot only\n\nRisk: high-risk-write\nTips:\n  • Confirm before editing.\nFlags:\n  --label string     select a label (default \"a  b\")\n"
	got, _ := output(t, content, "", "im", "--help")
	for _, line := range []string{"  +read Read messages; user-only", "  +edit Edit messages; bot only", "Risk: high-risk-write", "  • Confirm before editing.", `  --label string  select a label (default "a  b")`} {
		if !slices.Contains(strings.Split(got, "\n"), line) {
			t.Errorf("missing %q from help %q", line, got)
		}
	}
}
