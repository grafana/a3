// Test overview:
//
// System under test: Qwen provider command builder.
// These tests exercise resume, prompt, live structured output, managed flags, and extra argument mapping.
// The suite protects provider-specific CLI arguments from regressions.

package qwen

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func TestInspectSkillsUsesFeatureGatedWorkspaceCatalog(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/capabilities":
			_, _ = writer.Write([]byte(`{"v":1,"features":["workspace_skills"],"workspaceCwd":"/workspace"}`))
		case "/workspace/skills":
			_, _ = writer.Write([]byte(`{
				"v":1,"workspaceCwd":"/workspace","initialized":true,
				"skills":[
					{"kind":"skill","status":"ok","name":"zeta","description":"Z","level":"extension","modelInvocable":false,"installedPath":"/extensions/zeta/SKILL.md"},
					{"kind":"skill","status":"ok","name":"alpha","description":"A","level":"project","modelInvocable":true,"installedPath":"/workspace/.qwen/skills/alpha/SKILL.md"}
				]
			}`))
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	deps := skillInspectionDependencies{
		executable: func(context.Context, string, string, []string) (providers.SkillInspection, error) {
			return providers.SkillInspection{Command: "qwen", Path: "/resolved/qwen", Version: "0.16.2"}, nil
		},
		serve: func(_ context.Context, spec providers.CommandSpec) (string, func(), error) {
			if spec.Path != "/resolved/qwen" || spec.Workdir != "/workspace" {
				t.Fatalf("serve spec = %#v", spec)
			}
			return server.URL, func() {}, nil
		},
	}
	got, err := inspectSkills(context.Background(), providers.SkillInspectionRequest{
		CommandPath: "qwen", Workdir: "/workspace",
	}, deps)
	if err != nil {
		t.Fatal(err)
	}
	want := providers.SkillInspection{
		Command: "qwen", Path: "/resolved/qwen", Version: "0.16.2",
		Support: providers.SkillSupport{
			Catalog: providers.SkillCatalogComplete, DisableAll: providers.SkillEnforcementUnsupported,
			SelectOnly: providers.SkillEnforcementUnsupported, DisableSome: providers.SkillEnforcementUnsupported,
			Activity: providers.SkillActivityNative,
		},
		Skills: []providers.Skill{
			{Name: "alpha", Description: "A", Location: "/workspace/.qwen/skills/alpha/SKILL.md", Origin: "project", Enabled: "enabled", ModelInvocable: "enabled"},
			{Name: "zeta", Description: "Z", Location: "/extensions/zeta/SKILL.md", Origin: "plugin", Enabled: "enabled", ModelInvocable: "disabled"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("inspection = %#v, want %#v", got, want)
	}
}

func TestInspectSkillsReturnsUnsupportedWithoutWorkspaceFeature(t *testing.T) {
	t.Parallel()

	var skillRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/workspace/skills" {
			skillRequests.Add(1)
		}
		_, _ = writer.Write([]byte(`{"v":1,"features":["capabilities"]}`))
	}))
	defer server.Close()
	deps := skillInspectionDependencies{
		executable: func(context.Context, string, string, []string) (providers.SkillInspection, error) {
			return providers.SkillInspection{Command: "qwen", Path: "/qwen"}, nil
		},
		serve: func(context.Context, providers.CommandSpec) (string, func(), error) {
			return server.URL, func() {}, nil
		},
	}
	got, err := inspectSkills(context.Background(), providers.SkillInspectionRequest{}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if got.Support.Catalog != providers.SkillCatalogUnsupported || got.Support.Activity != providers.SkillActivityNative {
		t.Fatalf("support = %#v", got.Support)
	}
	if skillRequests.Load() != 0 {
		t.Fatalf("made %d unadvertised workspace skill requests", skillRequests.Load())
	}
}

func TestInspectSkillsPreheatsColdStructuredWorkspaceCatalog(t *testing.T) {
	t.Parallel()

	var skillRequests atomic.Int32
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests = append(requests, request.Method+" "+request.URL.RequestURI())
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/capabilities":
			_, _ = writer.Write([]byte(`{"v":1,"features":["workspace_skills","workspace_acp_preheat"]}`))
		case "/workspace/acp/preheat":
			_, _ = writer.Write([]byte(`{"ready":true,"channelLive":true,"durationMs":1}`))
		case "/workspace/skills":
			if skillRequests.Add(1) == 1 {
				_, _ = writer.Write([]byte(`{"v":1,"workspaceCwd":"/workspace","initialized":false,"skills":[]}`))
				return
			}
			_, _ = writer.Write([]byte(`{"v":1,"workspaceCwd":"/workspace","initialized":true,"skills":[{"kind":"skill","status":"ok","name":"review","description":"Review","level":"project","modelInvocable":true,"installedPath":"/workspace/review/SKILL.md"}]}`))
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	deps := skillInspectionDependencies{
		executable: func(context.Context, string, string, []string) (providers.SkillInspection, error) {
			return providers.SkillInspection{Command: "qwen", Path: "/qwen"}, nil
		},
		serve: func(context.Context, providers.CommandSpec) (string, func(), error) {
			return server.URL, func() {}, nil
		},
	}
	got, err := inspectSkills(context.Background(), providers.SkillInspectionRequest{Workdir: "/workspace"}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if got.Support.Catalog != providers.SkillCatalogComplete || len(got.Skills) != 1 || got.Skills[0].Name != "review" {
		t.Fatalf("inspection = %#v, want initialized review catalog", got)
	}
	wantRequests := []string{
		"GET /capabilities", "GET /workspace/skills",
		"POST /workspace/acp/preheat?timeoutMs=10000", "GET /workspace/skills",
	}
	if !reflect.DeepEqual(requests, wantRequests) {
		t.Fatalf("requests = %#v, want %#v", requests, wantRequests)
	}
}

func TestInspectSkillsReportsMissingServeProtocolAsUnsupported(t *testing.T) {
	t.Parallel()

	serveCalled := false
	deps := skillInspectionDependencies{
		executable: func(context.Context, string, string, []string) (providers.SkillInspection, error) {
			return providers.SkillInspection{Command: "qwen", Path: "/old/qwen"}, nil
		},
		serve: func(context.Context, providers.CommandSpec) (string, func(), error) {
			serveCalled = true
			return "", nil, errServeUnsupported
		},
	}
	got, err := inspectSkills(context.Background(), providers.SkillInspectionRequest{}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if !serveCalled {
		t.Fatal("Qwen Serve feature probe was not attempted")
	}
	want := providers.SkillSupport{
		Catalog: providers.SkillCatalogUnsupported, DisableAll: providers.SkillEnforcementUnsupported,
		SelectOnly: providers.SkillEnforcementUnsupported, DisableSome: providers.SkillEnforcementUnsupported,
		Activity: providers.SkillActivityUnsupported,
	}
	if !reflect.DeepEqual(got.Support, want) || len(got.Diagnostics) != 1 {
		t.Fatalf("inspection = %#v, want unsupported diagnostic", got)
	}
}

func TestInspectSkillsPreservesStructuredPreheatFailure(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/capabilities":
			_, _ = writer.Write([]byte(`{"v":1,"features":["workspace_skills","workspace_acp_preheat"]}`))
		case "/workspace/acp/preheat":
			_, _ = writer.Write([]byte(`{"ready":false,"channelLive":false,"durationMs":10000,"reason":"timeout","error":"ACP channel remained cold"}`))
		case "/workspace/skills":
			_, _ = writer.Write([]byte(`{"v":1,"workspaceCwd":"/workspace","initialized":false,"skills":[]}`))
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	deps := skillInspectionDependencies{
		executable: func(context.Context, string, string, []string) (providers.SkillInspection, error) {
			return providers.SkillInspection{Command: "qwen", Path: "/qwen"}, nil
		},
		serve: func(context.Context, providers.CommandSpec) (string, func(), error) {
			return server.URL, func() {}, nil
		},
	}
	got, err := inspectSkills(context.Background(), providers.SkillInspectionRequest{}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if got.Support.Catalog != providers.SkillCatalogPartial || len(got.Diagnostics) != 2 {
		t.Fatalf("inspection = %#v, want preheat and cold-snapshot diagnostics", got)
	}
	if message := got.Diagnostics[0].Message; !strings.Contains(message, "timeout") || !strings.Contains(message, "ACP channel remained cold") {
		t.Fatalf("preheat diagnostic = %q, want structured reason and error", message)
	}
}

func TestStartServeDistinguishesUnsupportedCommandFromRuntimeFailure(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		stderr          string
		wantUnsupported bool
	}{
		{name: "unsupported", stderr: "Unknown command: serve", wantUnsupported: true},
		{name: "runtime failure", stderr: "configuration failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := t.TempDir() + "/qwen"
			script := "#!/bin/sh\nprintf '%s\\n' '" + tt.stderr + "' >&2\nexit 1\n"
			if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			_, _, err := startServe(context.Background(), providers.CommandSpec{Path: path})
			if err == nil {
				t.Fatal("startServe succeeded")
			}
			if got := errors.Is(err, errServeUnsupported); got != tt.wantUnsupported {
				t.Fatalf("error = %v, unsupported = %v, want %v", err, got, tt.wantUnsupported)
			}
		})
	}
}

func TestQwenServeExitPrefersCanceledContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := qwenServeExitError(ctx, errors.New("signal: killed"), "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestInspectSkillsReportsColdAndMalformedWorkspaceSnapshots(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{name: "cold", body: `{"v":1,"workspaceCwd":"/workspace","initialized":false,"skills":[]}`},
		{name: "malformed", body: `{"v":1,"workspaceCwd":"/workspace","initialized":true,"skills":[{"kind":"skill","status":"ok"}]}`, wantErr: "name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				if request.URL.Path == "/capabilities" {
					_, _ = writer.Write([]byte(`{"v":1,"features":["workspace_skills"]}`))
					return
				}
				_, _ = writer.Write([]byte(tt.body))
			}))
			defer server.Close()
			deps := skillInspectionDependencies{
				executable: func(context.Context, string, string, []string) (providers.SkillInspection, error) {
					return providers.SkillInspection{Command: "qwen", Path: "/qwen"}, nil
				},
				serve: func(context.Context, providers.CommandSpec) (string, func(), error) {
					return server.URL, func() {}, nil
				},
			}
			got, err := inspectSkills(context.Background(), providers.SkillInspectionRequest{}, deps)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Support.Catalog != providers.SkillCatalogPartial || len(got.Diagnostics) != 1 {
				t.Fatalf("cold inspection = %#v, want partial diagnostic", got)
			}
		})
	}
}

func TestInspectSkillsHonorsCanceledContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := InspectSkills(ctx, providers.SkillInspectionRequest{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestBuildAddsResumePromptAndExtraArgs(t *testing.T) {
	t.Parallel()

	req := providers.Request{
		CommandPath:  "qwen",
		Prompt:       "hello",
		Continuation: "jkl",
		ExtraArgs:    []string{"--model", "qwen3-coder-plus"},
	}
	spec, err := Build(req)
	if err != nil {
		t.Fatal(err)
	}

	wantArgs := []string{"--resume", "jkl", "--prompt", "hello", "--output-format", "stream-json", "--include-partial-messages", "--model", "qwen3-coder-plus"}
	if spec.Path != "qwen" || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("got %q %#v, want qwen %#v", spec.Path, spec.Args, wantArgs)
	}
}

func TestParseOwnsQwenStreamEvents(t *testing.T) {
	t.Parallel()

	event := Parse(`{"type":"stream_event","session_id":"session-1","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hello"}}}`)
	if !event.Recognized || event.Continuation != "session-1" {
		t.Fatalf("event = %#v, want recognized session", event)
	}
	wantText := []providers.TextFragment{{ID: "agent", Delta: "hello"}}
	if !reflect.DeepEqual(event.Text, wantText) {
		t.Fatalf("text = %#v, want %#v", event.Text, wantText)
	}
	event = Parse(`{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"tool_use","id":"tool-1","name":"write_file","input":{"file_path":"main.go"}}}}`)
	wantActivity := []providers.Activity{{ID: "qwen:tool-1", Kind: "file-change", Status: "running", Label: "main.go", Detail: `{"file_path":"main.go"}`}}
	if !reflect.DeepEqual(event.Activities, wantActivity) {
		t.Fatalf("activities = %#v, want %#v", event.Activities, wantActivity)
	}
	event = Parse(`{"type":"result","is_error":true,"result":"model unavailable"}`)
	if event.Err == nil || !strings.Contains(event.Err.Error(), "model unavailable") {
		t.Fatalf("error = %v, want model unavailable", event.Err)
	}
}

func TestBuildRejectsPartialMessageOverride(t *testing.T) {
	t.Parallel()

	_, err := Build(providers.Request{ExtraArgs: []string{"--include-partial-messages=false"}})
	if err == nil || !strings.Contains(err.Error(), "managed by a3") {
		t.Fatalf("error = %v, want managed flag error", err)
	}
}
