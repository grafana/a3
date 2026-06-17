package a3_test

import (
	"os"
	"strings"
	"testing"

	"github.com/grafana/a3/pkg/a3"
	"gopkg.in/yaml.v3"
)

func TestActionMetadataRunsTaskFile(t *testing.T) {
	content := readFile(t, "action.yml")
	var metadata map[string]any
	if err := yaml.Unmarshal([]byte(content), &metadata); err != nil {
		t.Fatalf("parse action.yml: %v", err)
	}
	inputs, ok := metadata["inputs"].(map[string]any)
	if !ok {
		t.Fatalf("action.yml missing inputs map")
	}
	for _, input := range []string{"task-file", "a3-version", "output-log-dir"} {
		if _, ok := inputs[input]; !ok {
			t.Fatalf("action.yml missing input %q", input)
		}
	}
	installProviderTools, ok := inputs["install-provider-tools"].(map[string]any)
	if !ok {
		t.Fatalf("action.yml missing input %q", "install-provider-tools")
	}
	if installProviderTools["default"] != "" {
		t.Fatalf("install-provider-tools default = %v, want empty string", installProviderTools["default"])
	}
	runs, ok := metadata["runs"].(map[string]any)
	if !ok {
		t.Fatalf("action.yml missing runs map")
	}
	if runs["using"] != "composite" {
		t.Fatalf("runs.using = %v, want composite", runs["using"])
	}

	required := []string{
		"name: Agentic task (via grafana/a3)",
		"description: Run a grafana/a3 YAML task file",
		"task-file:",
		"a3-version:",
		"output-log-dir:",
		"install-provider-tools:",
		"using: composite",
		"actions/setup-go",
		"actions/setup-node",
		"go install \"github.com/grafana/a3/cmd/a3@${A3_VERSION}\"",
		"Install provider CLI tools",
		"npm install --global @anthropic-ai/claude-code",
		"npm install --global @openai/codex",
		"npm install --global @google/gemini-cli",
		"npm install --global @qwen-code/qwen-code",
		"npm install --global opencode-ai",
		"task-file input is required",
		"a3 task run",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("action.yml missing %q", want)
		}
	}
}

func TestTaskRunnerDocsShowCLIActionAndAutodevExamples(t *testing.T) {
	files := []string{
		"README.md",
		"docs/index.md",
		"docs/task-actions.md",
	}
	required := []string{
		"a3 task run .a3/tasks/autodev.yaml",
		".a3/tasks/autodev.yaml",
		"uses: grafana/a3@v1",
		"gh issue list",
		"gh pr list",
		"sub-agents",
		"babysit",
	}

	for _, file := range files {
		content := readFile(t, file)
		for _, want := range required {
			if !strings.Contains(content, want) {
				t.Fatalf("%s missing %q", file, want)
			}
		}
	}
}

func TestTaskRunnerDocsDocumentPromptFiles(t *testing.T) {
	content := readFile(t, "docs/task-actions.md")
	required := []string{
		"prompt_file: prompts/autodev.md",
		"relative to the task file",
		"`prompt_file: -` is not",
		"`a3 ask --prompt-file -`",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("docs/task-actions.md missing %q", want)
		}
	}
}

func TestTaskRunnerDocsDocumentActionProviderToolsAndLinks(t *testing.T) {
	content := readFile(t, "docs/task-actions.md")
	required := []string{
		"Agentic task (via grafana/a3)",
		"grafana/a3",
		"install-provider-tools: codex",
		"install-provider-tools: all",
		"Claude Code",
		"Codex CLI",
		"Gemini CLI",
		"Qwen Code",
		"opencode",
		"Provider authentication, API keys, secrets, and workflow permissions",
		"https://fuzzy-carnival-p3vw26j.pages.github.io/",
		"https://github.com/grafana/a3",
		"https://developers.openai.com/codex/cli",
		"https://docs.anthropic.com/en/docs/claude-code",
		"https://developers.google.com/gemini-code-assist/docs/gemini-cli",
		"https://github.com/QwenLM/qwen-code",
		"https://opencode.ai/docs",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("docs/task-actions.md missing %q", want)
		}
	}
}

func TestAutodevExampleTaskDocumentsGitHubIssueWorkflow(t *testing.T) {
	content := readFile(t, ".a3/tasks/autodev.yaml")
	req, err := a3.LoadTaskFile(".a3/tasks/autodev.yaml")
	if err != nil {
		t.Fatalf("load autodev example task: %v", err)
	}
	if req.Provider != a3.ProviderCodex {
		t.Fatalf("Provider = %q, want codex", req.Provider)
	}

	required := []string{
		"provider: codex",
		"gh issue list",
		"gh pr list",
		"cluster",
		"sub-agents",
		"worktree",
		"merge",
		"babysit",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("autodev example task missing %q", want)
		}
	}
}

func TestTaskRunnerDocsStayFocused(t *testing.T) {
	files, err := os.ReadDir("docs")
	if err != nil {
		t.Fatalf("read docs: %v", err)
	}

	found := map[string]bool{}
	for _, file := range files {
		if strings.HasSuffix(file.Name(), ".md") {
			found[file.Name()] = true
		}
	}

	for _, want := range []string{"index.md", "api-lifecycle.md", "development.md", "task-actions.md"} {
		if !found[want] {
			t.Fatalf("docs missing %s", want)
		}
	}
}
