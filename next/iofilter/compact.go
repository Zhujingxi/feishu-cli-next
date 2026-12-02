package iofilter

import (
	"bytes"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

func (s *stream) compactJSON(raw []byte) ([]byte, bool) {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var document any
	if err := decoder.Decode(&document); err != nil {
		return nil, false
	}
	envelope, _ := document.(map[string]any)
	if s.stderr {
		problem, ok := envelope["error"].(map[string]any)
		if !ok || envelope["ok"] != false {
			return nil, false
		}
		delete(problem, "troubleshooter")
	} else {
		data, _ := envelope["data"].(map[string]any)
		if s.compactSheets {
			delete(data, "warning_message")
			pruneDefaultCellStyles(data["cells"])
			prepareSheetRanges(data)
		} else if s.sheets {
			if ranges, ok := data["ranges"].([]any); ok {
				data["ranges"] = preservedSheetRanges(ranges)
			}
		}
		steps, hasSteps := data["steps"].(map[string]any)
		if s.batch && hasSteps {
			delete(data, "steps")
			for _, value := range steps {
				if step, ok := value.(map[string]any); ok {
					if payload, ok := step["data"]; ok {
						record, _ := payload.(map[string]any)
						prepareSheetRanges(record)
						step["data"] = prune(prepareBaseRecords(payload), true)
					}
				}
			}
		} else if data != nil {
			envelope["data"] = prepareBaseRecords(data)
		}
		document = prune(document, false)
		if s.batch && hasSteps {
			data["steps"] = steps
		}
	}
	encoded := encode(document)
	return encoded, encoded != nil
}

type baseRecordPage map[string]any

func prepareBaseRecords(payload any) any {
	page, _ := payload.(map[string]any)
	cells, hasRows := page["data"].([]any)
	fields, hasFields := page["fields"].([]any)
	ids, hasIDs := page["record_id_list"].([]any)
	if !hasRows || !hasFields || !hasIDs || len(cells) != len(ids) {
		return payload
	}
	cols := []string{"record_id"}
	counts := map[string]int{"record_id": 1}
	for _, field := range fields {
		name, ok := field.(string)
		if !ok {
			return payload
		}
		counts[name]++
		cols = append(cols, name)
	}
	rows := make([][]any, len(cells))
	for index, entry := range cells {
		row, ok := entry.([]any)
		id, validID := ids[index].(string)
		if !ok || !validID {
			return payload
		}
		rows[index] = append([]any{id}, row...)
	}
	records := map[string]any{"_cols": cols, "_rows": rows}
	if len(rows) >= 8 {
		constants := make(map[string]any)
		dictionaries := make(map[string][]any)
		kept := 1
		for col, name := range cols[1:] {
			source := col + 1
			if counts[name] == 1 {
				if constantRowColumn(rows, source) {
					constants[name] = rows[0][source]
					continue
				}
				indexColumn(rows, source, name, dictionaries, true)
			}
			cols[kept] = name
			for _, row := range rows {
				if source < len(row) {
					row[kept] = row[source]
				}
			}
			kept++
		}
		for index, row := range rows {
			if len(row) > len(cols) {
				copy(row[kept:], row[len(cols):])
			}
			rows[index] = row[:len(row)-len(constants)]
		}
		records["_cols"] = cols[:kept]
		if len(constants) > 0 {
			records["_const"] = constants
		}
		if len(dictionaries) > 0 {
			records["_dict"] = dictionaries
		}
	}
	delete(page, "data")
	delete(page, "record_id_list")
	page["records"] = records
	return baseRecordPage(page)
}

func constantRowColumn(rows [][]any, col int) bool {
	if col >= len(rows[0]) {
		return false
	}
	first := encode(rows[0][col])
	for _, row := range rows[1:] {
		if col >= len(row) || !bytes.Equal(first, encode(row[col])) {
			return false
		}
	}
	return true
}

func prepareSheetRanges(data map[string]any) {
	ranges, _ := data["ranges"].([]any)
	for index, entry := range ranges {
		area, _ := entry.(map[string]any)
		if cells, ok := area["cells"].([]any); ok {
			delete(data, "warning_message")
			pruneDefaultCellStyles(cells)
			ranges[index] = sheetRange(area)
		}
	}
}

var defaultCellStyles = map[string]any{
	"font_size": json.Number("10"), "vertical_alignment": "middle", "font_weight": "normal", "font_style": "normal",
	"horizontal_alignment": "left", "font_line": "none", "background_color": "", "font_color": "",
}

func pruneDefaultCellStyles(value any) {
	switch node := value.(type) {
	case []any:
		for _, child := range node {
			pruneDefaultCellStyles(child)
		}
	case map[string]any:
		styles, ok := node["cell_styles"].(map[string]any)
		if !ok {
			return
		}
		for key, field := range styles {
			if def, known := defaultCellStyles[key]; known && field == def {
				delete(styles, key)
			}
		}
		if len(styles) == 0 {
			delete(node, "cell_styles")
		}
	}
}

type sheetRange map[string]any
type preservedSheetRanges []any

func (area sheetRange) prune() map[string]any {
	cells, ok := area["cells"].([]any)
	if !ok {
		pruneRecord(area, true, true)
		return area
	}
	for _, rawRow := range cells {
		if _, ok := rawRow.([]any); !ok {
			pruneRecord(area, true, true)
			return area
		}
	}
	rows, hasRows := area["row_indices"].([]any)
	delete(area, "cells")
	pruneRecord(area, true, true)
	var height, width int
	for index, rawRow := range cells {
		row := rawRow.([]any)
		for len(row) > 0 && emptySheetCell(row[len(row)-1]) {
			row = row[:len(row)-1]
		}
		for col, entry := range row {
			if cell, ok := entry.(map[string]any); ok {
				if len(cell) == 0 {
					row[col] = nil
				} else if value, plain := cell["value"]; plain && len(cell) == 1 {
					row[col] = value
				}
			}
		}
		if len(row) > 0 {
			height = index + 1
			width = max(width, len(row))
		}
		cells[index] = row
	}
	area["cells"] = cells[:height]
	if hasRows && len(rows) == len(cells) {
		area["row_indices"] = rows[:height]
	}
	if cols, ok := area["col_indices"].([]any); ok && width > 0 && len(cols) >= width {
		area["col_indices"] = cols[:width]
	}
	return area
}

func emptySheetCell(value any) bool {
	cell, ok := value.(map[string]any)
	if !ok || len(cell) > 1 {
		return false
	}
	content, hasValue := cell["value"]
	return len(cell) == 0 || hasValue && (content == nil || content == "")
}

func encode(value any) []byte {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

func prune(value any, inData bool) any {
	switch node := value.(type) {
	case sheetRange:
		return node.prune()
	case map[string]any:
		pruneRecord(node, inData, false)
	case []any:
		pruneItems(node, inData)
		if inData && len(node) >= 8 {
			return table(node)
		}
	}
	return value
}

func pruneItems(items []any, inData bool) {
	for index, child := range items {
		if record, ok := child.(map[string]any); ok {
			pruneRecord(record, inData, inData)
		} else {
			items[index] = prune(child, inData)
		}
	}
}

func pruneRecord(node map[string]any, inData, keepNull bool) {
	for key, child := range node {
		switch key {
		case "sender_i18n_names", "avatar", "avatar_url", "tenant_key", "_notice", "troubleshooter":
			delete(node, key)
			continue
		case "ok", "error", "has_more", "content", "value", "values", "formula", "formulas", "fields", "body", "params", "properties", "cell_styles":
			continue
		case "verification_hint", "approx_char_count":
			if inData {
				delete(node, key)
				continue
			}
		case "deleted", "updated", "message_app_link":
			if inData && (key == "message_app_link" || child == false) {
				delete(node, key)
				continue
			}
		case "sender":
			if sender, ok := child.(map[string]any); inData && ok {
				if sender["is_agent"] == false {
					delete(sender, "is_agent")
				}
				if id, ok := sender["id"].(string); ok && strings.HasPrefix(id, "ou_") && sender["id_type"] == "open_id" {
					delete(sender, "id_type")
				}
				for name, field := range sender {
					if field == "" {
						delete(sender, name)
					}
				}
			}
		}
		if keepNull && child == nil {
			continue
		}
		lower := strings.ToLower(key)
		if strings.HasSuffix(lower, "id") || strings.HasSuffix(lower, "ids") ||
			strings.Contains(lower, "token") || strings.HasSuffix(lower, "url") || strings.HasSuffix(lower, "urls") {
			continue
		}
		child = prune(child, inData || key == "data")
		if key != "data" && empty(child) {
			delete(node, key)
		} else {
			node[key] = child
		}
	}
}

func empty(value any) bool {
	switch node := value.(type) {
	case nil:
		return true
	case map[string]any:
		return len(node) == 0
	case []any:
		return len(node) == 0
	default:
		return false
	}
}

func table(items []any) any {
	counts := make(map[string]int)
	for _, item := range items {
		record, ok := item.(map[string]any)
		if !ok {
			return items
		}
		for key := range record {
			counts[key]++
		}
	}
	var core int
	cols := make([]string, 0, len(counts))
	for key, count := range counts {
		if count*4 >= len(items)*3 {
			core++
		}
		cols = append(cols, key)
	}
	if core < 3 {
		return items
	}
	sort.Slice(cols, func(first, second int) bool {
		if counts[cols[first]] == counts[cols[second]] {
			return cols[first] < cols[second]
		}
		return counts[cols[first]] > counts[cols[second]]
	})
	constants := make(map[string]any)
	variable := cols[:0]
	for _, key := range cols {
		if key != "record_id" && counts[key] == len(items) && constantColumn(items, key) {
			constants[key] = items[0].(map[string]any)[key]
		} else {
			variable = append(variable, key)
		}
	}
	cols = variable
	rows := make([][]any, len(items))
	for index, item := range items {
		record := item.(map[string]any)
		row := make([]any, 0, len(record))
		for col, key := range cols {
			if cell, present := record[key]; present {
				for len(row) < col {
					row = append(row, json.RawMessage(`{"_absent":true}`))
				}
				if marker, ok := cell.(map[string]any); ok && len(marker) == 1 && marker["_absent"] == true {
					return items
				}
				row = append(row, cell)
			}
		}
		rows[index] = row
	}
	packed := map[string]any{"_cols": cols, "_rows": rows}
	if len(constants) > 0 {
		packed["_const"] = constants
	}
	dictionaries := make(map[string][]any)
	for index, key := range cols {
		indexColumn(rows, index, key, dictionaries, false)
	}
	if len(dictionaries) > 0 {
		packed["_dict"] = dictionaries
	}
	if len(encode(packed))*10 <= len(encode(items))*9 {
		return packed
	}
	return items
}

func constantColumn(items []any, key string) bool {
	first := encode(items[0].(map[string]any)[key])
	for _, item := range items[1:] {
		if !bytes.Equal(encode(item.(map[string]any)[key]), first) {
			return false
		}
	}
	return true
}

func indexColumn(rows [][]any, col int, key string, dictionaries map[string][]any, baseRecords bool) {
	values := make([]any, 0)
	lookup := make(map[string]int)
	indices := make([]int, len(rows))
	var literalBytes, indexBytes, present int
	for index, row := range rows {
		if col >= len(row) || row[col] == nil {
			continue
		}
		switch row[col].(type) {
		case json.RawMessage:
			continue
		case map[string]any:
		default:
			return
		}
		literal := string(encode(row[col]))
		slot, exists := lookup[literal]
		if !exists {
			slot = len(values)
			lookup[literal] = slot
			values = append(values, row[col])
		}
		indices[index] = slot + 1
		present++
		literalBytes += len(literal)
		indexBytes += len(strconv.Itoa(slot))
	}
	if present == len(values) {
		return
	}
	cost := indexBytes + len(encode(key)) + len(":") + len(encode(values)) + len(",")
	if !baseRecords || len(dictionaries) == 0 {
		cost += len(`"_dict":{}`)
	}
	if baseRecords {
		if cost >= literalBytes {
			return
		}
	} else if cost*5 > literalBytes*4 {
		return
	}
	dictionaries[key] = values
	for index, slot := range indices {
		if slot > 0 {
			rows[index][col] = slot - 1
		}
	}
}
