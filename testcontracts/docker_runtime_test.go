package a3_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDockerRuntimeBuildsA3BinariesIntoNodeRuntime(t *testing.T) {
	dockerfile := readFile(t, "Dockerfile")

	required := []string{
		"FROM golang:1.24",
		"AS build",
		"go build -o /out/a3 ./cmd/a3",
		"go build -o /out/a3-testecho ./cmd/a3-testecho",
		"FROM node:20",
		"AS runtime",
		"COPY --from=build /out/a3 /usr/local/bin/a3",
		"COPY --from=build /out/a3-testecho /usr/local/bin/a3-testecho",
		"WORKDIR /workspace",
	}

	for _, want := range required {
		if !strings.Contains(dockerfile, want) {
			t.Fatalf("Dockerfile missing runtime build detail %q", want)
		}
	}
}

func TestDockerRuntimeInstallsExpectedToolsAndProviderCLIs(t *testing.T) {
	dockerfile := readFile(t, "Dockerfile")

	required := []string{
		"apt-get install -y --no-install-recommends",
		"bash",
		"ca-certificates",
		"curl",
		"gh",
		"git",
		"jq",
		"openssh-client",
		"npm install --global",
		"@anthropic-ai/claude-code",
		"@openai/codex",
		"@google/gemini-cli",
		"@qwen-code/qwen-code",
		"opencode-ai",
	}

	for _, want := range required {
		if !strings.Contains(dockerfile, want) {
			t.Fatalf("Dockerfile missing runtime dependency %q", want)
		}
	}

	forbidden := []string{
		"OPENAI_API_KEY",
		"ANTHROPIC_API_KEY",
		"GEMINI_API_KEY",
		"QWEN_API_KEY",
	}
	for _, value := range forbidden {
		if strings.Contains(dockerfile, value) {
			t.Fatalf("Dockerfile should not bake auth value %q into the image", value)
		}
	}
}

func TestDockerIgnoreKeepsBuildContextFocused(t *testing.T) {
	ignore := readFile(t, ".dockerignore")

	required := []string{
		".git",
		".github",
		"docs/_site",
		"coverage",
		"*.test",
	}

	for _, want := range required {
		if !strings.Contains(ignore, want) {
			t.Fatalf(".dockerignore missing %q", want)
		}
	}
}

func TestDocsExplainDockerRuntimeImage(t *testing.T) {
	files := []string{
		"README.md",
		"docs/index.md",
		"docs/development.md",
	}
	required := []string{
		"Docker runtime",
		"docker build -t a3-agents .",
		"docker run --rm a3-agents a3 --version",
		"claude --version",
		"codex --version",
		"gemini --version",
		"qwen --version",
		"opencode --version",
		"@openai/codex",
		"Provide provider credentials at runtime",
	}

	for _, file := range files {
		content := readFile(t, file)
		for _, want := range required {
			if !containsWords(content, want) {
				t.Fatalf("%s missing Docker runtime documentation %q", file, want)
			}
		}
	}
}

func containsWords(content, want string) bool {
	content = strings.Join(strings.Fields(content), " ")
	want = strings.Join(strings.Fields(want), " ")
	return strings.Contains(content, want)
}

func readFile(t *testing.T, name string) string {
	t.Helper()

	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), ".."))
	data, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}
