package a3

// Grafana-local patch tests; not in upstream github.com/grafana/a3.

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
	"github.com/grafana/a3/pkg/codex"
)

func TestValidateGrafanaRequestOptions(t *testing.T) {
	gateway := []MCPServer{{Name: "grafana-assistant", URL: "http://127.0.0.1:1/mcp", PreapprovedTools: []string{"ping"}}}
	attachments := filepath.Join(t.TempDir(), "attachments")
	tests := []struct {
		name    string
		req     Request
		native  bool
		wantErr bool
	}{
		{name: "session mode for ACP", req: Request{Provider: Antigravity, SessionMode: "auto"}, native: true},
		{name: "session mode for Claude", req: Request{Provider: Claude, SessionMode: "auto"}, native: true, wantErr: true},
		{name: "session mode for exact command", req: Request{Provider: Gemini, SessionMode: "auto"}, wantErr: true},
		{name: "system prompt for Antigravity", req: Request{Provider: Antigravity, SystemPromptAppend: "x"}, native: true},
		{name: "system prompt for OpenCode", req: Request{Provider: Opencode, SystemPromptAppend: "x"}, native: true, wantErr: true},
		{name: "additional directories for ACP", req: Request{Provider: Antigravity, AdditionalDirectories: []string{attachments}}, native: true},
		{name: "additional directories for Claude", req: Request{Provider: Claude, AdditionalDirectories: []string{attachments}}, native: true, wantErr: true},
		{name: "relative additional directory", req: Request{Provider: Antigravity, AdditionalDirectories: []string{"attachments"}}, native: true, wantErr: true},
		{name: "preapproved tools for Antigravity", req: Request{Provider: Antigravity, MCPServers: gateway}, native: true},
		{name: "preapproved tools for Cursor", req: Request{Provider: Cursor, MCPServers: gateway}, native: true},
		{name: "preapproved tools for the Cursor SDK", req: Request{Provider: CursorSDK, MCPServers: gateway}, native: true},
		{name: "preapproved tools for Gemini", req: Request{Provider: Gemini, MCPServers: gateway}, native: true, wantErr: true},
		{name: "subagent follow for OpenCode", req: Request{Provider: Opencode, FollowSubagents: true}, native: true},
		{name: "subagent follow for Antigravity", req: Request{Provider: Antigravity, FollowSubagents: true}, native: true},
		{name: "subagent follow for Cursor", req: Request{Provider: Cursor, FollowSubagents: true}, native: true, wantErr: true},
		{name: "subagent follow for an exact command", req: Request{Provider: Opencode, FollowSubagents: true}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateACPSessionOptions(test.req, test.native)
			if err == nil {
				err = validateMCPServers(test.req, test.native)
			}
			if (err != nil) != test.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}

func TestValidateCodexApprovals(t *testing.T) {
	tests := []struct {
		name    string
		req     Request
		wantErr bool
	}{
		{name: "none", req: Request{Provider: Claude}},
		{name: "full access", req: Request{Provider: Codex, Codex: codex.Options{ApprovalPolicy: codex.ApprovalNever, ApprovalsReviewer: codex.ReviewerUser}}},
		{name: "auto review", req: Request{Provider: Codex, Codex: codex.Options{ApprovalsReviewer: codex.ReviewerAutoReview}}},
		{name: "other provider", req: Request{Provider: Claude, Codex: codex.Options{ApprovalPolicy: codex.ApprovalNever}}, wantErr: true},
		{name: "unknown policy", req: Request{Provider: Codex, Codex: codex.Options{ApprovalPolicy: "sometimes"}}, wantErr: true},
		{name: "unknown reviewer", req: Request{Provider: Codex, Codex: codex.Options{ApprovalsReviewer: "robot"}}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := validateCodexApprovals(test.req); (err != nil) != test.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}

func TestAntigravityCommandAndPermissionTitles(t *testing.T) {
	spec, err := buildCommand(Request{Provider: Antigravity, CommandPath: "/opt/agy", Workdir: "/work", Model: "gemini-4-carbon", ExtraArgs: []string{"--dangerously-skip-permissions"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"acp", "--dangerously-skip-permissions"}; !slices.Equal(spec.Args, want) {
		t.Fatalf("args = %q, want %q: the model travels over ACP", spec.Args, want)
	}
	if _, err := buildCommand(Request{Provider: Antigravity, Workdir: "/work", ExtraArgs: []string{"--worker"}}); err == nil {
		t.Fatal("a managed flag was accepted")
	}

	titles := preapprovedPermissionTitles(Antigravity, []MCPServer{{Name: "grafana-assistant", PreapprovedTools: []string{"ping", "search"}}})
	if want := []string{"Run mcp_grafana-assistant_ping", "Run mcp_grafana-assistant_search"}; !slices.Equal(titles, want) {
		t.Fatalf("titles = %q, want %q", titles, want)
	}
}

func TestCursorPermissionTitles(t *testing.T) {
	titles := preapprovedPermissionTitles(Cursor, []MCPServer{{Name: "grafana-assistant", PreapprovedTools: []string{"ping"}}})
	if want := []string{"grafana-assistant-ping: ping"}; !slices.Equal(titles, want) {
		t.Fatalf("titles = %q, want %q", titles, want)
	}
}

func TestValidateImages(t *testing.T) {
	dir := t.TempDir()
	png := []Image{{Path: filepath.Join(dir, "a.png"), MediaType: "image/png"}}
	tests := []struct {
		name    string
		req     Request
		native  bool
		wantErr string
	}{
		{name: "Claude", req: Request{Provider: Claude, Prompt: "x", Images: png}, native: true},
		{name: "Codex", req: Request{Provider: Codex, Prompt: "x", Images: png}, native: true},
		{name: "ACP", req: Request{Provider: Cursor, Prompt: "x", Images: png}, native: true},
		{name: "Pi", req: Request{Provider: Pi, Prompt: "x", Images: png}, native: true},
		{name: "exact command", req: Request{Provider: Claude, Prompt: "x", Images: png}, wantErr: "does not take images"},
		{name: "a provider without an image protocol", req: Request{Provider: TestEcho, Prompt: "x", Images: png}, native: true, wantErr: `provider "testecho" does not take images`},
		{name: "no prompt", req: Request{Provider: Claude, Images: png}, native: true, wantErr: "images need a prompt"},
		{name: "relative path", req: Request{Provider: Claude, Prompt: "x", Images: []Image{{Path: "a.png", MediaType: "image/png"}}}, native: true, wantErr: "absolute path"},
		{name: "not an image", req: Request{Provider: Claude, Prompt: "x", Images: []Image{{Path: filepath.Join(dir, "a.pdf"), MediaType: "application/pdf"}}}, native: true, wantErr: "not image/*"},
		{name: "no subtype", req: Request{Provider: Claude, Prompt: "x", Images: []Image{{Path: filepath.Join(dir, "a"), MediaType: "image/"}}}, native: true, wantErr: "not image/*"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateImages(test.req, test.native)
			if test.wantErr == "" {
				if err != nil {
					t.Fatalf("error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("error = %v, want %q", err, test.wantErr)
			}
		})
	}
}

func TestInlineImagesAreReadForClaudeButNotForCodex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.png")
	if err := os.WriteFile(path, []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}
	images := []Image{{Path: path, MediaType: "image/png"}}

	got, err := inlineImages(Request{Provider: Claude, Images: images})
	if err != nil {
		t.Fatal(err)
	}
	if want := []providers.Image{{MediaType: "image/png", Data: "cG5n"}}; !slices.Equal(got, want) {
		t.Fatalf("images = %+v, want %+v", got, want)
	}
	if got, err := inlineImages(Request{Provider: Codex, Images: images}); err != nil || got != nil {
		t.Fatalf("Codex images = %+v, %v; Codex reads the file by its path", got, err)
	}
	if _, err := inlineImages(Request{Provider: Claude, Images: []Image{{Path: path + ".gone", MediaType: "image/png"}}}); err == nil {
		t.Fatal("a missing image was accepted")
	}
}

func TestRequestSnapshotOwnsAdditionalDirectories(t *testing.T) {
	dirs := []string{"/tmp/a3-a", "/tmp/a3-b"}
	snapshot := requestSnapshot(Request{AdditionalDirectories: dirs})
	dirs[0] = "/changed"
	if snapshot.AdditionalDirectories[0] != "/tmp/a3-a" {
		t.Fatal("request retained caller-owned directories")
	}
}
