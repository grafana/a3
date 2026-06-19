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
