// Package guide holds what an MCP client is told, apart from the tools, so that the MCP bridge
// does without them.
package guide

import _ "embed"

// Instructions are what a client is told when it connects.
//
//go:embed instructions.md
var Instructions string
