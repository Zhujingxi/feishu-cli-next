package iofilter

import (
	"bytes"
	"strings"
	"unicode/utf8"
)

func compactHelp(raw []byte) []byte {
	if !bytes.Contains(raw, []byte("\nUsage:\n")) && !bytes.HasPrefix(raw, []byte("Usage:\n")) {
		return raw
	}
	var result strings.Builder
	blank := false
	section := ""
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, `Use "`) && strings.HasSuffix(trimmed, `[command] --help" for more information about a command.`):
			continue
		case trimmed == "":
			blank = true
		default:
			if blank && result.Len() > 0 {
				result.WriteByte('\n')
			}
			blank = false
			if line == trimmed {
				section = trimmed
			}
			if (section == "Available Commands:" || section == "Additional Commands:") && strings.HasPrefix(line, "  ") {
				if name, desc, ok := strings.Cut(trimmed, " "); ok {
					line = "  " + name + " " + briefDescription(strings.TrimSpace(desc))
				}
			}
			if section == "Tips:" {
				for _, lead := range []string{"Please note that ", "Note that ", "Keep in mind that "} {
					if tail, ok := strings.CutPrefix(trimmed, "• "+lead); ok {
						line = "  • " + tail
						break
					}
				}
			}
			if strings.HasPrefix(trimmed, "-") && strings.HasPrefix(line, "  ") {
				if spec, description, ok := strings.Cut(trimmed, "  "); ok {
					line = "  " + spec + "  " + strings.TrimLeft(description, " ")
				}
			}
			result.WriteString(line)
			result.WriteByte('\n')
		}
	}
	return []byte(result.String())
}

func briefDescription(description string) string {
	end := len(description)
	length := utf8.RuneCountInString(description)
	if length > 90 {
		for _, separator := range []string{"; ", ". ", ": "} {
			if index := strings.Index(description, separator); index >= 0 && index < end {
				end = index
			}
		}
	}
	if length > 60 && strings.HasSuffix(strings.TrimSuffix(description, "."), ")") {
		if index := strings.LastIndex(description, " ("); index >= 0 && index < end {
			end = index
		}
	}
	if strings.Count(description[:end], "(") != strings.Count(description[:end], ")") {
		return description
	}
	if end == len(description) {
		return description
	}
	tail := strings.ToLower(description[end:])
	for _, caution := range []string{"rollback", "rolled back", "irreversible", "--yes", "confirm", "high-risk", "user or bot", "user and bot", "identity only"} {
		if strings.Contains(tail, caution) {
			return description
		}
	}
	clause, _, _ := strings.Cut(strings.TrimLeft(tail, ";. "), "; ")
	for _, identity := range []string{"user/bot", "user-only", "bot-only", "user only", "bot only"} {
		if clause == identity {
			return description[:end] + "; " + identity
		}
		if strings.Contains(tail, identity) {
			return description
		}
	}
	return description[:end]
}
