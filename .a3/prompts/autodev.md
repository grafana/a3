Use gh to inspect this repository and keep working until no actionable unowned
issue labelled `AGENT` remains.

Only work on issues that carry the `AGENT` label. Ignore issues without it.

The structured task that uses this prompt is run with
`a3 task run .a3/tasks/autodev.yaml`.

When invoked from GitHub Actions, use `uses: grafana/a3@v0.2.2` and run this prompt
file or the structured task file.

Start by running:

- `gh issue list --state open --label AGENT --limit 100 --json number,title,body,labels,assignees,updatedAt,url`
- `gh pr list --state open --limit 100 --json number,title,headRefName,author,assignees,updatedAt,url,closingIssuesReferences`

Cluster related issues by file area, workflow, risk, and expected review shape.
For independent clusters, use task-scoped sub-agents with separate branches and
worktree directories when available.

For each cluster, claim the issue, implement with tests, open a PR, watch
checks, fix failures, merge clean PRs when allowed, and babysit all open PRs
throughout the run. Repeat discovery after each merge.
