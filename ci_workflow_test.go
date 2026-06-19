package a3_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitHubActionsWorkflowRunsGoTestsOnPullRequests(t *testing.T) {
	workflow, err := os.ReadFile(".github/workflows/test.yml")
	if err != nil {
		t.Fatalf("read CI workflow: %v", err)
	}

	content := string(workflow)
	required := []string{
		"name: Tests",
		"pull_request:",
		"actions/setup-go",
		"go test ./...",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("CI workflow missing %q", want)
		}
	}
}

func TestGitHubActionsIssueAgentStreamsProviderLogs(t *testing.T) {
	workflow, err := os.ReadFile(".github/workflows/agent.yml")
	if err != nil {
		t.Fatalf("read agent workflow: %v", err)
	}

	content := string(workflow)
	required := []string{
		"name: grafana/a3 agent",
		"timeout-minutes: 20",
		"provider: claude",
		"install-provider-tools: claude",
		"ANTHROPIC_API_KEY: ${{ secrets.ANTHROPIC_API_KEY }}",
		"output-log-dir: ./.a3-logs",
		"provider-args: |",
		"--claude-permission-mode",
		"acceptEdits",
		"--claude-allowedTools",
		"Bash(gh issue view *)",
		"Bash(gh pr list *)",
		"Bash(go test *)",
		"Bash(tail *)",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("agent workflow missing %q", want)
		}
	}
}

func TestAgentWorkflowExcludesScratchWorktreesFromCommits(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")

	// The agent follows the repo convention of creating scratch git
	// worktrees under .claude/worktrees. git add --all records those nested
	// worktrees as gitlinks (mode 160000) instead of the real file edits,
	// which produced the broken PR #115. Both the change-detection step and
	// the staging step must pathspec-exclude .claude (and keep excluding the
	// agent log directory .a3-logs).
	var statusLine, addLine string
	for _, line := range strings.Split(content, "\n") {
		if strings.Contains(line, "git status --porcelain") {
			statusLine = line
		}
		if strings.Contains(line, "git add --all") {
			addLine = line
		}
	}

	if statusLine == "" {
		t.Fatalf("agent workflow missing git status --porcelain change-detection line")
	}
	if addLine == "" {
		t.Fatalf("agent workflow missing git add --all staging line")
	}

	for _, exclude := range []string{"':!.a3-logs'", "':!.claude'"} {
		if !strings.Contains(statusLine, exclude) {
			t.Fatalf("git status line %q missing exclusion %q", statusLine, exclude)
		}
		if !strings.Contains(addLine, exclude) {
			t.Fatalf("git add line %q missing exclusion %q", addLine, exclude)
		}
	}
}

func TestRootTestsStayFocused(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatalf("glob root tests: %v", err)
	}

	want := []string{
		"ci_workflow_test.go",
		"readme_test.go",
		"task_action_test.go",
	}

	if strings.Join(files, "\n") != strings.Join(want, "\n") {
		t.Fatalf("root tests = %v, want %v", files, want)
	}
}
