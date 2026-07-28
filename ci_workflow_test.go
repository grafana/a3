// Test overview:
//
// System under test: the repository GitHub Actions workflows that run tests and operate the issue agent.
// These tests exercise CI triggers, Vault-backed provider auth, AGENT label filtering, issue comments, and PR babysitting scripts.
// The suite protects the automation contract that turns labeled issues into traceable, reviewable pull requests.

package a3_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestRenovateIgnoresRetiredSigilModule(t *testing.T) {
	data, err := os.ReadFile("renovate.json")
	if err != nil {
		t.Fatalf("read Renovate config: %v", err)
	}

	var config struct {
		IgnoreDeps []string `json:"ignoreDeps"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatalf("parse Renovate config: %v", err)
	}

	const module = "github.com/grafana/sigil/sdks/go"
	if !slices.Contains(config.IgnoreDeps, module) {
		t.Fatalf("Renovate ignoreDeps missing retired module %q", module)
	}
}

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

func TestGitHubActionsWorkflowRunsA3SigilTaggedPackageTestsWhenPrivateDependencyIsAvailable(t *testing.T) {
	content := readFile(t, ".github/workflows/test.yml")

	if strings.Contains(content, "GOFLAGS") {
		t.Fatalf("CI workflow must use an explicit tagged test command, not GOFLAGS")
	}

	var workflow map[any]any
	if err := yaml.Unmarshal([]byte(content), &workflow); err != nil {
		t.Fatalf("parse CI workflow: %v", err)
	}

	jobs, ok := yamlMap(workflow["jobs"])
	if !ok {
		t.Fatalf("CI workflow missing jobs map")
	}
	job, ok := yamlMap(jobs["go-test"])
	if !ok {
		t.Fatalf("CI workflow missing go-test job")
	}
	steps, ok := job["steps"].([]any)
	if !ok {
		t.Fatalf("CI workflow go-test job missing steps list")
	}

	const untaggedCommand = "go test ./..."
	var sawUntagged bool
	for _, rawStep := range steps {
		step, ok := yamlMap(rawStep)
		if !ok {
			t.Fatalf("CI workflow go-test job has non-map step %T", rawStep)
		}
		run, ok := step["run"].(string)
		if !ok {
			continue
		}

		switch strings.TrimSpace(run) {
		case untaggedCommand:
			sawUntagged = true
		}
	}

	if !sawUntagged {
		t.Fatalf("CI workflow missing normal untagged test command %q", untaggedCommand)
	}

	script := workflowStepRunScript(t, content, "go-test", "Run a3sigil tagged tests")
	required := []string{
		"GH_TOKEN: ${{ github.token }}",
		"SIGIL_REPOSITORY: github.com/grafana/sigil",
		"git ls-remote \"https://x-access-token:${GH_TOKEN}@${SIGIL_REPOSITORY}\"",
		"::notice::Skipping a3sigil tagged tests because ${SIGIL_REPOSITORY} is not readable with this workflow token.",
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=\"url.https://x-access-token:${GH_TOKEN}@github.com/grafana/sigil.insteadOf\"",
		"GIT_CONFIG_VALUE_0=\"https://github.com/grafana/sigil\"",
		"GOPRIVATE=\"${SIGIL_REPOSITORY}/*\"",
		"go test -tags a3sigil ./pkg/a3sigil",
	}
	for _, want := range required {
		if !strings.Contains(content, want) && !strings.Contains(script, want) {
			t.Fatalf("CI workflow missing a3sigil tagged-test detail %q", want)
		}
	}

	cmd := exec.Command("bash", "-n")
	cmd.Stdin = strings.NewReader(script)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("a3sigil tagged-test script has invalid shell syntax: %v\n%s", err, output)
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
		// SHA-pinned shared workflow action. This commit keeps the Grafana
		// get-vault-secrets wrapper while pulling in hashicorp/vault-action v4,
		// which avoids the Node 20 deprecation warning from v3.4.0.
		"grafana/shared-workflows/actions/get-vault-secrets@753db0190710a686e3e5cf11175c50b175fb8661",
		// Vault reference: secret "anthropic-api-key", field "ANTHROPIC_API_KEY"
		// at repo path /ci/repo/grafana/a3/anthropic-api-key. The secret name
		// matches its field, per Grafana's secret-storage best practices.
		"ANTHROPIC_API_KEY=anthropic-api-key:ANTHROPIC_API_KEY",
		// The Anthropic key is provisioned in the dev Vault instance.
		"vault_instance: dev",
		// OIDC token permission required for Vault auth.
		"id-token: write",
		// The resolved Vault secret is parsed only after the issue filter has
		// decided to run. This avoids fromJSON('') failures for skipped opened
		// events that do not carry the AGENT label.
		"Export Anthropic API key",
		"VAULT_SECRETS_JSON: ${{ steps.get-secrets.outputs.secrets }}",
		"jq -r '.ANTHROPIC_API_KEY // empty'",
		"::add-mask::%s",
		"ANTHROPIC_API_KEY<<__A3_ANTHROPIC_API_KEY__",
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
		"grafana/shared-workflows/actions/get-vault-secrets@e46fe1e9a2bf9e618bcf8d8d32f3a7381b45c06d",
		"ignore_missing",
		"secrets.ANTHROPIC_API_KEY",
		"ACTIONS_ANTHROPIC_API_KEY",
		"VAULT_ANTHROPIC_API_KEY",
		"Resolve Anthropic API key",
		"fromJSON(steps.get-secrets.outputs.secrets)",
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
	// originating issue, so follow-up PR comments and status workflows can
	// recognise them. The label already exists in the repo, so attaching it on
	// create is safe.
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

func TestAgentWorkflowsNeverMergePullRequests(t *testing.T) {
	files := []string{
		".github/workflows/agent.yml",
		".github/workflows/agent-pr-merge.yml",
	}
	for _, file := range files {
		content := readFile(t, file)
		forbidden := []string{
			"gh pr merge",
			"--auto",
			"--squash",
			"auto-merge",
			"Auto-merge",
		}
		for _, banned := range forbidden {
			if strings.Contains(content, banned) {
				t.Fatalf("%s must not contain merge behavior %q", file, banned)
			}
		}
	}
}

func TestAgentWorkflowFiltersConfigurableIssueLabel(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")

	required := []string{
		"types: [opened, reopened, labeled]",
		"AGENT_ISSUE_LABEL: AGENT",
		"AGENT_TITLE_MARKER: by <a3:claude>",
		"Decide whether issue should run agent",
		"steps.issue-filter.outputs.should_run == 'true'",
		"AGENT_ISSUE_LABEL is empty; running for every issue.",
		"github.event.issue.labels.*.name",
		"if [ -n \"$AGENT_ISSUE_LABEL\" ] && [ \"$EVENT_ACTION\" != \"labeled\" ]; then",
		"Waiting for the labeled event to avoid duplicate issue runs.",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("agent workflow missing configurable label detail %q", want)
		}
	}

	if strings.Contains(content, "if: github.event.label.name == 'AGENT'") {
		t.Fatalf("agent workflow still hard-codes AGENT in the job condition")
	}

	forbidden := []string{
		"progress_issue_title=",
		"legacy_progress_issue_title=",
		"Skipping generated progress issue",
		"\"a3 agent update\"*",
	}
	for _, banned := range forbidden {
		if strings.Contains(content, banned) {
			t.Fatalf("agent workflow still filters generated progress issues with %q", banned)
		}
	}
}

func TestAgentWorkflowTracksOptionalWorkingLabel(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")

	required := []string{
		"AGENT_WORKING_LABEL: working...",
		"Add working issue label",
		"Remove working issue label",
		"--add-label \"$AGENT_WORKING_LABEL\"",
		"--remove-label \"$AGENT_WORKING_LABEL\"",
		"Working label ${AGENT_WORKING_LABEL} is unavailable; continuing.",
		"steps.issue-filter.outputs.should_run == 'true' && steps.issue-filter.outputs.run_mode == 'issue'",
		"steps.issue-filter.outputs.run_mode == 'issue' && steps.pull-request.outputs.pr_url != ''",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("agent workflow missing optional working label detail %q", want)
		}
	}

	forbidden := []string{
		"AGENT_THINKING_LABEL",
		"thinking...",
		"Add thinking issue label",
		"Remove thinking issue label",
		"Thinking label",
	}
	for _, banned := range forbidden {
		if strings.Contains(content, banned) {
			t.Fatalf("agent workflow still uses old thinking label detail %q", banned)
		}
	}

	addIndex := workflowStepIndex(t, content, "agent", "Add working issue label")
	agentIndex := workflowStepIndex(t, content, "agent", "Run a3 coding agent")
	prIndex := workflowStepIndex(t, content, "agent", "Commit, push branch, and open pull request")
	removeIndex := workflowStepIndex(t, content, "agent", "Remove working issue label")
	checkIndex := workflowStepIndex(t, content, "agent", "Publish agent PR Go tests check")
	if !(addIndex < agentIndex && agentIndex < prIndex && prIndex < removeIndex && removeIndex < checkIndex) {
		t.Fatalf("working label step order = add:%d agent:%d remove:%d pr:%d check:%d", addIndex, agentIndex, removeIndex, prIndex, checkIndex)
	}
}

func TestAgentWorkflowTracksIssueReactionsWithoutMaintainedProgressIssue(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")

	required := []string{
		"Add initial issue reaction",
		"content=eyes",
		"content=+1",
		"content=-1",
		"RUN_STARTED_AT",
		"RUN_STARTED_SECONDS",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("agent workflow missing issue reaction/timing detail %q", want)
		}
	}

	forbidden := []string{
		"Open progress issue",
		"Prepare progress issue helper",
		"PROGRESS_ISSUE_NUMBER",
		"a3-progress.sh",
		"progress_title=",
		"find_progress_issue",
		"write_progress_item()",
		"update_progress_issue()",
		"start_periodic_progress_updates",
		"stop_periodic_progress_updates",
		"Status issue:",
		"This singleton status issue tracks every active and recent a3 agent work item.",
		"a3-agent-item:",
		"gh issue view \"$PROGRESS_ISSUE_NUMBER\" --json body",
		"Update progress issue",
		"Start periodic progress updates",
		"Stop periodic progress updates",
		"progress_title=\"a3 agent update ($(date",
		"- [ ]",
		"- [x]",
		"- [X]",
		"gh issue close \"$PROGRESS_ISSUE_NUMBER\"",
	}
	for _, banned := range forbidden {
		if strings.Contains(content, banned) {
			t.Fatalf("agent workflow still maintains the progress issue with %q", banned)
		}
	}
}

func TestAgentWorkflowParsesAsYAML(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")

	var workflow map[any]any
	if err := yaml.Unmarshal([]byte(content), &workflow); err != nil {
		t.Fatalf("parse agent workflow: %v", err)
	}
}

func TestAgentWorkflowIssueFilterScriptHasValidShellSyntax(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")
	script := workflowStepRunScript(t, content, "agent", "Decide whether issue should run agent")

	cmd := exec.Command("bash", "-n")
	cmd.Stdin = strings.NewReader(script)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("issue filter script has invalid shell syntax: %v\n%s", err, output)
	}
}

func TestAgentWorkflowHandlesAgentPullRequestComments(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")

	required := []string{
		"issue_comment:",
		"types: [created]",
		"Run agent on labelled issue, labelled PR, or agent PR comment",
		"PR_COMMENT_BODY: ${{ github.event.comment.body }}",
		"PR_COMMENT_URL: ${{ github.event.comment.html_url }}",
		"github.event.issue.pull_request",
		"agent_start_comment_prefix=\"$(printf '`%s claude`' \"$GITHUB_REPOSITORY\")\"",
		"*\"$agent_start_comment_prefix\"*)",
		"Comment is on pull request #${PR_NUMBER}; inspecting whether it is agent-created.",
		"gh pr view \"$PR_NUMBER\" --json number,title,body,url,labels,headRefName,author",
		"any(.name == $label)",
		"Skipping PR comment because the PR is not labelled ${AGENT_ISSUE_LABEL}.",
		"Checkout pull request branch for comment follow-up",
		"git checkout -B \"$BRANCH_NAME\" \"origin/$BRANCH_NAME\"",
		"Commit and push pull request follow-up",
		"Respond to pull request comment",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("agent workflow missing PR-comment detail %q", want)
		}
	}

	script := workflowStepRunScript(t, content, "agent", "Decide whether issue should run agent")
	for _, want := range []string{
		"agent_start_comment_prefix=\"$(printf '`%s claude`' \"$GITHUB_REPOSITORY\")\"",
		"*\"$agent_start_comment_prefix\"*)",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("agent workflow issue-filter script missing generated PR-comment guard %q", want)
		}
	}
}

func TestAgentWorkflowBabysitsAgentPullRequestLabelEvents(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")

	required := []string{
		"pull_request:",
		"types: [labeled]",
		"Run agent on labelled issue, labelled PR, or agent PR comment",
		"PULL_REQUEST_NUMBER: ${{ github.event.pull_request.number }}",
		"PULL_REQUEST_LABELS_JSON: ${{ toJSON(github.event.pull_request.labels.*.name) }}",
		"if [ \"$EVENT_NAME\" = \"pull_request\" ]; then",
		"Pull request #${PR_NUMBER} was labelled ${AGENT_ISSUE_LABEL}; babysitting checks.",
		"Skipping PR label event because label ${EVENT_LABEL_NAME} does not match ${AGENT_ISSUE_LABEL}.",
		"run_mode=pr-label",
		"Select labelled pull request for babysitting",
		"steps.pull-request-label.outputs.pr_url",
		"steps.pull-request-label.outputs.pr_url != ''",
		"steps.pull-request.outputs.pr_url || steps.pull-request-follow-up.outputs.pr_url || steps.pull-request-label.outputs.pr_url",
		"steps.issue-filter.outputs.run_mode != 'pr-label'",
		"Babysit labelled pull request checks",
		"steps.issue-filter.outputs.run_mode == 'pr-label' && steps.pull-request-label.outputs.pr_url != ''",
		"gh pr checks \"$pr_url\" --json bucket,name,workflow,state",
		"select(.workflow != $agentWorkflow)",
		"bucket == \"fail\" or .bucket == \"cancel\"",
		"bucket == \"pending\"",
		"No non-agent PR checks found for ${pr_url}.",
		"All non-agent PR checks passed for ${pr_url}.",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("agent workflow missing PR-label detail %q", want)
		}
	}

	script := workflowStepRunScript(t, content, "agent", "Babysit labelled pull request checks")
	cmd := exec.Command("bash", "-n")
	cmd.Stdin = strings.NewReader(script)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("labelled PR babysitting script has invalid shell syntax: %v\n%s", err, output)
	}
}

func TestAgentWorkflowUsesDirectJobLogLinksInStatusAndFailureComments(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")

	required := []string{
		"actions: read",
		"Resolve run log URL",
		"RUN_LOG_URL",
		"repos/${GITHUB_REPOSITORY}/actions/runs/${GITHUB_RUN_ID}/jobs",
		"select(.name == \\\"Run agent on labelled issue, labelled PR, or agent PR comment\\\")",
		"html_url",
		"printf '%s\\n' \"${RUN_LOG_URL}\"",
		"printf 'Logs: %s\\n' \"${RUN_LOG_URL}\"",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("agent workflow missing direct job log detail %q", want)
		}
	}
}

func TestAgentWorkflowFailureCommentsExplainOutcomeAndLogs(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")

	required := []string{
		"Workflow result:",
		"AGENT_STEP_OUTCOME",
		"CHANGES_STEP_OUTCOME",
		"PULL_REQUEST_STEP_OUTCOME",
		"Recent provider log excerpt:",
		"find .a3-logs",
		"tail -n 80",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("agent workflow missing failure-comment detail %q", want)
		}
	}

	forbidden := []string{
		"The agent failed to complete work for this issue.\\n\\nSee the run logs for details:",
		"If no code changes were produced, the agent may not have been able to implement the request automatically.",
	}
	for _, banned := range forbidden {
		if strings.Contains(content, banned) {
			t.Fatalf("agent workflow still uses vague failure wording %q", banned)
		}
	}
}

func TestAgentWorkflowPutsMarkerFirstInIssueComments(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")

	required := []string{
		"AGENT_MARKER: <a3:claude>",
		"AGENT_COMMENT_MARKER: '[<a3:claude>](https://github.com/grafana/a3)'",
		"\"${AGENT_COMMENT_MARKER}\"",
		"*\"$AGENT_MARKER\"*|*\"$agent_start_comment_prefix\"*)",
		"The agent opened a pull request for this issue: %s",
		"The agent workflow stopped before it could finish this request.",
		"Prepare issue comment helper",
		"upsert_issue_comment()",
		"gh issue comment \"$target_number\" --body-file \"$body_file\"",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("agent workflow missing marker-first comment detail %q", want)
		}
	}

	forbidden := []string{
		"Checks passed after ${duration_seconds}s. ${AGENT_MARKER}",
		"Agent run failed after ${duration_seconds}s. ${AGENT_MARKER}",
	}
	for _, banned := range forbidden {
		if strings.Contains(content, banned) {
			t.Fatalf("agent workflow still appends marker in comment %q", banned)
		}
	}
}

func TestAgentWorkflowLinksAgentMarkerInGitHubComments(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")

	required := []string{
		"AGENT_MARKER: <a3:claude>",
		"AGENT_COMMENT_MARKER: '[<a3:claude>](https://github.com/grafana/a3)'",
		"printf '%s\\n\\n' \"${AGENT_COMMENT_MARKER}\"",
		"\"$AGENT_MARKER\"*|\"$AGENT_COMMENT_MARKER\"*|\"$agent_start_comment_prefix\"*)",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("agent workflow missing linked comment marker detail %q", want)
		}
	}

	forbidden := []string{
		"printf '%s\\n\\n' \"${AGENT_MARKER}\"",
	}
	for _, banned := range forbidden {
		if strings.Contains(content, banned) {
			t.Fatalf("agent workflow still prints unlinked marker in comments %q", banned)
		}
	}
}

func TestAgentWorkflowUpdatesIssueCommentsAtMilestones(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")

	required := []string{
		"upsert_issue_comment()",
		"issues/${target_number}/comments?per_page=100",
		"last_comment_body",
		"issues/comments/${last_comment_id}",
		"gh api -X PATCH",
		"Post initial issue comment",
		"agent_start_comment_prefix=\"$(printf '`%s claude`' \"$GITHUB_REPOSITORY\")\"",
		"\"$agent_start_comment_prefix\"*)",
		"printf '`%s claude` https://github.com/%s/issues/%s\\n' \"$GITHUB_REPOSITORY\" \"$GITHUB_REPOSITORY\" \"$TARGET_NUMBER\"",
		"printf '%s\\n' \"${RUN_LOG_URL}\"",
		"printf 'started at %s\\n\\n' \"${RUN_STARTED_AT}\"",
		"printf \"I'll post more updates soon.\\n\"",
		"upsert_issue_comment \"$TARGET_NUMBER\" \"$RUNNER_TEMP/a3-start-comment.md\"",
		"upsert_issue_comment \"$TARGET_NUMBER\" \"$RUNNER_TEMP/a3-pr-open-comment.md\"",
		"Checks passed for the agent pull request:",
		"upsert_issue_comment \"$TARGET_NUMBER\" \"$RUNNER_TEMP/a3-checks-passed-comment.md\"",
		"upsert_issue_comment \"$TARGET_NUMBER\" \"$RUNNER_TEMP/a3-failure-comment.md\"",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("agent workflow missing issue-comment update detail %q", want)
		}
	}
}

func TestAgentWorkflowUsesByMarkerInGeneratedTitles(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")

	required := []string{
		"AGENT_MARKER: <a3:claude>",
		"AGENT_TITLE_MARKER: by <a3:claude>",
		"pr_title=\"${pr_title} ${AGENT_TITLE_MARKER}\"",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("agent workflow missing title marker detail %q", want)
		}
	}

	for _, line := range strings.Split(content, "\n") {
		switch strings.TrimSpace(line) {
		case "pr_title=\"${pr_title} ${AGENT_MARKER}\"":
			t.Fatalf("agent workflow still uses bare marker in generated title assignment %q", strings.TrimSpace(line))
		}
	}
}

func TestAgentWorkflowBabysitsOpenedPullRequestChecks(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")

	required := []string{
		"checks: write",
		"git fetch origin main",
		"prepare_agent_commit_worktree \"origin/main\" \"$BRANCH_NAME\"",
		"create_github_api_commit",
		"Publish agent PR Go tests check",
		"gh pr checks \"$pr_url\" --watch --fail-fast",
		"Post checks passed issue comment",
		"The agent opened a pull request for this issue:",
		"Checks passed for the agent pull request:",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("agent workflow missing PR babysitting detail %q", want)
		}
	}
}

func TestAgentWorkflowPublishesRequiredGoTestsCheckOnAgentPullRequests(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")

	required := []string{
		"checks: write",
		"Publish agent PR Go tests check",
		"headRefOid",
		"repos/${GITHUB_REPOSITORY}/check-runs",
		"--arg name \"Go tests\"",
		"title: \"Go tests\"",
		"go test ./...",
		"go test -tags a3sigil ./pkg/a3sigil",
		"Skipping a3sigil tagged tests because %s is not readable with this workflow token.",
		"tail -c 60000",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("agent workflow missing required Go tests check detail %q", want)
		}
	}

	script := workflowStepRunScript(t, content, "agent", "Publish agent PR Go tests check")
	cmd := exec.Command("bash", "-n")
	cmd.Stdin = strings.NewReader(script)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("required Go tests check script has invalid shell syntax: %v\n%s", err, output)
	}
}

func TestAgentWorkflowUsesReviewOrientedPullRequestBody(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml") + "\n" + readFile(t, ".a3/prompts/issue-agent.md")

	required := []string{
		// The agent should prepare the PR body while it still has semantic
		// context about the files it changed and why.
		".a3-logs/pr-body.md",
		".a3/prompts/issue-agent.md",
		"Choose section titles that describe this specific change.",
		"Do not use generic headings like",
		"blob/${{ env.BRANCH_NAME }}",
		// The workflow should consume that generated body after committing,
		// and keep a useful fallback for older or incomplete agent runs.
		"PR_BODY_FILE=\".a3-logs/pr-body.md\"",
		"if [ -s \"$PR_BODY_FILE\" ]; then",
		"cat \"$PR_BODY_FILE\"",
		"git show --name-only --format= HEAD",
		"https://github.com/%s/blob/%s/%s",
		"## Issue #${ISSUE_NUMBER}: ${ISSUE_TITLE}",
		"## Files changed for issue #${ISSUE_NUMBER}",
		"## Reviewer checks for issue #${ISSUE_NUMBER}",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("agent workflow missing PR body detail %q", want)
		}
	}

	forbidden := []string{
		"Please review carefully before merging.",
		"## Change story",
		"## Review links",
		"## Risk notes",
		"Code Tour",
		"Code overview",
	}
	for _, banned := range forbidden {
		if strings.Contains(content, banned) {
			t.Fatalf("agent workflow still uses old PR body wording %q", banned)
		}
	}
}

func TestAgentWorkflowCreatesVerifiedCommitsWithGitHubAPI(t *testing.T) {
	content := readFile(t, ".github/workflows/agent.yml")

	required := []string{
		"Prepare GitHub API commit helper",
		"create_github_api_commit()",
		"repos/${GITHUB_REPOSITORY}/git/blobs",
		"repos/${GITHUB_REPOSITORY}/git/trees",
		"repos/${GITHUB_REPOSITORY}/git/commits",
		"repos/${GITHUB_REPOSITORY}/git/refs",
		"repos/${GITHUB_REPOSITORY}/git/refs/heads/${target_branch}",
		"verification_verified",
		"verification_reason",
		"GitHub did not verify API commit",
	}
	for _, want := range required {
		if !strings.Contains(content, want) {
			t.Fatalf("agent workflow missing GitHub API commit detail %q", want)
		}
	}

	for _, stepName := range []string{
		"Prepare GitHub API commit helper",
		"Commit, push branch, and open pull request",
		"Commit and push pull request follow-up",
	} {
		script := workflowStepRunScript(t, content, "agent", stepName)
		cmd := exec.Command("bash", "-n")
		cmd.Stdin = strings.NewReader(script)
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("agent workflow step %q has invalid shell syntax: %v\n%s", stepName, err, output)
		}

		if stepName == "Prepare GitHub API commit helper" {
			continue
		}

		forbidden := []string{
			"git commit",
			"git push",
			"git config user.name",
			"git config user.email",
		}
		for _, banned := range forbidden {
			if strings.Contains(script, banned) {
				t.Fatalf("agent workflow step %q still uses unsigned local commit path %q", stepName, banned)
			}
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

func workflowStepRunScript(t *testing.T, content, jobName, stepName string) string {
	t.Helper()

	steps := workflowJobSteps(t, content, jobName)
	for _, step := range steps {
		if step["name"] != stepName {
			continue
		}
		run, ok := step["run"].(string)
		if !ok {
			t.Fatalf("workflow step %q missing run script", stepName)
		}
		return run
	}

	t.Fatalf("workflow job %q missing step %q", jobName, stepName)
	return ""
}

func workflowStepIndex(t *testing.T, content, jobName, stepName string) int {
	t.Helper()

	steps := workflowJobSteps(t, content, jobName)
	for index, step := range steps {
		if step["name"] == stepName {
			return index
		}
	}

	t.Fatalf("workflow job %q missing step %q", jobName, stepName)
	return -1
}

func workflowJobSteps(t *testing.T, content, jobName string) []map[string]any {
	t.Helper()

	var workflow map[any]any
	if err := yaml.Unmarshal([]byte(content), &workflow); err != nil {
		t.Fatalf("parse workflow: %v", err)
	}

	jobs, ok := yamlMap(workflow["jobs"])
	if !ok {
		t.Fatalf("workflow missing jobs map")
	}
	job, ok := yamlMap(jobs[jobName])
	if !ok {
		t.Fatalf("workflow missing job %q", jobName)
	}
	rawSteps, ok := job["steps"].([]any)
	if !ok {
		t.Fatalf("workflow job %q missing steps list", jobName)
	}

	steps := make([]map[string]any, 0, len(rawSteps))
	for _, rawStep := range rawSteps {
		step, ok := yamlMap(rawStep)
		if !ok {
			t.Fatalf("workflow job %q has non-map step %T", jobName, rawStep)
		}
		steps = append(steps, step)
	}

	return steps
}

func yamlMap(value any) (map[string]any, bool) {
	switch m := value.(type) {
	case map[string]any:
		return m, true
	case map[any]any:
		out := make(map[string]any, len(m))
		for key, value := range m {
			keyString, ok := key.(string)
			if !ok {
				return nil, false
			}
			out[keyString] = value
		}
		return out, true
	default:
		return nil, false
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
		"install_skill_test.go",
		"plans_test.go",
		"readme_test.go",
		"task_action_test.go",
		"test_overview_test.go",
	}

	if strings.Join(files, "\n") != strings.Join(want, "\n") {
		t.Fatalf("root tests = %v, want %v", files, want)
	}
}
