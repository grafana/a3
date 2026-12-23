<!-- hatch:begin v1 -->
# 001 Development Workflow

Always use TDD. Start implementation work by writing or updating the failing
test that describes the intended behavior, then make the smallest change needed
to pass it, and keep the relevant test suite passing as the work evolves.

Documentation and README content changes are exempt from TDD. Do not add or
update tests merely to assert prose, headings, links, examples, or other content
in documentation or README files. Review those changes directly and use
rendering, formatting, or link checks when they are useful.

Isolate project work on its own git branch, and reach for a git worktree when it
keeps parallel work apart. When you share one local checkout across several
tasks, create a task-specific worktree outside the repository so feature, fix,
and documentation branches stay isolated from the main checkout and from other
in-progress branches. When you already have a dedicated or throwaway checkout for
a single task, such as a CI job that owns the whole workspace, just work in it on
a task branch instead of adding a worktree.

Never create a git worktree nested inside the repository, for example under a
tooling directory like `.claude/`. Git records the nested checkout as a gitlink
rather than your real edits, which silently produces broken commits and pull
requests.

# 002 Conventional Commits

Use Conventional Commits for all commit messages.

Format commit subjects as `<type>(<scope>): <description>` when a scope is
helpful, or `<type>: <description>` when it is not. Use lowercase types such as
`feat`, `fix`, `docs`, `test`, `refactor`, `chore`, `build`, or `ci`.

Keep the subject imperative, concise, and focused on the user-visible or
developer-visible change. Add a body when the reasoning, tradeoffs, or migration
notes are not obvious from the subject.

# 003 Go Style

Write Go in the spirit of Mat Ryer's coding patterns: optimize for
line-of-sight readability so the happy path is easy to scan and error handling
is explicit.

Prefer small focused functions, table-driven tests for cases, tiny interfaces
defined near their consumers, clear errors with useful context, and concrete
types until an abstraction has proved it is needed.

Never ignore errors. If a function returns an error, handle it, return it with
context, or make the intentionally safe exception explicit in code structure
instead of discarding it with the blank identifier.

When in doubt, prefer to avoid needless abstraction, package-level cleverness,
and indirection that makes call flow harder to follow.

# 004 GitHub Issues

When creating GitHub issues for project work, do not add a discovery label by default.
Only add labels when the user asks for them or when they are useful as ordinary
triage metadata.

Do not open follow-up issues for work you notice in passing unless it is
very important. Prefer to record minor follow-ups in the pull request
description, and reserve new issues for significant problems, such as serious
bugs or blocking gaps, that clearly need their own tracking.

# 005 Issue and PR Attribution

Only add an agent attribution marker to GitHub issue and pull request titles or
comments when the agent identity is known and the marker truthfully identifies
the agent that produced the work. Never use `<a3:claude>` unless the work was
produced by Claude. If no trustworthy marker is available, omit attribution
instead of guessing.

When a marker is used in a title, keep it as the last element after any existing
prefix or scope. When a marker is used in an issue or pull request comment,
begin the
comment with the marker on its own line.

# 006 Pull Request Lifecycle

Open a draft pull request only while work is still in progress and the pull
request is not ready to merge.

When the requested work is complete, relevant checks pass, and you believe the
pull request is ready to merge, mark it ready for review. Do not leave completed,
merge-ready work in draft.

## Skills

The following capabilities describe actions the user may ask the model to perform.

### Skill: autodev

_Coordinate autonomous GitHub issue pickup by clustering related work, avoiding code conflicts, recovering stalled work, and opening well-linked PRs._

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
- [process_lifecycle.go](process_lifecycle.go): updates process lifecycle handling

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

### Skill: groom-skills

_Review recent agent run logs and the existing skills and rules to spot guidance that would help agents work faster, and open PRs that add it or retire instructions that have gone stale._

# groom-skills

Use this skill when asked to review how well the project's agent guidance is
working: to look at recent agent runs and decide whether new skills or rules
would help agents do their work faster, and whether existing skills or rules
have gone stale and should be cleaned up.

The goal is concrete, reviewable proposals — a small set of new or updated
hatch sources, and a PR for each coherent change.

## Where The Inputs Live

- Recent agent runs are recorded as JSONL stream logs under `.a3-logs/` in the
  target repo. Each line is one streamed event: assistant text, tool calls,
  tool results, and usage. The most recently modified files are the most
  relevant runs.
- The single source of truth for agent guidance is `.hatch/`. Skills live under
  `.hatch/_skills/<slug>/SKILL.md` and rules under `.hatch/_rules/<slug>.md`.
  The generated files under `.claude/`, `.agents/`, `.cursor/`, `.opencode/`,
  `CLAUDE.md`, `AGENTS.md`, and `.rules` are outputs, never edit them by hand.
  Use the `hatch` skill for the authoring and regeneration workflow.

## Read Recent Runs

1. List the most recently modified run logs:

   ```sh
   ls -t .a3-logs/*.log
   ```

2. Skim each recent run for friction signals rather than reading every line.
   Useful signals:

   - Repeated tool calls that rediscover the same facts across runs, for
     example the same `ls`, `grep`, or `gh` invocations every time.
   - Long detours before the agent finds the right file, command, or
     convention.
   - Failed commands that a documented rule would have prevented, such as the
     wrong test command, the wrong build step, or a missing flag.
   - Permission prompts or retries for commands the project clearly expects to
     be routine.
   - Questions the agent had to re-derive that a skill could answer once.

3. Group the friction by theme. A theme that shows up across several runs is a
   strong candidate for new guidance.

## Decide New Skills Or Rules

Turn recurring friction into the smallest guidance that removes it:

- Prefer a **rule** when the guidance is always-on and short: a convention, a
  command, or a constraint. Rules live in `.hatch/_rules/`.
- Prefer a **skill** when the guidance is a multi-step capability the agent
  invokes for a specific kind of task. Skills live in `.hatch/_skills/`.
- Do not add guidance for a one-off. Require the pattern to appear across more
  than one run, or to be expensive enough that a single occurrence justifies
  it.
- Keep each new skill or rule focused, and match the voice and structure of the
  existing `.hatch/` sources.

Author the change in `.hatch/`, then regenerate every target with `hatch gen`
following the `hatch` skill. Commit the `.hatch/` source and the regenerated
output together.

## Review Existing Skills For Staleness

Read the existing sources under `.hatch/_skills/` and `.hatch/_rules/` and check
them against the current repository:

- Commands, paths, file names, or flags that no longer exist or have changed.
- References to providers, labels, or workflows the project has dropped.
- Steps the recent runs show agents skipping or working around because they no
  longer match reality.
- Overlap or contradiction between two skills or rules.

Use `git log` and recent merged PRs to confirm that a referenced thing actually
changed before proposing an edit.

## Propose PRs

- Open a focused PR per coherent addition or cleanup rather than one large mixed
  PR. A new skill, a stale-reference fix, and a new rule are usually separate
  PRs.
- In the PR body, cite the run evidence: which runs showed the friction or the
  stale reference, and what the new or updated guidance changes.
- Edit only `.hatch/` sources plus the regenerated output, and never hand-edit a
  generated file.
- Follow the repository conventions: write tests first when code is involved,
  use Conventional Commits, and include a clear code tour in the PR body.

### Skill: install-a3

_Install and configure grafana/a3 in another repository so coding agents can run from GitHub issues, prompts, or task files._

# install-a3

Use this skill when asked to add grafana/a3 to another repository, set up an
issue-driven coding-agent workflow, or convert a local prompt or task-file
workflow into a GitHub Action.

The goal is a copyable setup that lets maintainers label an issue, start a
provider such as Claude or Codex, and review the pull request the agent opens.

## Choose The Run Shape

Start by deciding how the consuming repository should invoke a3:

- Use an issue-labelled GitHub Action when maintainers want to add a label such
  as `AGENT` to an issue and get a reviewable PR.
- Use a prompt file under `.a3/prompts/` when the team wants reusable agent
  instructions, for example `.a3/prompts/issue-agent.md`.
- Use a task file under `.a3/tasks/` when provider, prompt, arguments,
  environment, output logs, or conversation settings should live in YAML.
- Use the local CLI for one-off checks:

  ```sh
  go install github.com/grafana/a3/cmd/a3@latest
  a3 ask --provider codex "Summarize this repository."
  a3 task run .a3/tasks/autodev.yaml
  ```

## Offer Labels

Before creating labels, offer to help the user create the labels the workflow
expects. The standard trigger label is `AGENT`; the dogfood workflow also uses
an optional `working...` label while an agent is actively working on an issue.

```sh
gh label create AGENT --description "Ask the agent to do this work." --color 8f2979
gh label create "working..." --description "Agent is actively working on this issue." --color d4c5f9
```

Use a different trigger label if the team prefers one, but keep the workflow
condition or `AGENT_ISSUE_LABEL` environment value in sync with the label name.

## Add An Issue Workflow

Create `.github/workflows/agent.yml` in the consuming repository. This minimal
workflow runs when the `AGENT` label is applied:

```yaml
name: a3 agent

on:
  issues:
    types: [labeled]

permissions:
  contents: write
  issues: write
  pull-requests: write
  checks: read
  id-token: write # Vault OIDC login, if the repo sources secrets from Vault

jobs:
  agent:
    if: github.event.label.name == 'AGENT'
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v6

      - name: Check GitHub token
        run: gh auth status
        env:
          GH_TOKEN: ${{ github.token }}

      - uses: grafana/a3@v0.8.0
        env:
          GH_TOKEN: ${{ github.token }}
          ANTHROPIC_API_KEY: ${{ secrets.ANTHROPIC_API_KEY }}
        with:
          provider: claude
          install-provider-tools: claude
          prompt: |
            Follow .a3/prompts/issue-agent.md.
            Implement GitHub issue #${{ github.event.issue.number }}.
            Inspect the issue body and comments, make the requested change,
            update tests, and open a reviewable pull request.
```

The action installs `a3`, optionally installs the provider CLI, runs the prompt,
and streams provider output to the workflow log. The prompt controls the
agent's autonomy; a production workflow can add steps that commit edits, push a
branch, open a PR, comment on progress, and babysit checks.

## Configure Providers And Secrets

Set `provider` to the agent CLI to run and keep `install-provider-tools` aligned
with it:

| Provider | `provider` | `install-provider-tools` | Typical secret |
| --- | --- | --- | --- |
| Claude | `claude` | `claude` | `ANTHROPIC_API_KEY` |
| Codex | `codex` | `codex` | OpenAI CLI credentials or `OPENAI_API_KEY` |
| Gemini | `gemini` | `gemini` | Gemini CLI credentials |
| Qwen | `qwen` | `qwen` | Qwen Code credentials |
| opencode | `opencode` | `opencode` | opencode credentials |
| Pi | `pi` | `pi` | Credentials for Pi's backing model provider |

a3 uses Pi's JSONL RPC mode for both direct prompts and interactive runs. Pi
selects its backing model provider through native flags. Prefix them with `pi`
when passing them through a3, and explicitly choose whether to trust
project-local Pi resources:

```yaml
provider: pi
install-provider-tools: pi
provider-args: |
  --pi-provider
  anthropic
  --pi-model
  claude-sonnet-4-5
  --pi-no-approve
```

`--pi-no-approve` is the safer default for unattended runs: it ignores
project-local Pi settings, extensions, packages, and resources. Use
`--pi-approve` only after reviewing those resources; Pi extensions and packages
execute arbitrary code with the workflow process's permissions.

Use `install-provider-tools: all` when the workflow may choose from multiple
providers, or a comma-separated subset such as
`install-provider-tools: claude,codex`.

For trusted unattended runs, `permission-autoreply: approve` automatically
answers typed permission requests without changing provider sandbox settings.
It does not answer questions and is not a sandbox; enable it only after
verifying the triggering actor has write authority and the checkout is trusted.

Pass provider authentication through `env`; do not put secrets in
`provider-args`. For Grafana repositories, source secrets from Vault rather than
GitHub Secrets:

```yaml
permissions:
  id-token: write

steps:
  - uses: actions/checkout@v6

  - id: get-secrets
    uses: grafana/shared-workflows/actions/get-vault-secrets@9db747257befb42b5a69e806d2eb3f722110e0e0 # get-vault-secrets/v2.2.1
    with:
      vault_instance: dev
      repo_secrets: |
        ANTHROPIC_API_KEY=anthropic-api-key:ANTHROPIC_API_KEY

  - uses: grafana/a3@v0.8.0
    env:
      GH_TOKEN: ${{ github.token }}
      ANTHROPIC_API_KEY: ${{ fromJSON(steps.get-secrets.outputs.secrets).ANTHROPIC_API_KEY }}
    with:
      provider: claude
      install-provider-tools: claude
      prompt: Implement issue #${{ github.event.issue.number }}.
```

Store the Anthropic key at `/ci/repo/<org>/<repo>/anthropic-api-key` with field
`ANTHROPIC_API_KEY`. The job needs `id-token: write` for Vault OIDC login.

## Use Prompt Files Or Task Files

For reusable prompts, commit the prompt and point the action at it:

```yaml
- uses: grafana/a3@v0.8.0
  with:
    provider: codex
    prompt-file: .a3/prompts/autodev.md
    install-provider-tools: codex
    output-log-dir: ./.a3-logs
```

For structured runs, commit a task file:

```yaml
# .a3/tasks/autodev.yaml
provider: codex
prompt_file: ../prompts/autodev.md
args:
  - --model
  - gpt-5.5
```

Then run it from the action:

```yaml
- uses: grafana/a3@v0.8.0
  with:
    task-file: .a3/tasks/autodev.yaml
    install-provider-tools: codex
```

Do not combine `task-file` with `provider`, `prompt`, `prompt-file`, or
`provider-args`. Direct prompt mode requires `provider` and exactly one of
`prompt` or `prompt-file`.

## Validate The Install

After editing the consuming repository:

1. Confirm the labels exist with `gh label list`.
2. Confirm the workflow is visible with `gh workflow list`.
3. Trigger a test issue with `gh issue edit <issue-number> --add-label AGENT`.
4. Watch the run with `gh run list --workflow "a3 agent"` and `gh run watch`.
5. Check that provider logs do not expose secrets and, if configured, that
   `.a3-logs/` contains the expected output files.

### Skill: hatch

_Authoring rules, skills, commands, and sub-agents for this project via hatch — write once, generate for every coding agent._

# hatch

This project uses **hatch** (`github.com/grafana/hatch`) to keep a single
source of truth for the guidance it sends to coding agents. Hatch reads a
directory under `.hatch/` and produces the native files each agent expects
(Claude Code, OpenAI Codex, GitHub Copilot, Cursor, OpenCode, Zed).

When you are asked to add, change, or remove rules, skills, slash commands,
or sub-agent definitions in this project, edit files under `.hatch/` — not
the generated files in `CLAUDE.md`, `AGENTS.md`, `.rules`,
`.claude/`, `.agents/`, `.github/`, `.cursor/`, or `.opencode/`.
After editing, run `hatch gen` from the project root to regenerate
everything.

## Install

```
go install github.com/grafana/hatch/cmd/hatch@latest
```

## The four primitives

Hatch primitive containers use an underscore prefix to distinguish them
from user-authored path components in nested layouts. The four exact
container names are `_rules`, `_skills`, `_commands`, and `_agents` —
any other directory under `.hatch/` is a scope path component (see
"Nested paths" below).

| Kind      | Purpose                                                            | Source path                            |
|-----------|--------------------------------------------------------------------|----------------------------------------|
| `rule`    | Always-on project instructions; optionally scoped with a glob      | `.hatch/_rules/<slug>.md`              |
| `skill`   | Model-invoked in-session capability; supports sibling assets       | `.hatch/_skills/<slug>/SKILL.md`       |
| `command` | User-invoked slash prompt                                          | `.hatch/_commands/<slug>.md`           |
| `agent`   | Delegated sub-agent definition                                     | `.hatch/_agents/<slug>.md`             |

## Nested paths

For monorepos that need different guidance per area, put a path
component between `.hatch/` and a primitive container. The path becomes
a prefix on the generated output:

```
.hatch/backend/_rules/style.md     → backend/CLAUDE.md, backend/AGENTS.md
.hatch/services/api/_skills/check  → services/api/.claude/skills/check/SKILL.md
```

Claude Code, Codex, and OpenCode all read nested `CLAUDE.md` /
`AGENTS.md` files from subdirectories natively. Copilot, Cursor, and
Zed only read their config from the repo root, so hatch routes scoped
output for those targets through their native scoping mechanism — for
example `.github/instructions/<scope-slug>-<name>.instructions.md` with
an auto-generated `applyTo` glob for Copilot, `.cursor/rules/<scope-slug>-<name>.mdc`
with a `globs` field for Cursor, and a `# Scope: <path>/` heading inside
the root `.rules` file for Zed.

Path components must not match one of the four primitive container names
(`_rules`, `_skills`, `_commands`, `_agents`). Other `_`-prefixed
names work, but it's good practice to avoid them — future hatch versions
may add new primitive container names.

## Creating a new source file

Use `hatch new`:

```
hatch new rule "Always run gofmt before committing"
hatch new skill "Review pull requests"
hatch new command "Commit with generated message"
hatch new agent "Security auditor"
```

Add `-path <relative-path>` to write under a nested scope:

```
hatch new rule -path backend "Database access patterns"
hatch new skill -path services/api "Smoke test the API"
```

For skills, the file is `SKILL.md` inside a directory — place sibling
assets (scripts, references) alongside and they copy through verbatim.

You can also write files by hand under `.hatch/[<path>/]_<kind>s/...`
if you prefer — `hatch new` is just a scaffolding helper.

## Frontmatter

Skills, commands, and agents carry a YAML frontmatter header. Only
`description` is required.

| Field         | Required | Meaning                                                                                              |
|---------------|----------|------------------------------------------------------------------------------------------------------|
| `description` | yes      | One-sentence summary. Downstream agents either require or recommend this.                            |
| `name`        | no       | Overrides the slug. Defaults to the source filename/dirname.                                         |
| `targets`     | no       | List of target names (`claude`, `codex`, `copilot`, `cursor`, `opencode`, `zed`). Empty/absent → all.   |
| `applyTo`     | no       | Rules only. Glob pattern scoping the rule to matching files.                                         |
| `claude:` etc | no       | Per-target passthrough block — its contents merge into the generated file's own frontmatter.        |

Rule files are plain markdown and don't need frontmatter at all. Bodies may
use `GitHub Copilot` and `copilot` — these are substituted at generation time
with the agent's display name (e.g., "Claude Code") and short name (e.g.,
"claude").

## Workflow

1. `cd` to the project root.
2. Edit or create files under `.hatch/` — either by hand or with `hatch new`.
3. Run `hatch gen` to regenerate every agent's files.
4. Commit both the `.hatch/` source changes and the regenerated output
   files together.

## Useful commands

```
hatch init                        # scaffold an empty .hatch/ tree
hatch init -examples              # …plus one starter example of each primitive
hatch init -path backend          # …scaffold under a nested scope
hatch new <kind> <title>          # create a new source file
hatch new <kind> -path <p> <t>    # create one under a nested scope
hatch gen                         # regenerate all target files
hatch gen -targets claude         # regenerate only one agent's files
hatch list                        # dry-run: show what gen would write
hatch clean                       # remove everything hatch generated
```

## Never edit generated files

`CLAUDE.md`, `AGENTS.md`, `.rules`, `.github/copilot-instructions.md`,
and everything under `.claude/`, `.agents/`, `.cursor/`, `.opencode/`,
`.github/prompts/`, `.github/instructions/`, and `.github/agents/` is
regenerated by hatch. Any edits you make there will be overwritten on the
next `hatch gen`. Put your changes in `.hatch/` instead.

For the block-injected files (`CLAUDE.md`, `AGENTS.md`, `.rules`,
`.github/copilot-instructions.md`), hatch only rewrites content between
`<!-- hatch:begin v1 -->` and `<!-- hatch:end v1 -->` markers — surrounding
content you have written by hand is preserved across regeneration.

For nested scopes, the same rules apply to the prefixed paths
(`backend/CLAUDE.md`, `services/api/AGENTS.md`, etc.).
<!-- hatch:end v1 -->
