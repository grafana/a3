package a3_test

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestAgentPRMergeWorkflowMergesApprovedAgentPRs asserts the workflow that
// babysits AGENT pull requests once they are approved: it triggers on approved
// reviews, only acts on PRs carrying the AGENT label, uses least-privilege
// permissions, and merges the PR after required checks pass.
func TestAgentPRMergeWorkflowMergesApprovedAgentPRs(t *testing.T) {
	content := readFile(t, ".github/workflows/agent-pr-merge.yml")

	// YAML 1.1 parses the bare key `on` as the boolean true, so decode into a
	// map keyed by `any` to read whichever form the parser produced.
	var workflow map[any]any
	if err := yaml.Unmarshal([]byte(content), &workflow); err != nil {
		t.Fatalf("parse agent-pr-merge workflow: %v", err)
	}

	// Trigger on submitted pull request reviews so approvals fire the workflow.
	on, ok := workflow["on"].(map[string]any)
	if !ok {
		on, ok = workflow[true].(map[string]any)
	}
	if !ok {
		t.Fatalf("workflow missing on: trigger map")
	}
	review, ok := on["pull_request_review"].(map[string]any)
	if !ok {
		t.Fatalf("workflow must trigger on pull_request_review")
	}
	types, ok := review["types"].([]any)
	if !ok {
		t.Fatalf("pull_request_review missing types list")
	}
	var sawSubmitted bool
	for _, typ := range types {
		if typ == "submitted" {
			sawSubmitted = true
		}
	}
	if !sawSubmitted {
		t.Fatalf("pull_request_review types = %v, want submitted", types)
	}

	required := []string{
		// Only act on approved reviews.
		"github.event.review.state == 'approved'",
		// Only act on PRs that carry the AGENT label. The label list is read
		// from the event payload, not from an untrusted run: interpolation.
		"github.event.pull_request.labels",
		"AGENT",
		// The PR is merged once checks pass.
		"gh pr merge",
		"--auto",
		"--squash",
		// Untrusted values are passed through env vars, never inlined.
		"GH_TOKEN: ${{ github.token }}",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("agent-pr-merge workflow missing %q", want)
		}
	}

	// Least-privilege permissions: write contents + pull-requests to merge,
	// read checks to observe required status, and nothing else.
	perms, ok := workflow["permissions"].(map[string]any)
	if !ok {
		t.Fatalf("workflow missing permissions map")
	}
	wantPerms := map[string]string{
		"contents":      "write",
		"pull-requests": "write",
		"checks":        "read",
	}
	for key, want := range wantPerms {
		if got := perms[key]; got != want {
			t.Fatalf("permissions[%q] = %v, want %q", key, got, want)
		}
	}
	for key := range perms {
		if _, ok := wantPerms[key]; !ok {
			t.Fatalf("permissions has unexpected key %q (least privilege)", key)
		}
	}
}
