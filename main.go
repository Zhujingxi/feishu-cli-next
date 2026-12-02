// Copyright (c) 2026 Lark Technologies Pte. Ltd.
// SPDX-License-Identifier: MIT
//
// lark-cli — Feishu/Lark CLI tool (Go implementation).
package main

import (
	"os"

	_ "github.com/larksuite/cli/extension/credential/env" // activate env credential provider
	"github.com/larksuite/cli/next"
)

func main() {
	os.Exit(next.Execute())
}
