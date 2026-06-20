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

func TestAgentWorkflowFetchesAnthropicKeyFromVault(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")

	// Grafana org policy is to source secrets from Vault, not GitHub secrets.
	// The agent workflow fetches the Anthropic key via the shared
	// get-vault-secrets action (SHA-pinned), grants the id-token permission
	// Vault OIDC auth needs, and passes the resolved key straight into the
	// agent step. The Vault fetch must fail loudly when the key is missing, so
	// there is no ignore_missing fallback and no GitHub Actions secret path.
	required := []string{
		// SHA-pinned shared workflow action (get-vault-secrets v2.0.0).
		// v2.0.0 is JSON-output-only and dropped the export_env input, so the
		// key is read from the step output and set on the agent step's env.
		"grafana/shared-workflows/actions/get-vault-secrets@e46fe1e9a2bf9e618bcf8d8d32f3a7381b45c06d",
		// Vault reference: secret "anthropic-api-key", field "ANTHROPIC_API_KEY"
		// at repo path /ci/repo/grafana/a3/anthropic-api-key. The secret name
		// matches its field, per Grafana's secret-storage best practices.
		"ANTHROPIC_API_KEY=anthropic-api-key:ANTHROPIC_API_KEY",
		// The Anthropic key is provisioned in the dev Vault instance.
		"vault_instance: dev",
		// OIDC token permission required for Vault auth.
		"id-token: write",
		// The resolved Vault secret is passed straight into the agent step env.
		"ANTHROPIC_API_KEY: ${{ fromJSON(steps.get-secrets.outputs.secrets).ANTHROPIC_API_KEY }}",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("agent workflow missing %q", want)
		}
	}

	// Vault is the only source now. The ignore_missing fallback and the GitHub
	// Actions secret path are what masked the missing Vault path as an
	// intermittent auth failure, so they must be gone.
	forbidden := []string{
		"ignore_missing",
		"secrets.ANTHROPIC_API_KEY",
		"ACTIONS_ANTHROPIC_API_KEY",
		"VAULT_ANTHROPIC_API_KEY",
		"Resolve Anthropic API key",
		"vault_instance: ops",
	}
	for _, banned := range forbidden {
		if strings.Contains(content, banned) {
			t.Fatalf("agent workflow must not contain GitHub Actions fallback %q", banned)
		}
	}
}

func TestAgentWorkflowLabelsOpenedPullRequest(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")

	// PRs opened by the agent should carry the same AGENT label as the
	// originating issue, so the approval-driven merge workflow can recognise
	// them. The label already exists in the repo, so attaching it on create
	// is safe.
	if !strings.Contains(content, "--label AGENT") {
		t.Fatalf("agent workflow must attach the AGENT label when opening the PR (--label AGENT)")
	}

	// The label must be applied as part of the gh pr create invocation.
	var sawCreate, sawLabel bool
	for _, line := range strings.Split(content, "\n") {
		if strings.Contains(line, "gh pr create") {
			sawCreate = true
		}
		if strings.Contains(line, "--label AGENT") {
			sawLabel = true
		}
	}
	if !sawCreate {
		t.Fatalf("agent workflow missing gh pr create invocation")
	}
	if !sawLabel {
		t.Fatalf("agent workflow missing --label AGENT")
	}
}

func TestAgentWorkflowUsesReviewOrientedPullRequestBody(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")

	required := []string{
		// The agent should prepare the PR body while it still has semantic
		// context about the files it changed and why.
		".a3-logs/pr-body.md",
		"## Summary",
		"## Review starting points",
		"## Double-check",
		"blob/${{ env.BRANCH_NAME }}",
		// The workflow should consume that generated body after committing,
		// and keep a useful fallback for older or incomplete agent runs.
		"PR_BODY_FILE=\".a3-logs/pr-body.md\"",
		"if [ -s \"$PR_BODY_FILE\" ]; then",
		"cat \"$PR_BODY_FILE\"",
		"git show --name-only --format= HEAD",
		"Confirm the generated diff matches the issue request before merging.",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("agent workflow missing PR body detail %q", want)
		}
	}

	if strings.Contains(content, "Please review carefully before merging.") {
		t.Fatalf("agent workflow still uses the old generic PR body")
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
		"agent_pr_merge_workflow_test.go",
		"ci_workflow_test.go",
		"groom_skill_test.go",
		"hatch_rules_test.go",
		"readme_test.go",
		"task_action_test.go",
	}

	if strings.Join(files, "\n") != strings.Join(want, "\n") {
		t.Fatalf("root tests = %v, want %v", files, want)
	}
}
