package a3_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

func TestDockerRuntimeBuildsA3BinariesIntoNodeRuntime(t *testing.T) {
	dockerfile := readFile(t, "Dockerfile")

	if err := dockerRuntimeBuildContract(dockerfile); err != nil {
		t.Fatal(err)
	}
}

func TestDockerRuntimeBuildContractAllowsBaseImageVersionUpdates(t *testing.T) {
	tests := []struct {
		name       string
		dockerfile string
		wantErr    string
	}{
		{
			name: "current base images",
			dockerfile: `FROM golang:1.24-bookworm AS build
RUN go build -o /out/a3 ./cmd/a3
RUN go build -o /out/a3-testecho ./cmd/a3-testecho
FROM node:20-bookworm-slim AS runtime
COPY --from=build /out/a3 /usr/local/bin/a3
COPY --from=build /out/a3-testecho /usr/local/bin/a3-testecho
WORKDIR /workspace
CMD ["a3", "--help"]`,
		},
		{
			name: "renovate go base image",
			dockerfile: `FROM golang:1.26-bookworm AS build
RUN go build -o /out/a3 ./cmd/a3
RUN go build -o /out/a3-testecho ./cmd/a3-testecho
FROM node:20-bookworm-slim AS runtime
COPY --from=build /out/a3 /usr/local/bin/a3
COPY --from=build /out/a3-testecho /usr/local/bin/a3-testecho
WORKDIR /workspace
CMD ["a3", "--help"]`,
		},
		{
			name: "renovate node base image",
			dockerfile: `FROM golang:1.24-bookworm AS build
RUN go build -o /out/a3 ./cmd/a3
RUN go build -o /out/a3-testecho ./cmd/a3-testecho
FROM node:24-bookworm-slim AS runtime
COPY --from=build /out/a3 /usr/local/bin/a3
COPY --from=build /out/a3-testecho /usr/local/bin/a3-testecho
WORKDIR /workspace
CMD ["a3", "--help"]`,
		},
		{
			name: "missing go image",
			dockerfile: `FROM alpine:3 AS build
RUN go build -o /out/a3 ./cmd/a3
RUN go build -o /out/a3-testecho ./cmd/a3-testecho
FROM node:20-bookworm-slim AS runtime
COPY --from=build /out/a3 /usr/local/bin/a3
COPY --from=build /out/a3-testecho /usr/local/bin/a3-testecho
WORKDIR /workspace
CMD ["a3", "--help"]`,
			wantErr: `Dockerfile missing FROM golang:<tag> AS build`,
		},
		{
			name: "missing build alias",
			dockerfile: `FROM golang:1.24-bookworm
RUN go build -o /out/a3 ./cmd/a3
RUN go build -o /out/a3-testecho ./cmd/a3-testecho
FROM node:20-bookworm-slim AS runtime
COPY --from=build /out/a3 /usr/local/bin/a3
COPY --from=build /out/a3-testecho /usr/local/bin/a3-testecho
WORKDIR /workspace
CMD ["a3", "--help"]`,
			wantErr: `Dockerfile missing FROM golang:<tag> AS build`,
		},
		{
			name: "missing node image",
			dockerfile: `FROM golang:1.24-bookworm AS build
RUN go build -o /out/a3 ./cmd/a3
RUN go build -o /out/a3-testecho ./cmd/a3-testecho
FROM alpine:3 AS runtime
COPY --from=build /out/a3 /usr/local/bin/a3
COPY --from=build /out/a3-testecho /usr/local/bin/a3-testecho
WORKDIR /workspace
CMD ["a3", "--help"]`,
			wantErr: `Dockerfile missing FROM node:<tag> AS runtime`,
		},
		{
			name: "missing runtime alias",
			dockerfile: `FROM golang:1.24-bookworm AS build
RUN go build -o /out/a3 ./cmd/a3
RUN go build -o /out/a3-testecho ./cmd/a3-testecho
FROM node:20-bookworm-slim
COPY --from=build /out/a3 /usr/local/bin/a3
COPY --from=build /out/a3-testecho /usr/local/bin/a3-testecho
WORKDIR /workspace
CMD ["a3", "--help"]`,
			wantErr: `Dockerfile missing FROM node:<tag> AS runtime`,
		},
		{
			name: "missing runtime copy",
			dockerfile: `FROM golang:1.24-bookworm AS build
RUN go build -o /out/a3 ./cmd/a3
RUN go build -o /out/a3-testecho ./cmd/a3-testecho
FROM node:20-bookworm-slim AS runtime
COPY --from=build /out/a3-testecho /usr/local/bin/a3-testecho
WORKDIR /workspace
CMD ["a3", "--help"]`,
			wantErr: `Dockerfile missing runtime build detail "COPY --from=build /out/a3 /usr/local/bin/a3"`,
		},
		{
			name: "missing runtime command",
			dockerfile: `FROM golang:1.24-bookworm AS build
RUN go build -o /out/a3 ./cmd/a3
RUN go build -o /out/a3-testecho ./cmd/a3-testecho
FROM node:20-bookworm-slim AS runtime
COPY --from=build /out/a3 /usr/local/bin/a3
COPY --from=build /out/a3-testecho /usr/local/bin/a3-testecho
WORKDIR /workspace`,
			wantErr: `Dockerfile missing runtime build detail "CMD [\"a3\", \"--help\"]"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := dockerRuntimeBuildContract(tt.dockerfile)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("dockerRuntimeBuildContract returned error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("dockerRuntimeBuildContract returned nil error, want %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("dockerRuntimeBuildContract error %q, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func dockerRuntimeBuildContract(dockerfile string) error {
	requiredStages := []struct {
		image string
		alias string
	}{
		{image: "golang", alias: "build"},
		{image: "node", alias: "runtime"},
	}
	for _, stage := range requiredStages {
		if !hasDockerStage(dockerfile, stage.image, stage.alias) {
			return fmt.Errorf("Dockerfile missing FROM %s:<tag> AS %s", stage.image, stage.alias)
		}
	}

	required := []string{
		"go build -o /out/a3 ./cmd/a3",
		"go build -o /out/a3-testecho ./cmd/a3-testecho",
		"COPY --from=build /out/a3 /usr/local/bin/a3",
		"COPY --from=build /out/a3-testecho /usr/local/bin/a3-testecho",
		"WORKDIR /workspace",
		`CMD ["a3", "--help"]`,
	}

	for _, want := range required {
		if !strings.Contains(dockerfile, want) {
			return fmt.Errorf("Dockerfile missing runtime build detail %q", want)
		}
	}

	return nil
}

func hasDockerStage(dockerfile, image, alias string) bool {
	pattern := fmt.Sprintf(`(?im)^\s*FROM\s+%s:[^\s]+\s+AS\s+%s\s*$`, regexp.QuoteMeta(image), regexp.QuoteMeta(alias))
	return regexp.MustCompile(pattern).MatchString(dockerfile)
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
