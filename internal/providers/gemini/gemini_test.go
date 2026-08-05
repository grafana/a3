// Test overview:
//
// System under test: Gemini provider command builder.
// These tests exercise prompt and extra argument mapping.
// The suite protects provider-specific CLI arguments from regressions.

package gemini

import (
	"context"
	"errors"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/grafana/a3/internal/providers"
)

func TestInspectSkillsDoesNotParseTerminalSkillListings(t *testing.T) {
	t.Parallel()

	path := t.TempDir() + "/gemini"
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf 'gemini 0.25.1\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := InspectSkills(context.Background(), providers.SkillInspectionRequest{CommandPath: path})
	if err != nil {
		t.Fatal(err)
	}
	want := providers.SkillSupport{
		Catalog:     providers.SkillCatalogUnsupported,
		DisableAll:  providers.SkillEnforcementModelOnly,
		SelectOnly:  providers.SkillEnforcementModelOnly,
		DisableSome: providers.SkillEnforcementModelOnly,
		Activity:    providers.SkillActivityNative,
	}
	if got.Version != "0.25.1" || !reflect.DeepEqual(got.Support, want) || len(got.Skills) != 0 {
		t.Fatalf("inspection = %#v, want unsupported catalog/policy and native activity", got)
	}
}

func TestInspectSkillsFeatureProbesProcessLocalPolicyFlag(t *testing.T) {
	t.Parallel()

	path := t.TempDir() + "/gemini-old"
	script := "#!/bin/sh\nif [ \"$1\" = \"--policy\" ]; then exit 2; fi\nprintf 'gemini 0.24.0\\n'\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := InspectSkills(context.Background(), providers.SkillInspectionRequest{CommandPath: path})
	if err != nil {
		t.Fatal(err)
	}
	if got.Support.DisableAll != providers.SkillEnforcementUnsupported ||
		got.Support.SelectOnly != providers.SkillEnforcementUnsupported ||
		got.Support.DisableSome != providers.SkillEnforcementUnsupported ||
		len(got.Diagnostics) != 1 || !strings.Contains(got.Diagnostics[0].Message, "--policy") {
		t.Fatalf("inspection = %#v, want unavailable policy diagnostic", got)
	}
}

func TestBuildRejectsUnoptedAndConflictingGeminiSkillPolicy(t *testing.T) {
	t.Parallel()

	_, err := Build(providers.Request{Skills: providers.SkillPolicy{Mode: "none"}})
	if !errors.Is(err, providers.ErrSkillPolicyUnsupported) || !strings.Contains(err.Error(), "AllowModelOnly") {
		t.Fatalf("error = %v, want model-only opt-in", err)
	}
	for _, args := range [][]string{{"--policy", "/tmp/native.toml"}, {"--policy=/tmp/native.toml"}, {"--admin-policy", "/tmp/native.toml"}} {
		_, err := Build(providers.Request{
			Skills: providers.SkillPolicy{Mode: "none", AllowModelOnly: true}, ExtraArgs: args,
		})
		if !errors.Is(err, providers.ErrSkillPolicyUnsupported) || !strings.Contains(err.Error(), "conflicts") {
			t.Fatalf("args %v error = %v, want native policy conflict", args, err)
		}
	}
}

func TestApplySkillPolicyCreatesAndCleansProcessLocalPolicy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		policy providers.SkillPolicy
		want   []string
	}{
		{
			name: "none", policy: providers.SkillPolicy{Mode: "none", AllowModelOnly: true},
			want: []string{`toolName = "activate_skill"`, `decision = "deny"`},
		},
		{
			name: "only", policy: providers.SkillPolicy{Mode: "only", Skills: []providers.SkillRef{{Name: "review"}}, AllowModelOnly: true},
			want: []string{`toolName = "activate_skill"`, `argsPattern = '^\{"name":"(?!(?:review)"\}$).+"\}$'`, `decision = "deny"`},
		},
		{
			name: "except", policy: providers.SkillPolicy{Mode: "except", Skills: []providers.SkillRef{{Name: "review"}}, AllowModelOnly: true},
			want: []string{`toolName = "activate_skill"`, `argsPattern = '^\{"name":"(?:review)"\}$'`, `decision = "deny"`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, cleanup, err := ApplySkillPolicy(providers.CommandSpec{Args: []string{"--output-format", "stream-json"}}, tt.policy)
			if err != nil {
				t.Fatal(err)
			}
			if len(spec.Args) != 4 || spec.Args[2] != "--policy" {
				t.Fatalf("args = %#v, want appended --policy path", spec.Args)
			}
			path := spec.Args[3]
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, fragment := range tt.want {
				if !strings.Contains(string(data), fragment) {
					t.Fatalf("policy = %q, want %q", data, fragment)
				}
			}
			cleanup()
			cleanup()
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("policy path remains after cleanup: %v", err)
			}
		})
	}
}

func TestGeminiSkillPolicyMatchesNamesExactly(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		mode             string
		wantReviewDenied bool
		wantPrefixDenied bool
	}{
		{name: "only", mode: "only", wantReviewDenied: false, wantPrefixDenied: true},
		{name: "except", mode: "except", wantReviewDenied: true, wantPrefixDenied: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			spec, cleanup, err := ApplySkillPolicy(providers.CommandSpec{}, providers.SkillPolicy{
				Mode: tt.mode, Skills: []providers.SkillRef{{Name: "review"}}, AllowModelOnly: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			data, err := os.ReadFile(spec.Args[1])
			if err != nil {
				t.Fatal(err)
			}
			pattern := policyArgsPattern(t, string(data))
			if got := geminiPatternMatches(t, pattern, `{"name":"review"}`); got != tt.wantReviewDenied {
				t.Fatalf("review denied = %v, want %v (pattern %q)", got, tt.wantReviewDenied, pattern)
			}
			if got := geminiPatternMatches(t, pattern, `{"name":"review-extra"}`); got != tt.wantPrefixDenied {
				t.Fatalf("review-extra denied = %v, want %v (pattern %q)", got, tt.wantPrefixDenied, pattern)
			}
		})
	}
}

func policyArgsPattern(t *testing.T, policy string) string {
	t.Helper()
	for _, line := range strings.Split(policy, "\n") {
		value, ok := strings.CutPrefix(line, "argsPattern = '")
		if ok && strings.HasSuffix(value, "'") {
			return strings.TrimSuffix(value, "'")
		}
	}
	t.Fatalf("policy has no argsPattern: %q", policy)
	return ""
}

func geminiPatternMatches(t *testing.T, pattern, input string) bool {
	t.Helper()
	const onlyPrefix = `^\{"name":"(?!(?:`
	const onlySuffix = `)"\}$).+"\}$`
	if choices, ok := strings.CutPrefix(pattern, onlyPrefix); ok {
		choices, ok = strings.CutSuffix(choices, onlySuffix)
		if !ok {
			t.Fatalf("malformed only pattern %q", pattern)
		}
		selected := regexp.MustCompile(`^\{"name":"(?:` + choices + `)"\}$`)
		allSkills := regexp.MustCompile(`^\{"name":".+"\}$`)
		return allSkills.MatchString(input) && !selected.MatchString(input)
	}
	compiled, err := regexp.Compile(pattern)
	if err != nil {
		t.Fatalf("compile pattern %q: %v", pattern, err)
	}
	return compiled.MatchString(input)
}

func TestApplySkillPolicyRejectsLocationOnlyGeminiReference(t *testing.T) {
	t.Parallel()

	_, cleanup, err := ApplySkillPolicy(providers.CommandSpec{}, providers.SkillPolicy{
		Mode: "only", Skills: []providers.SkillRef{{Location: "/skills/review/SKILL.md"}}, AllowModelOnly: true,
	})
	if cleanup != nil || !errors.Is(err, providers.ErrSkillPolicyUnsupported) || !strings.Contains(err.Error(), "name") {
		t.Fatalf("cleanup present = %t, error = %v", cleanup != nil, err)
	}
}

func TestBuildAddsPromptAndExtraArgs(t *testing.T) {
	t.Parallel()

	spec, err := Build(providers.Request{
		CommandPath:  "gemini",
		Prompt:       "hello",
		Continuation: "session-1",
		ExtraArgs:    []string{"--model", "gemini-2.5-pro", "--yolo"},
	})
	if err != nil {
		t.Fatal(err)
	}

	wantArgs := []string{"--prompt", "hello", "--resume", "session-1", "--output-format", "stream-json", "--model", "gemini-2.5-pro", "--yolo"}
	if spec.Path != "gemini" || !reflect.DeepEqual(spec.Args, wantArgs) {
		t.Fatalf("got %q %#v, want gemini %#v", spec.Path, spec.Args, wantArgs)
	}
}

func TestParseOwnsGeminiStreamEvents(t *testing.T) {
	t.Parallel()

	event := Parse(`{"type":"init","session_id":"session-1"}`)
	if !event.Recognized || event.Continuation != "session-1" {
		t.Fatalf("init event = %#v", event)
	}
	event = Parse(`{"type":"message","role":"assistant","content":"hello","delta":true}`)
	wantText := []providers.TextFragment{{ID: "agent", Delta: "hello"}}
	if !reflect.DeepEqual(event.Text, wantText) {
		t.Fatalf("text = %#v, want %#v", event.Text, wantText)
	}
	event = Parse(`{"type":"tool_use","tool_id":"tool-1","tool_name":"run_shell_command","parameters":{"command":"go test ./..."}}`)
	wantActivity := []providers.Activity{{ID: "gemini:tool-1", Kind: "command", Status: "running", Label: "go test ./...", Detail: `{"command":"go test ./..."}`}}
	if !reflect.DeepEqual(event.Activities, wantActivity) {
		t.Fatalf("activities = %#v, want %#v", event.Activities, wantActivity)
	}
	event = Parse(`{"type":"result","status":"error","error":{"message":"quota exhausted"}}`)
	if event.Err == nil || !strings.Contains(event.Err.Error(), "quota exhausted") {
		t.Fatalf("error = %v, want quota exhausted", event.Err)
	}
}
