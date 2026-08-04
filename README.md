# a3

<p align="left">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/a3-logo-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/a3-logo-light.png">
    <img alt="a3 logo" src="docs/assets/a3-logo.png" width="160">
  </picture>
</p>

a3 runs coding agents from GitHub Actions, a local CLI, or a Go API.

## Use Cases

- [GitHub Action](docs/github-action.md) — run coding agents from your GitHub
  workflow.
- [CLI](docs/cli-usage.md) — run and manage coding agents from your terminal.
- [Go API](docs/go-api.md) — add coding agents to Go programs with
  `github.com/grafana/a3/pkg/a3` and Vercel AI SDK UIs.

The most common setup is issue-driven: add an `AGENT` label to an issue, let the
GitHub Action start a provider such as Claude or Codex, and review the pull
request it opens. The [GitHub Action guide](docs/github-action.md) is a
four-step install: create the AGENT label, add the workflow, add provider
secrets, and label an issue.

a3 drives Claude, Codex, Gemini, Cursor, Qwen, opencode, and Pi through their
own CLIs. See [Choose a provider](docs/github-action.md#choose-a-provider) for
the matching action inputs, typical secrets, and per-provider auth docs.

## Provider Capability Matrix

A check means a3 has a first-class, tested integration. Numbered entries have
limitations explained below.

| Capability | Claude | Codex | Gemini | Cursor | Qwen | opencode | Pi |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Ask | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Text stream | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Tool activity | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Conversation resume | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Model | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Live input | [3] | — [2] | [3] | [3] | [3] | [3] | ✓ [1] |
| Agent interrupt | — | ✓ [5] | — | — | — | — | ✓ [5] |
| Sandbox | — | ✓ | — | — | — | — | — |
| Agent o11y | ✓ | ✓ | — [4] | — [4] | — [4] | ✓ | ✓ |
| Action install | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |

1. **[1] Pi live input:** Pi uses JSONL RPC. Each `Process.Input().Write`
   submits a steering prompt; close the input when no more prompts will be sent.
2. **[2] Codex input:** Codex app-server owns protocol stdin, so public input
   writes are rejected. Resume another request for strict multi-turn exchanges.
3. **[3] Provider stdin:** a3 forwards newline-normalized writes, but these
   headless CLI modes provide no provider-neutral turn-completion signal. Use
   conversation resume when strict request/reply ordering matters.
4. **[4] Agent o11y:** the current `grafana_agent` backend only wraps Claude,
   Codex, opencode, and Pi.
5. **[5] Agent interrupt:** Codex and Pi expose provider-native interruption
   through `Process.InterruptAgent`. Check `Process.Supports.Interrupt` before
   offering the operation; other providers remain unadvertised until their
   headless interrupt behavior has a tested contract.

## Issue And PR Flow

This repository's Claude-backed agent workflow uses the `by <a3:claude>` suffix
only for work it actually runs, so generated work is easy to scan in GitHub
lists without misattributing other contributors. Its comments begin with
`[<a3:claude>](https://github.com/grafana/a3)` on its own line, linking back to
the a3 repository.

Example issue title:

```text
feat: open an issue during long runs by <a3:claude>
```

Example pull request title:

```text
feat(ci): update agent progress reporting by <a3:claude>
```

Example comment signature:

```markdown
[<a3:claude>](https://github.com/grafana/a3)

Opened PR #123 for this as part of the `agent-workflow-lifecycle` cluster.

## Progress reporting workflow

The workflow marks issue pickup with a reaction, updates a single issue comment
as the run progresses, rebases before pushing, and reports PR checks as they
finish.

## Files to review

- [.github/workflows/agent.yml](.github/workflows/agent.yml):
  updates issue reactions, the issue comment, and PR check babysitting.
- [ci_workflow_test.go](ci_workflow_test.go):
  covers the workflow contract.

Closes #122
```

## Advanced Features

- [GitHub Action](docs/github-action.md): the four-step install, Vault-backed
  credentials, the provider matrix, agent o11y capture, and action inputs.
- [Local CLI](docs/cli-usage.md): `a3 ask`, `a3 task run`, process management,
  Pi sessions, and provider logs.
- [Go API](docs/go-api.md): streaming a single process, batching with bounded
  concurrency, and the Vercel AI SDK adapter.
- [Prompt files, task files, and GitHub Actions](docs/task-actions.md): action
  inputs, provider-tool installation, task YAML, and the autodev example.
- [API and lifecycle](docs/api-lifecycle.md): `Client`, `Request`, `Process`,
  queued streaming events, conversations, cancellation, and
  `Result.OutputLogPaths`.
- [Generated Go API reference](docs/go/index.html): package documentation for
  every public Go package.
- [Development and testing](docs/development.md): test-first workflow, local
  commands, generated docs, and release notes for contributors.
- [GitHub Pages documentation](https://fuzzy-carnival-p3vw26j.pages.github.io/):
  the published docs site.

The repository's autodev task asks the agent to run `gh issue list` and
`gh pr list`, cluster related issues, use sub-agents for independent clusters,
open PRs, merge clean PRs when allowed, and babysit checks throughout the run.
See [.a3/tasks/autodev.yaml](.a3/tasks/autodev.yaml) and
[docs/task-actions.md](docs/task-actions.md). Reusable prompts live in
[.a3/prompts/](.a3/prompts/), including
[.a3/prompts/autodev.md](.a3/prompts/autodev.md) and
[.a3/prompts/issue-agent.md](.a3/prompts/issue-agent.md).

## Development

Development is test-first: write or update the failing contract, make the
smallest change that passes, and keep the suite green.

```sh
go test ./...
```
