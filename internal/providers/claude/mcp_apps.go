package claude

// An MCP Apps host reads an MCP tool call's view and calls the view's tools through
// Claude Code while the turn's process runs: the mcp_status, mcp_read_resource and
// mcp_call control requests.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/grafana/a3/internal/providers"
)

// mcpCallOfUse is the MCP call of a tool_use whose name is Claude Code's
// "mcp__<server>__<tool>", or nil for another tool.
func mcpCallOfUse(name string, input map[string]any) *providers.MCPCall {
	rest, ok := strings.CutPrefix(name, "mcp__")
	if !ok {
		return nil
	}
	server, tool, ok := strings.Cut(rest, "__")
	if !ok || server == "" || tool == "" {
		return nil
	}
	arguments, _ := json.Marshal(input)
	return &providers.MCPCall{Server: server, Tool: tool, Arguments: arguments}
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

// mcpResultOf is a tool_result as an MCP call result: its content blocks and
// whether it failed. Claude Code sends only the call's ID with it.
func mcpResultOf(block contentBlock) *providers.MCPCall {
	content := block.Content
	if text, ok := content.(string); ok {
		content = []map[string]any{{"type": "text", "text": text}}
	}
	result, err := json.Marshal(map[string]any{"content": content, "isError": block.IsError})
	if err != nil || len(result) > providers.MaxMCPResultBytes {
		return nil
	}
	return &providers.MCPCall{Result: result}
}

// errInputClosed reports a request after the turn's process stopped reading.
var errInputClosed = errors.New("the agent's turn has ended")

// MCPRequest sends one MCP Apps control request and returns Claude Code's
// response. A request that waits holds the input open, so the process
// answers it before it ends.
func (r *Runtime) MCPRequest(ctx context.Context, request map[string]any) (json.RawMessage, error) {
	switch request["subtype"] {
	case "mcp_status", "mcp_read_resource", "mcp_call":
	default:
		return nil, fmt.Errorf("claude: %v is not an MCP Apps request", request["subtype"])
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, errInputClosed
	}
	r.mcpCount++
	requestID := "a3-mcp-" + strconv.Itoa(r.mcpCount)
	answer := make(chan mcpAnswer, 1)
	if r.mcpRequests == nil {
		r.mcpRequests = make(map[string]chan mcpAnswer)
	}
	r.mcpRequests[requestID] = answer
	r.mu.Unlock()

	if err := r.writeJSON(map[string]any{"type": "control_request", "request_id": requestID, "request": request}); err != nil {
		r.dropMCPRequest(requestID)
		return nil, fmt.Errorf("write Claude %v: %w", request["subtype"], err)
	}
	select {
	case got := <-answer:
		return got.response, got.err
	case <-ctx.Done():
		r.dropMCPRequest(requestID)
		return nil, ctx.Err()
	}
}

type mcpAnswer struct {
	response json.RawMessage
	err      error
}

// answerMCPRequest delivers Claude Code's response to an MCPRequest, then
// lets the input close if nothing else holds it. It reports false for any
// other response.
func (r *Runtime) answerMCPRequest(requestID, subtype, message string, response json.RawMessage) bool {
	r.mu.Lock()
	answer, ok := r.mcpRequests[requestID]
	delete(r.mcpRequests, requestID)
	r.mu.Unlock()
	if !ok {
		return false
	}
	switch {
	case subtype == "error" && message != "":
		answer <- mcpAnswer{err: fmt.Errorf("claude: %s", message)}
	case subtype == "error":
		answer <- mcpAnswer{err: errors.New("claude: the MCP request failed")}
	default:
		answer <- mcpAnswer{response: response}
	}
	if err := r.closeIfIdle(); err != nil {
		r.callbacks.Error(fmt.Errorf("close Claude input: %w", err))
	}
	return true
}

func (r *Runtime) dropMCPRequest(requestID string) {
	r.mu.Lock()
	delete(r.mcpRequests, requestID)
	r.mu.Unlock()
	if err := r.closeIfIdle(); err != nil {
		r.callbacks.Error(fmt.Errorf("close Claude input: %w", err))
	}
}
