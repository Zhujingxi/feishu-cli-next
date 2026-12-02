package skills

import (
	"embed"
	"io/fs"
)

//go:embed lark-next/SKILL.md
var content embed.FS

func EmbeddedFS() fs.FS { return content }

func EntryPrompt() string {
	data, _ := content.ReadFile("lark-next/SKILL.md")
	return string(data)
}
