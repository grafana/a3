package a3

import (
	"errors"
	"fmt"
	"net/url"
	"sort"

	provideracp "github.com/grafana/a3/internal/providers/acp"
	"github.com/grafana/a3/internal/providers/antigravity"
	"github.com/grafana/a3/internal/providers/cursor"
)

func validateMCPServers(req Request, native bool) error {
	if len(req.MCPServers) == 0 {
		return nil
	}
	if !native || (!usesACP(req.Provider) && req.Provider != CursorSDK) {
		return fmt.Errorf("provider %q does not accept MCP servers through its protocol", req.Provider)
	}
	names := make(map[string]struct{}, len(req.MCPServers))
	for _, server := range req.MCPServers {
		if server.Name == "" {
			return errors.New("MCP server name is required")
		}
		if _, duplicate := names[server.Name]; duplicate {
			return fmt.Errorf("MCP server %q is listed twice", server.Name)
		}
		names[server.Name] = struct{}{}
		if len(server.PreapprovedTools) > 0 && permissionTitle(req.Provider) == nil && req.Provider != CursorSDK {
			return fmt.Errorf("provider %q does not accept preapproved MCP tools", req.Provider)
		}
		if server.Command != "" {
			if server.URL != "" || len(server.Headers) > 0 {
				return fmt.Errorf("MCP server %q has a command and a URL", server.Name)
			}
			if len(server.PreapprovedTools) > 0 {
				return fmt.Errorf("MCP server %q pre-approves tools of a stdio server", server.Name)
			}
			continue
		}
		parsed, err := url.Parse(server.URL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return fmt.Errorf("MCP server %q needs an absolute http or https URL", server.Name)
		}
	}
	return nil
}

func acpMCPServers(servers []MCPServer) []provideracp.MCPServer {
	if len(servers) == 0 {
		return nil
	}
	out := make([]provideracp.MCPServer, 0, len(servers))
	for _, server := range servers {
		out = append(out, provideracp.MCPServer{
			Name: server.Name, URL: server.URL, Headers: sortedHeaders(server.Headers),
			Command: server.Command, Args: append([]string(nil), server.Args...), Env: sortedHeaders(server.Env),
		})
	}
	return out
}

// sortedHeaders lists name-value pairs by name, so a request is the same
// for the same map.
func sortedHeaders(values map[string]string) []provideracp.Header {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	headers := make([]provideracp.Header, 0, len(names))
	for _, name := range names {
		headers = append(headers, provideracp.Header{Name: name, Value: values[name]})
	}
	return headers
}

// preapprovedPermissionTitles returns the permission prompt titles that the
// ACP runtime approves without asking.
func preapprovedPermissionTitles(provider Provider, servers []MCPServer) []string {
	title := permissionTitle(provider)
	if title == nil {
		return nil
	}
	var titles []string
	for _, server := range servers {
		for _, tool := range server.PreapprovedTools {
			titles = append(titles, title(server.Name, tool))
		}
	}
	return titles
}

// preapprovedMCPTools returns the server -> tool map for ACP providers that
// also prompt for proxied MCP tool calls by server and tool name.
func preapprovedMCPTools(provider Provider, servers []MCPServer) map[string][]string {
	if provider != Antigravity {
		return nil
	}
	var allowed map[string][]string
	for _, server := range servers {
		if len(server.PreapprovedTools) == 0 {
			continue
		}
		if allowed == nil {
			allowed = make(map[string][]string)
		}
		allowed[server.Name] = append([]string(nil), server.PreapprovedTools...)
	}
	return allowed
}

// permissionTitle returns how the provider titles its permission prompt for
// an MCP tool, or nil for a provider whose prompts a3 cannot match.
func permissionTitle(provider Provider) func(server, tool string) string {
	switch provider {
	case Antigravity:
		return antigravity.PermissionTitle
	case Cursor:
		return cursor.PermissionTitle
	default:
		return nil
	}
}
