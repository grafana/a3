package exp_a3_test

import (
	"os"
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

func TestMainBranchProtectionDocumentation(t *testing.T) {
	doc, err := os.ReadFile("docs/branch-protection.md")
	if err != nil {
		t.Fatalf("read branch protection docs: %v", err)
	}

	content := string(doc)
	required := []string{
		"`main`",
		"`Go tests`",
		"pull request",
		"Direct pushes",
		"Force pushes and branch deletion are disabled",
	}

	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("branch protection docs missing %q", want)
		}
	}
}
