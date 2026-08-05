// Test overview:
//
// System under test: opencode provider command builder.
// These tests exercise run, session, extra args, and prompt ordering.
// The suite protects provider-specific CLI arguments from regressions.

package opencode

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func TestInspectSkillsUsesStructuredDebugCatalog(t *testing.T) {
	t.Parallel()

	deps := skillInspectionDependencies{
		executable: func(context.Context, string, string, []string) (providers.SkillInspection, error) {
			return providers.SkillInspection{
				Command: "opencode", Path: "/resolved/opencode", Version: "1.2.3",
			}, nil
		},
		debug: func(_ context.Context, spec providers.CommandSpec) ([]byte, []byte, error) {
			want := providers.CommandSpec{
				Path: "/resolved/opencode", Args: []string{"debug", "skill"},
				Env: []string{"OPENCODE_TEST=1"}, Workdir: "/workspace",
			}
			if !reflect.DeepEqual(spec, want) {
				t.Fatalf("debug spec = %#v, want %#v", spec, want)
			}
			return []byte(`[
				{"name":"zeta","description":"Z","location":"/skills/zeta/SKILL.md","content":"secret instructions"},
				{"name":"alpha","description":"A","location":"/skills/alpha/SKILL.md","content":"other secret"}
			]`), []byte("plugin warning\n"), nil
		},
	}
	got, err := inspectSkills(context.Background(), providers.SkillInspectionRequest{
		CommandPath: "opencode", Workdir: "/workspace", Env: []string{"OPENCODE_TEST=1"},
	}, deps)
	if err != nil {
		t.Fatal(err)
	}
	want := providers.SkillInspection{
		Command: "opencode", Path: "/resolved/opencode", Version: "1.2.3",
		Support: providers.SkillSupport{
			Catalog: providers.SkillCatalogComplete, DisableAll: providers.SkillEnforcementModelOnly,
			SelectOnly: providers.SkillEnforcementModelOnly, DisableSome: providers.SkillEnforcementModelOnly,
			Activity: providers.SkillActivityNative,
		},
		Skills: []providers.Skill{
			{Name: "alpha", Description: "A", Location: "/skills/alpha/SKILL.md"},
			{Name: "zeta", Description: "Z", Location: "/skills/zeta/SKILL.md"},
		},
		Diagnostics: []providers.SkillDiagnostic{{Message: "plugin warning"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("inspection = %#v, want %#v", got, want)
	}
}

func TestInspectSkillsRejectsMalformedStructuredDebugCatalog(t *testing.T) {
	t.Parallel()

	deps := skillInspectionDependencies{
		executable: func(context.Context, string, string, []string) (providers.SkillInspection, error) {
			return providers.SkillInspection{Command: "opencode", Path: "/opencode"}, nil
		},
		debug: func(context.Context, providers.CommandSpec) ([]byte, []byte, error) {
			return []byte(`[{"name":"review","content":"instructions"}]`), nil, nil
		},
	}
	_, err := inspectSkills(context.Background(), providers.SkillInspectionRequest{}, deps)
	if err == nil || !strings.Contains(err.Error(), "location") {
		t.Fatalf("error = %v, want malformed location error", err)
	}
}

func TestInspectSkillsReportsMissingStructuredDebugCommandAsUnsupported(t *testing.T) {
	t.Parallel()

	debugCalled := false
	deps := skillInspectionDependencies{
		executable: func(context.Context, string, string, []string) (providers.SkillInspection, error) {
			return providers.SkillInspection{Command: "opencode", Path: "/old/opencode"}, nil
		},
		debug: func(context.Context, providers.CommandSpec) ([]byte, []byte, error) {
			debugCalled = true
			return nil, nil, errDebugSkillUnsupported
		},
	}
	got, err := inspectSkills(context.Background(), providers.SkillInspectionRequest{}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if !debugCalled {
		t.Fatal("OpenCode structured skill feature probe was not attempted")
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

func TestRunDebugSkillDistinguishesUnsupportedCommandFromRuntimeFailure(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		stderr          string
		wantUnsupported bool
	}{
		{name: "missing skill command", stderr: "Unknown command: skill", wantUnsupported: true},
		{name: "missing debug command", stderr: "Unknown command: debug", wantUnsupported: true},
		{name: "runtime failure", stderr: "configuration failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := t.TempDir() + "/opencode"
			script := "#!/bin/sh\nprintf '%s\\n' '" + tt.stderr + "' >&2\nexit 1\n"
			if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			_, _, err := runDebugSkill(context.Background(), providers.CommandSpec{
				Path: path, Args: []string{"debug", "skill"},
			})
			if err == nil {
				t.Fatal("runDebugSkill succeeded")
			}
			if got := errors.Is(err, errDebugSkillUnsupported); got != tt.wantUnsupported {
				t.Fatalf("error = %v, unsupported = %v, want %v", err, got, tt.wantUnsupported)
			}
		})
	}
}

func TestApplySkillPolicyInjectsProcessLocalModelPermissions(t *testing.T) {
	t.Parallel()

	catalog := []providers.Skill{
		{Name: "review", Location: "/skills/review/SKILL.md"},
		{Name: "test", Location: "/skills/test/SKILL.md"},
	}
	tests := []struct {
		name   string
		policy providers.SkillPolicy
		want   string
	}{
		{name: "none", policy: providers.SkillPolicy{Mode: "none", AllowModelOnly: true}, want: `"skill":"deny"`},
		{name: "only", policy: providers.SkillPolicy{Mode: "only", Skills: []providers.SkillRef{{Location: "/skills/review/SKILL.md"}}, AllowModelOnly: true}, want: `"skill":{"*":"deny","review":"allow"}`},
		{name: "except", policy: providers.SkillPolicy{Mode: "except", Skills: []providers.SkillRef{{Name: "test"}}, AllowModelOnly: true}, want: `"skill":{"*":"allow","test":"deny"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, err := ApplySkillPolicy(providers.CommandSpec{
				Env: []string{`OPENCODE_CONFIG_CONTENT={"theme":"dark","permission":{"bash":"ask"}}`},
			}, tt.policy, catalog)
			if err != nil {
				t.Fatal(err)
			}
			joined := strings.Join(spec.Env, "\n")
			if !strings.Contains(joined, tt.want) || !strings.Contains(joined, `"theme":"dark"`) || !strings.Contains(joined, `"bash":"ask"`) {
				t.Fatalf("env = %q, want merged config containing %q", joined, tt.want)
			}
		})
	}
}

func TestApplySkillPolicyRejectsPartialDuplicateNameSelection(t *testing.T) {
	t.Parallel()

	catalog := []providers.Skill{
		{Name: "review", Location: "/one/review/SKILL.md"},
		{Name: "review", Location: "/two/review/SKILL.md"},
	}
	for _, mode := range []string{"only", "except"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			_, err := ApplySkillPolicy(providers.CommandSpec{}, providers.SkillPolicy{
				Mode:           mode,
				Skills:         []providers.SkillRef{{Location: "/one/review/SKILL.md"}},
				AllowModelOnly: true,
			}, catalog)
			if !errors.Is(err, providers.ErrSkillPolicyUnsupported) ||
				!strings.Contains(err.Error(), `duplicate skill name "review"`) {
				t.Fatalf("ApplySkillPolicy error = %v, want duplicate-name policy error", err)
			}
		})
	}

	_, err := ApplySkillPolicy(providers.CommandSpec{}, providers.SkillPolicy{
		Mode: "only",
		Skills: []providers.SkillRef{
			{Location: "/one/review/SKILL.md"},
			{Location: "/two/review/SKILL.md"},
		},
		AllowModelOnly: true,
	}, catalog)
	if err != nil {
		t.Fatalf("selecting every duplicate-name skill failed: %v", err)
	}
}

func TestBuildAndApplyRejectUnsupportedOpenCodePolicies(t *testing.T) {
	t.Parallel()

	_, err := Build(providers.Request{Skills: providers.SkillPolicy{Mode: "none"}})
	if !errors.Is(err, providers.ErrSkillPolicyUnsupported) || !strings.Contains(err.Error(), "AllowModelOnly") {
		t.Fatalf("Build error = %v, want model-only opt-in error", err)
	}
	_, err = ApplySkillPolicy(providers.CommandSpec{
		Env: []string{`OPENCODE_CONFIG_CONTENT={"permission":{"skill":"allow"}}`},
	}, providers.SkillPolicy{Mode: "none", AllowModelOnly: true}, nil)
	if !errors.Is(err, providers.ErrSkillPolicyUnsupported) || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("ApplySkillPolicy error = %v, want native config conflict", err)
	}
}

func TestBuildAddsRunSessionExtraArgsAndPrompt(t *testing.T) {
	t.Parallel()

	req := providers.Request{
		CommandPath:  "opencode",
		Prompt:       "--help",
		Continuation: "ghi",
		ExtraArgs:    []string{"--model", "glm-4.5"},
	}
	spec, err := Build(req)
	if err != nil {
		t.Fatal(err)
	}

	wantArgs := []string{"run", "--session", "ghi", "--format", "json", "--model", "glm-4.5", "--", "--help"}
	if spec.Path != "opencode" || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("got %q %#v, want opencode %#v", spec.Path, spec.Args, wantArgs)
	}
}

func TestParseOwnsOpenCodeStreamEvents(t *testing.T) {
	t.Parallel()

	event := Parse(`{"type":"text","sessionID":"session-1","part":{"id":"text-1","text":"hello"}}`)
	if !event.Recognized || event.Continuation != "session-1" {
		t.Fatalf("event = %#v, want recognized session", event)
	}
	wantText := []providers.TextFragment{{ID: "text-1", Text: "hello", Complete: true}}
	if !reflect.DeepEqual(event.Text, wantText) {
		t.Fatalf("text = %#v, want %#v", event.Text, wantText)
	}
	event = Parse(`{"type":"text","text":"top-level text"}`)
	wantText = []providers.TextFragment{{Text: "top-level text", Complete: true}}
	if !reflect.DeepEqual(event.Text, wantText) {
		t.Fatalf("top-level text = %#v, want %#v", event.Text, wantText)
	}
	event = Parse(`{"type":"tool_use","part":{"id":"part-1","type":"tool","tool":"bash","state":{"status":"completed","input":{"command":"go test ./..."}}}}`)
	wantActivities := []providers.Activity{
		{ID: "opencode:part-1", Kind: "command", Status: "running", Label: "go test ./...", Detail: `{"command":"go test ./..."}`},
		{ID: "opencode:part-1", Kind: "command", Status: "completed", Label: "go test ./..."},
	}
	if !reflect.DeepEqual(event.Activities, wantActivities) {
		t.Fatalf("activities = %#v, want %#v", event.Activities, wantActivities)
	}
}
