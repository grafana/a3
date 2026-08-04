// Test overview:
//
// System under test: YAML task file loading into a3 Request values.
// These tests exercise provider and prompt parsing, output-log defaults, relative prompt files, validation failures, and YAML errors.
// The suite protects task file portability and clear feedback for malformed automation configuration.

package a3

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoadTaskFileBuildsRequest(t *testing.T) {
	t.Parallel()

	taskFile := writeTaskFile(t, `
provider: codex
model: gpt-5.5
sandbox: workspace-write
prompt: |
  Review this repository.
workdir: /tmp/repo
conversation: codex=session-123
output_log_dir: /tmp/a3-task-logs
env:
  ZED: last
  ALPHA: one
`)

	req, err := LoadTaskFileWithDefaults(taskFile, TaskFileDefaults{
		OutputLogDir: "/tmp/fallback-logs",
	})
	if err != nil {
		t.Fatal(err)
	}

	if req.Provider != ProviderCodex {
		t.Fatalf("Provider = %q, want codex", req.Provider)
	}
	if req.Model != "gpt-5.5" || req.Sandbox != SandboxWorkspaceWrite {
		t.Fatalf("Model = %q Sandbox = %q", req.Model, req.Sandbox)
	}
	if req.Prompt != "Review this repository.\n" {
		t.Fatalf("Prompt = %q", req.Prompt)
	}
	if req.Workdir != "/tmp/repo" {
		t.Fatalf("Workdir = %q", req.Workdir)
	}
	if req.ConversationID != "codex=session-123" {
		t.Fatalf("ConversationID = %q", req.ConversationID)
	}
	if req.OutputLogDir != "/tmp/a3-task-logs" {
		t.Fatalf("OutputLogDir = %q", req.OutputLogDir)
	}
	if len(req.ExtraArgs) != 0 {
		t.Fatalf("ExtraArgs = %#v, want empty", req.ExtraArgs)
	}
	if want := []string{"ALPHA=one", "ZED=last"}; !reflect.DeepEqual(req.Env, want) {
		t.Fatalf("Env = %#v, want %#v", req.Env, want)
	}
}

func TestLoadTaskFileParsesO11yWrap(t *testing.T) {
	t.Parallel()

	on, err := LoadTaskFile(writeTaskFile(t, "provider: claude\nprompt: hello\no11y: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !on.O11y.Enabled {
		t.Fatal("O11y.Enabled = false with o11y: true, want true")
	}

	off, err := LoadTaskFile(writeTaskFile(t, "provider: claude\nprompt: hello\n"))
	if err != nil {
		t.Fatal(err)
	}
	if off.O11y.Enabled {
		t.Fatal("O11y.Enabled = true without o11y field, want false")
	}
}

func TestLoadTaskFileParsesO11yConfig(t *testing.T) {
	t.Parallel()

	req, err := LoadTaskFile(writeTaskFile(t, "provider: claude\nprompt: hello\no11y: true\no11y_backend: grafana_agent\no11y_tags:\n  - project=hackathon\n  - team=ai\n"))
	if err != nil {
		t.Fatal(err)
	}
	if req.O11y.Backend != O11yGrafanaAgent {
		t.Fatalf("O11y.Backend = %q, want %q", req.O11y.Backend, O11yGrafanaAgent)
	}
	want := []string{"project=hackathon", "team=ai"}
	if !reflect.DeepEqual(req.O11y.Tags, want) {
		t.Fatalf("O11y.Tags = %#v, want %#v", req.O11y.Tags, want)
	}
}

func TestLoadTaskFileUsesDefaultOutputLogDir(t *testing.T) {
	t.Parallel()

	taskFile := writeTaskFile(t, `
provider: testecho
prompt: hello
`)

	req, err := LoadTaskFileWithDefaults(taskFile, TaskFileDefaults{
		OutputLogDir: "/tmp/a3-default-logs",
	})
	if err != nil {
		t.Fatal(err)
	}
	if req.OutputLogDir != "/tmp/a3-default-logs" {
		t.Fatalf("OutputLogDir = %q, want default", req.OutputLogDir)
	}
}

func TestLoadTaskFileReadsPromptFileRelativeToTaskFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	promptPath := filepath.Join(dir, "prompts", "review.txt")
	if err := os.MkdirAll(filepath.Dir(promptPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(promptPath, []byte("Review from a prompt file.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	taskFile := filepath.Join(dir, "task.yaml")
	if err := os.WriteFile(taskFile, []byte("provider: codex\nprompt_file: prompts/review.txt\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	req, err := LoadTaskFile(taskFile)
	if err != nil {
		t.Fatal(err)
	}
	if req.Prompt != "Review from a prompt file.\n" {
		t.Fatalf("Prompt = %q", req.Prompt)
	}
}

func TestLoadTaskFileRequiresProviderAndPrompt(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "provider", body: "prompt: hello\n", want: "provider is required"},
		{name: "prompt", body: "provider: codex\n", want: "prompt or prompt_file is required"},
		{name: "both prompt sources", body: "provider: codex\nprompt: hello\nprompt_file: prompt.txt\n", want: "prompt and prompt_file are mutually exclusive"},
		{name: "stdin prompt file", body: "provider: codex\nprompt_file: \"-\"\n", want: "prompt_file - is not supported in task files"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := LoadTaskFile(writeTaskFile(t, tt.body))
			if err == nil {
				t.Fatal("err = nil, want validation error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %q, want %q", err, tt.want)
			}
		})
	}
}

func TestLoadTaskFileReportsInvalidYAML(t *testing.T) {
	t.Parallel()

	_, err := LoadTaskFile(writeTaskFile(t, "provider: [\n"))
	if err == nil {
		t.Fatal("err = nil, want invalid YAML error")
	}
	if !strings.Contains(err.Error(), "parse task file") {
		t.Fatalf("err = %q, want parse task file", err)
	}
}

func writeTaskFile(t *testing.T, body string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "task.yaml")
	if err := os.WriteFile(path, []byte(strings.TrimPrefix(body, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
