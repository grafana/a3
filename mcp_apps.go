package a3

// An MCP Apps host shows the view of an MCP tool call (a ui:// resource of the tool's
// server) and lets the view call the server's tools. The CLI holds the server's
// connection and its credentials, so the host asks the CLI, while the conversation's
// process runs: Claude Code's control requests, or Codex app-server's requests on the
// run's thread.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// ErrMCPAppsUnsupported reports a provider whose MCP servers a3 cannot reach
// for an MCP Apps host.
var ErrMCPAppsUnsupported = errors.New("a3: MCP Apps are unsupported for this provider")

// MCPResourceContent is one content of an MCP resource: its text, or its
// base64 blob.
type MCPResourceContent struct {
	URI      string `json:"uri"`
	MIMEType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
	Blob     string `json:"blob,omitempty"`
}

// mcpRequest sends one MCP Apps request through the conversation's CLI.
func (r *Conversation) mcpRequest(ctx context.Context, claudeRequest map[string]any, codexMethod string, codexParams map[string]any) (json.RawMessage, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-r.ready:
	case <-r.done:
		return nil, errors.New("a3: conversation finished")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(r.runCtx, cancel)
	defer stop()
	switch {
	case r.claudeRPC != nil:
		return r.claudeRPC.MCPRequest(ctx, claudeRequest)
	case r.codexRPC != nil:
		return r.codexRPC.MCPRequest(ctx, codexMethod, codexParams)
	default:
		return nil, ErrMCPAppsUnsupported
	}
}

// MCPToolResource returns the ui:// resource of a tool's view, from the
// tool's _meta.ui.resourceUri (or the older "ui/resourceUri"), or "" when the
// tool has no view.
func (r *Conversation) MCPToolResource(ctx context.Context, server, tool string) (string, error) {
	raw, err := r.mcpRequest(ctx, map[string]any{"subtype": "mcp_status"},
		"mcpServerStatus/list", map[string]any{"serverName": server})
	if err != nil {
		return "", fmt.Errorf("list the MCP servers: %w", err)
	}
	return toolResource(raw, server, tool)
}

type toolMeta struct {
	Name string `json:"name"`
	Meta struct {
		UI struct {
			ResourceURI string `json:"resourceUri"`
		} `json:"ui"`
		LegacyResourceURI string `json:"ui/resourceUri"`
	} `json:"_meta"`
}

func (t toolMeta) resource() string {
	if t.Meta.UI.ResourceURI != "" {
		return t.Meta.UI.ResourceURI
	}
	return t.Meta.LegacyResourceURI
}

// toolResource reads Claude Code's mcp_status ({"mcpServers": [{"name",
// "tools": [...]}]}) or Codex's mcpServerStatus/list ({"data": [{"name",
// "tools": {name: Tool}}]}).
func toolResource(raw json.RawMessage, server, tool string) (string, error) {
	var status struct {
		MCPServers []struct {
			Name  string     `json:"name"`
			Tools []toolMeta `json:"tools"`
		} `json:"mcpServers"`
		Data []struct {
			Name  string              `json:"name"`
			Tools map[string]toolMeta `json:"tools"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &status); err != nil {
		return "", fmt.Errorf("read the MCP servers: %w", err)
	}
	for _, entry := range status.MCPServers {
		if entry.Name != server {
			continue
		}
		for _, candidate := range entry.Tools {
			if candidate.Name == tool {
				return candidate.resource(), nil
			}
		}
	}
	for _, entry := range status.Data {
		if entry.Name == server {
			if candidate, ok := entry.Tools[tool]; ok {
				return candidate.resource(), nil
			}
		}
	}
	return "", nil
}

// MCPResourceRequest identifies a resource and its optional originating tool call.
type MCPResourceRequest struct {
	Server       string
	URI          string
	OriginCallID string
}

// ReadMCPResource reads an MCP resource through the agent's connection.
func (r *Conversation) ReadMCPResource(ctx context.Context, request MCPResourceRequest) ([]MCPResourceContent, error) {
	server, uri, callID := request.Server, request.URI, request.OriginCallID
	params := map[string]any{"server": server, "uri": uri}
	if callID != "" {
		params["originCallId"] = callID
	}
	raw, err := r.mcpRequest(ctx, map[string]any{"subtype": "mcp_read_resource", "serverName": server, "uri": uri},
		"mcpServer/resource/read", params)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", uri, err)
	}
	var read struct {
		Contents []MCPResourceContent `json:"contents"`
	}
	if err := json.Unmarshal(raw, &read); err != nil {
		return nil, fmt.Errorf("read %s: %w", uri, err)
	}
	return read.Contents, nil
}

// CallMCPTool calls a tool of one of the CLI's MCP servers for a view and
// returns its MCP result. The CLI checks the call as it checks its own.
func (r *Conversation) CallMCPTool(ctx context.Context, server, tool string, arguments json.RawMessage) (json.RawMessage, error) {
	var args any = map[string]any{}
	if len(arguments) > 0 {
		if err := json.Unmarshal(arguments, &args); err != nil {
			return nil, fmt.Errorf("the arguments of %s are not JSON: %w", tool, err)
		}
	}
	raw, err := r.mcpRequest(ctx, map[string]any{"subtype": "mcp_call", "tool": "mcp__" + server + "__" + tool, "arguments": args},
		"mcpServer/tool/call", map[string]any{"server": server, "tool": tool, "arguments": args})
	if err != nil {
		return nil, fmt.Errorf("call %s: %w", tool, err)
	}
	return raw, nil
}
