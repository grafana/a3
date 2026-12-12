package a3

// Grafana-local patch tests; not in upstream github.com/grafana/a3.

import "testing"

func TestValidateMCPServers(t *testing.T) {
	valid := []MCPServer{{Name: "grafana-assistant", URL: "http://127.0.0.1:1/mcp"}}
	tests := []struct {
		name    string
		req     Request
		native  bool
		wantErr bool
	}{
		{name: "none for any provider", req: Request{Provider: Claude}, native: true},
		{name: "ACP provider", req: Request{Provider: Opencode, MCPServers: valid}, native: true},
		{name: "non-ACP provider", req: Request{Provider: Claude, MCPServers: valid}, native: true, wantErr: true},
		{name: "exact command", req: Request{Provider: Opencode, MCPServers: valid}, native: false, wantErr: true},
		{name: "missing name", req: Request{Provider: Gemini, MCPServers: []MCPServer{{URL: "http://127.0.0.1:1/mcp"}}}, native: true, wantErr: true},
		{name: "relative URL", req: Request{Provider: Qwen, MCPServers: []MCPServer{{Name: "x", URL: "/mcp"}}}, native: true, wantErr: true},
		{name: "duplicate", req: Request{Provider: Qwen, MCPServers: append(valid, valid...)}, native: true, wantErr: true},
		{name: "stdio", req: Request{Provider: Opencode, MCPServers: []MCPServer{{Name: "files", Command: "files-mcp"}}}, native: true},
		{name: "command and URL", req: Request{Provider: Opencode, MCPServers: []MCPServer{{Name: "x", Command: "x", URL: "http://127.0.0.1:1/mcp"}}}, native: true, wantErr: true},
		{name: "pre-approved stdio tools", req: Request{Provider: Cursor, MCPServers: []MCPServer{{Name: "x", Command: "x", PreapprovedTools: []string{"t"}}}}, native: true, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateMCPServers(test.req, test.native)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateMCPServers() error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}

func TestACPMCPServersSortsHeaders(t *testing.T) {
	got := acpMCPServers([]MCPServer{{
		Name:    "s",
		URL:     "http://127.0.0.1:1/mcp",
		Headers: map[string]string{"X-B": "2", "Authorization": "Bearer t"},
	}})
	if len(got) != 1 || len(got[0].Headers) != 2 || got[0].Headers[0].Name != "Authorization" || got[0].Headers[1].Name != "X-B" {
		t.Fatalf("acpMCPServers() = %+v", got)
	}
}

func TestACPMCPServersKeepAStdioServersCommand(t *testing.T) {
	got := acpMCPServers([]MCPServer{{Name: "files", Command: "files-mcp", Args: []string{"-v"}, Env: map[string]string{"B": "2", "A": "1"}}})
	if len(got) != 1 || got[0].Command != "files-mcp" || len(got[0].Args) != 1 || len(got[0].Env) != 2 || got[0].Env[0].Name != "A" || got[0].URL != "" {
		t.Fatalf("acpMCPServers() = %+v", got)
	}
}
