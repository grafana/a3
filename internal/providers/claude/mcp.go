package claude

import (
	"github.com/grafana/a3/internal/providers"
	"net/url"
	"strings"
)

// mcpCallOfUse is the MCP call of a tool_use whose name is Claude Code's
// "mcp__<server>__<tool>", or nil for another tool.
func mcpCallOfUse(name string) *providers.MCPCall {
	rest, ok := strings.CutPrefix(name, "mcp__")
	if !ok {
		return nil
	}
	server, tool, ok := strings.Cut(rest, "__")
	if !ok || server == "" || tool == "" {
		return nil
	}

	return &providers.MCPCall{Server: server, Tool: tool}
}

// toolUseMeta is how Claude Code shows one tool call of an "assistant"
// record, such as a claude.ai connector's tool and server names and the
// server's icon. Claude Code sends it next to the message and does not
// document it, so each field can be missing.
type toolUseMeta struct {
	ID                string `json:"id"`
	DisplayName       string `json:"display_name"`
	ServerDisplayName string `json:"server_display_name"`
	IconURL           string `json:"icon_url"`
}

// maxToolUseIconURL bounds an icon URL from tool_use_meta. A longer one is
// left out.
const maxToolUseIconURL = 4096

// showToolUses puts the names and icon of tool_use_meta on the MCP calls
// among activities, whose IDs have prefix.
func showToolUses(prefix string, activities []providers.Activity, meta []toolUseMeta) {
	for _, entry := range meta {
		for i := range activities {
			call := activities[i].MCP
			if call == nil || call.Server == "" || activities[i].ID != prefix+entry.ID {
				continue
			}
			call.Title = providers.MCPTitle(entry.DisplayName)
			call.ServerTitle = providers.MCPTitle(entry.ServerDisplayName)
			call.IconURL = httpsURL(entry.IconURL)
		}
	}
}

// httpsURL is value when it is an absolute https URL, else empty: the chat
// loads the icon from it.
func httpsURL(value string) string {
	if len(value) > maxToolUseIconURL {
		return ""
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
		return ""
	}
	return parsed.String()
}
