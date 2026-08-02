---
name: autodev
description: Coordinate autonomous GitHub issue pickup by clustering related work, avoiding code conflicts, recovering stalled work, and opening well-linked PRs.
metadata:
  generated: hatch@v1.2.0
  source: .hatch/_skills/autodev/SKILL.md
---

# autodev

Use this skill when asked to autonomously pick up work from the GitHub project
or issue tracker, coordinate several issues, or continue/restart stalled issue
work.

The goal is to move issues to review with minimal branch conflicts and clear
coordination breadcrumbs.

## Ground Rules

- Keep work in subagents when subagent tooling is available. The main autodev
  session should coordinate discovery, clustering, PR babysitting, merging, and
  issue/PR comments; implementation and focused investigation should run in
  task-scoped subagents with their own worktrees.
- Run multiple independent clusters at the same time when their likely file
  sets do not overlap. Prefer parallel worker subagents over serial main-agent
  implementation once there is more than one safe cluster to advance.
- Work from a fresh branch and a task-specific git worktree for each cluster.
- Use Conventional Commits for every commit.
- Prefer small PRs that resolve a coherent issue cluster over one PR per tiny
  issue or one large mixed PR.
- Never overwrite another active contributor's work. Treat assignment, recent
  comments, open PRs, pushed branches, and active local worktrees as signals of
  ownership.
- Leave GitHub comments when starting work and when opening a PR so humans and
  other agents can see the coordination state.

## Discover Work

1. Inspect the repository metadata:

   ```sh
   gh repo view --json nameWithOwner,url
   gh issue list --state open --label AGENT --limit 100 --json number,title,body,labels,assignees,updatedAt,url
   gh pr list --state open --limit 100 --json number,title,headRefName,author,assignees,updatedAt,url,closingIssuesReferences
   git worktree list --porcelain
   git branch --all --format='%(refname:short) %(committerdate:iso8601) %(subject)'
   ```

2. Use the open issues that carry the `AGENT` label as the authoritative work
   queue for this repository.
3. Build a candidate list from open `AGENT`-labelled issues that are
   unassigned, assigned to you, or appear stalled. Only pick up issues that
   carry the `AGENT` label. Treat issues without the `AGENT` label as out of
   scope and do not start work on them. Other labels remain clustering and
   prioritization hints unless the user says otherwise.

## Cluster Issues

Cluster candidate issues before starting implementation. The cluster should
reduce merge conflicts and produce a coherent PR.

Use these signals:

- Same package, directory, command, workflow, or generated output.
- Same user workflow or test surface.
- One issue naturally unblocks or validates another.
- Shared files are expected and desirable.
- Labels indicate the same area, such as `cli`, `docs`, `tests`, `ci`, or
  `provider`.

Avoid grouping issues when:

- They touch unrelated files or ownership boundaries.
- One change is risky and the other is mechanical.
- The cluster would obscure review.
- The likely branch diff would conflict with active local worktrees or open PRs.

Name clusters in plain language, for example `cli-install-docs` or
`provider-lifecycle-tests`.

## Plan Parallel Work

Before claiming implementation clusters, map each candidate cluster to its
likely file set:

- Use issue bodies, labels, existing code paths, recent PRs, and `rg`/`git log`
  searches to estimate touched directories and files.
- Treat generated output and source files as one file set. For example, Hatch
  source under `.hatch/` and generated agent files belong to the same cluster.
- Keep clusters separate when their likely file sets overlap unless they are
  naturally one PR.
- Prefer two to four active worker subagents at a time when there are enough
  independent clusters. Start fewer when the work is risky, repo state is
  noisy, or the review/CI queue would become hard to babysit.

For each active cluster:

- Create a distinct branch and a distinct worktree before handing work to a
  subagent.
- Tell the subagent the exact issue cluster, branch, worktree path, expected
  file ownership, and relevant tests.
- Tell the subagent that other agents may be working in nearby areas and it
  must not revert changes it did not make.
- Keep a simple coordination table in the main session with cluster name,
  issue numbers, worktree, branch, expected file set, subagent id, PR, and
  status.

Do not start parallel subagents when the likely changes would touch the same
files, when one cluster depends on the result of another, or when an existing
open PR already owns that area.

## Check For Stalled Work

Assigned issues may still be stalled. Before taking one:

1. Check comments and linked PRs for recent activity.
2. Check open PRs that mention or close the issue.
3. Check local worktrees and branches for the issue number, cluster name, or
   related files.
4. Treat work as active if it has recent commits/comments or an open PR that is
   moving.
5. Treat work as stalled if there is no active PR and the branch/worktree has no
   recent meaningful progress, or if the user explicitly asks you to take over.

If there is a usable local worktree or branch, continue from it after checking
status and tests. If the existing work is stale, broken, or not meaningfully
usable, restart from the current base branch in a new worktree and mention the
restart in the issue comment.

## Answer Question Issues

- Comment on issues that are asking a question, requesting clarification, or
  seeking guidance rather than asking for a code change.
- For question issues, answer directly in an issue comment and do not start a branch or open a PR
  unless the conversation later produces a concrete
  implementation request.
- For question issues, watch for replies during the idle loop. Re-check them when
  rediscovering work, answer follow-up questions, and only convert them into an
  implementation cluster after the requested code or documentation change is
  clear.
- Stop watching issues that get closed. When a watched question issue is closed,
  remove it from the follow-up watch list and do not keep polling it unless it
  is reopened or explicitly mentioned again.

## Claim Work

Before coding:

1. Assign the issue or issues to yourself when permissions allow:

   ```sh
   gh issue edit <issue> --add-assignee @me
   ```

2. Leave a comment on each issue in the cluster:

   ```text
   Starting work on this as part of the `<cluster-name>` cluster.

   Also working in this cluster:
   - #123 - short reason it belongs with this issue
   - #124 - short reason it belongs with this issue

   Plan:
   - concise implementation/test approach
   - expected files or areas to touch
   ```

Keep the comment short. If you are continuing or restarting stalled work, say so
explicitly and link the stale PR/branch/worktree if useful.

## Report Progress

Post progress comments at meaningful milestones so humans and other agents can
see that work is moving and what changed since the claim comment.

Use short issue comments when:

- the task branch is pushed or the worktree created
- implementation has moved from investigation into code changes
- tests pass locally
- the PR is open
- a failure or blocker changes the plan

Do not post noisy status updates for every command. Prefer one concise update
when a milestone is reached, and include branch names, relevant test commands,
or PR links when they help another contributor understand the state.

## Implement

- Create one branch per cluster, for example
  `feat/autodev-<cluster-name>` or `fix/autodev-<cluster-name>`.
- Use a git worktree outside the main checkout.
- Delegate implementation to one worker subagent per active cluster when
  subagent tooling is available. Give each worker a disjoint file-ownership
  boundary and keep the main session focused on coordination, integration,
  review, and CI repair.
- If a cluster later needs files owned by another active subagent, pause and
  re-cluster before editing. Do not let two workers independently modify the
  same files.
- Write or update tests before implementation when behavior changes.
- Keep commits meaningful and conventional.
- Run the relevant test suite before pushing.
- If generated files are part of the workflow, commit source and generated
  output together.

## Open The PR

The PR title should be a Conventional Commit subject that describes the cluster,
for example:

```text
feat(cli): improve install and run workflow
```

The PR body should mention issues naturally and use GitHub closing keywords
only when the PR fully resolves them:

```markdown
## Summary
- implement the shared CLI install flow for #123 and #124
- update tests for the affected commands

## Code Tour
- [cmd/a3/main.go](cmd/a3/main.go): wires the new CLI behavior
- [pkg/a3/process_lifecycle.go](pkg/a3/process_lifecycle.go): updates process lifecycle handling

## Tests
- `go test ./...`

Closes #123
Closes #124
```

After opening the PR, comment on each issue:

```markdown
Opened PR #456 for this as part of the `<cluster-name>` cluster.

Code overview:
- [path/to/file.go](path/to/file.go): brief reason this file matters
- [path/to/test.go](path/to/test.go): brief test coverage note

Also included in the cluster:
- #123 - short relationship
- #124 - short relationship
```

Use relative repository paths for code links in PR bodies and issue comments so
GitHub renders them correctly.

## Babysit

- Babysit all open PRs, not only PRs opened in the current turn. Regularly list
  open PRs, inspect their check/review/merge state, and continue or repair any
  PR that is blocked by failing checks, stale branches, or missing follow-up
  commits.
- While work is in progress, occasionally check for new items between working on others.
  Re-run lightweight issue/PR discovery between clusters, after a
  subagent finishes a meaningful step, and before starting another large chunk
  of implementation.
- Push the branch and watch PR checks with `gh pr checks --watch`.
- If checks fail, inspect logs, fix the branch with another Conventional
  Commit, push again, and keep watching.
- Merge ready PRs when they are clean, non-draft, have passing required checks,
  and satisfy the repository review policy. Merge prerequisite or stacked PRs in
  dependency order, then retarget or refresh dependent PRs and continue
  babysitting them.
- Keep the working tree clean when finished.
- Report the PR URL, check status, branch name, and any issues that were
  intentionally left out of the cluster.
- After reporting a ready PR, sleep before checking for new work again and
  repeat the discovery flow from the top, including issues, PRs, worktrees, and
  branches.
- Do not exit simply because the current PR is ready. Stay in the idle loop
  until the user explicitly stops or redirects you, and start a new cluster when
  actionable unowned or stalled work appears.
