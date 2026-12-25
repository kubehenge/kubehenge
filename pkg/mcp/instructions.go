package mcp

import _ "embed"

// Instructions are what a client is told when it connects.
//
//go:embed instructions.md
var Instructions string
