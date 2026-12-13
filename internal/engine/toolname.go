package engine

import "strings"

// normalizeToolName strips MCP server prefixes so the UI shows bash_exec, browser, and so on.
func normalizeToolName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.TrimPrefix(name, "mcp__cloud_computer__")
	name = strings.TrimPrefix(name, "cloud_computer__")
	return name
}
