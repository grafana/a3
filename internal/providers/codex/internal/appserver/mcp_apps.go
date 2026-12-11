package codexapp

// An MCP Apps host reads an MCP tool call's view and calls the view's tools through
// app-server while the run lasts: mcpServerStatus/list, mcpServer/resource/read and
// mcpServer/tool/call, on the run's thread.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/grafana/a3/internal/providers"
)

// mcpCallOf is an mcpToolCall item's call; its view is the one app-server
// captured from the tool's descriptor.
func mcpCallOf(value item) *providers.MCPCall {
	call := &providers.MCPCall{Server: value.Server, Tool: value.Tool, Arguments: value.Arguments, ResourceURI: value.MCPAppResourceURI}
	if call.ResourceURI == "" && value.MCPAppUI != nil {
		call.ResourceURI = value.MCPAppUI.ResourceURI
	}
	if len(value.Result) > 0 && string(value.Result) != "null" && len(value.Result) <= providers.MaxMCPResultBytes {
		call.Result = value.Result
	}
	// A ChatGPT app's call names the codex_apps server and a tool such as
	// slack.slack_search_channels; the app context names the app.
	if app := value.AppContext; app != nil {
		call.ServerTitle, call.Title = providers.MCPTitle(app.AppName), providers.MCPTitle(app.ActionName)
	}
	return call
}

// stringOf reads a JSON string, or "" for any other value.
func stringOf(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return ""
	}
	return text
}

// errRunEnded reports a request after the run's turn settled: app-server no
// longer has the thread's MCP connections for this run.
var errRunEnded = errors.New("the agent's turn has ended")

// MCPRequest sends one app-server request for an MCP Apps host on the run's
// thread, and returns its result.
func (r *Runtime) MCPRequest(ctx context.Context, method string, params map[string]any) (json.RawMessage, error) {
	switch method {
	case "mcpServerStatus/list", "mcpServer/resource/read", "mcpServer/tool/call":
	default:
		return nil, fmt.Errorf("codex: %s is not an MCP Apps request", method)
	}
	r.mu.Lock()
	if r.settled || r.threadID == "" {
		r.mu.Unlock()
		return nil, errRunEnded
	}
	params["threadId"] = r.threadID
	r.nextID++
	id := r.nextID
	key := strconv.FormatInt(id, 10)
	answer := make(chan rpcMessage, 1)
	if r.mcpRequests == nil {
		r.mcpRequests = make(map[string]chan rpcMessage)
	}
	r.mcpRequests[key] = answer
	r.mu.Unlock()

	if err := r.writeRequest(id, method, params); err != nil {
		r.dropMCPRequest(key)
		return nil, fmt.Errorf("write codex %s: %w", method, err)
	}
	select {
	case message := <-answer:
		if message.Error != nil {
			return nil, fmt.Errorf("codex %s: %s", method, message.Error.Message)
		}
		return message.Result, nil
	case <-ctx.Done():
		r.dropMCPRequest(key)
		return nil, ctx.Err()
	}
}

// answerMCPRequest delivers app-server's answer to an MCPRequest. It reports
// false for any other message.
func (r *Runtime) answerMCPRequest(message rpcMessage) bool {
	key := strings.TrimSpace(string(message.ID))
	r.mu.Lock()
	answer, ok := r.mcpRequests[key]
	delete(r.mcpRequests, key)
	r.mu.Unlock()
	if ok {
		answer <- message
	}
	return ok
}

func (r *Runtime) dropMCPRequest(key string) {
	r.mu.Lock()
	delete(r.mcpRequests, key)
	r.mu.Unlock()
}
