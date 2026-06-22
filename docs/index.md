---
title: a3
---

> **Experimental.** a3 is an early greenfield experiment, not production-ready.
> APIs, CLI flags, and provider behavior will change as the implementation
> evolves.

a3 is an experimental tool for teams that need to execute agent work across CLI
coding agents through one CLI and Go API. Use the local CLI to run prompts or
execute task files from GitHub Actions.

The runtime starts provider processes, streams output as events, accepts input
for long sessions, waits for results, records run state, and terminates process
groups on stop. Go callers can attach lifecycle hooks for logging or telemetry,
and the GitHub Action can opt in to Sigil export for run metadata.

Supported providers: Claude, Codex, Gemini, Qwen, opencode, and a test-only
`testecho` provider. The public Go package is `github.com/grafana/a3/pkg/a3`;
the CLI entry point is `cmd/a3`.

## Install The GitHub Action

Use the action when a repository should pick up GitHub issues, run an agent, and
open reviewable pull requests.

Create the `AGENT` label once:

```sh
gh label create AGENT --description "Ask the agent to do this work." --color 8f2979
```

Then add a workflow that runs `grafana/a3` when that label is applied:

```yaml
name: a3 agent

on:
  issues:
    types: [labeled]

permissions:
  contents: write
  issues: write
  pull-requests: write

jobs:
  agent:
    if: github.event.label.name == 'AGENT'
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v6

      - uses: grafana/a3@v1
        env:
          GH_TOKEN: ${{ github.token }}
          ANTHROPIC_API_KEY: ${{ secrets.ANTHROPIC_API_KEY }}
        with:
          provider: claude
          install-provider-tools: claude
          prompt: |
            Follow .a3/prompts/issue-agent.md.
            Implement GitHub issue #${{ github.event.issue.number }}.
```

The repository dogfood workflow uses the same action with a fuller prompt:
inspect issue comments and related PRs, commit the change, open a pull request,
watch checks, and comment with the `<a3:claude>` marker. See
[`README.md`](../README.md) for the copyable setup and
[`task-actions.md`](task-actions.md) for action inputs.

## Go API

```sh
go get github.com/grafana/a3/pkg/a3
```

The public package is `github.com/grafana/a3/pkg/a3`. Its core types are
`Client`, `Request`, `Run`, `Pool`, `Message`, and `Result`. Start with
`client.Ask` for one-shot prompts:

```go
client, cleanup := a3.NewClient()
defer cleanup()

result, err := client.Ask(context.Background(), a3.Request{
	Provider: a3.ProviderCodex,
	Prompt:   "Summarize this repository.",
})
if err != nil {
	log.Fatal(err)
}

fmt.Print(result.Output)
```

Reach for more control as the run grows:

- **Streaming and interactive runs.** `Client.Start` returns a `Run` whose
  `Events()` channel yields `started`, `stdout`, `stderr`, and `exit` events.
  `Run.Send` feeds follow-up input and `Run.Wait` blocks for the `Result`.
- **Batches.** `a3.NewPool` runs independent prompts with bounded concurrency
  set by `a3.WithMaxConcurrent`; `pool.EnqueuePrompt` returns one `PoolJob` per
  prompt.
- **Lifecycle hooks.** `a3.WithRunHandler` attaches a provider-neutral
  `RunHandler` for logging, metrics, or telemetry without touching the run.
- **Conversations.** `a3.EncodeConversation` builds a `ConversationID` for
  `Request.Conversation` so a later run resumes a provider session.
- **Process control.** `Run.Shutdown` sends `SIGTERM` and waits for exit;
  `Run.Kill` sends `SIGKILL`.

For events, pools, conversations, shutdown, and process state, see
[API and lifecycle](api-lifecycle.md). Optional Sigil export is documented with
the action inputs in [Task files and GitHub Actions](task-actions.md).

## Prompt Files And Tasks

Reusable prompts belong under `.a3/prompts/`. This repository keeps the
autodev queue prompt in `.a3/prompts/autodev.md`; it asks the agent to run
`gh issue list` and `gh pr list`, cluster related issues, use sub-agents for
independent clusters, open PRs, merge clean PRs when allowed, and babysit checks
throughout.

Run a prompt file directly, or run the structured task that points at it:

```sh
a3 ask --provider codex --prompt-file .a3/prompts/autodev.md
a3 ask --provider codex "Summarize this repository."
a3 task run .a3/tasks/autodev.yaml
```

The example task file is `.a3/tasks/autodev.yaml`:

```yaml
provider: codex
prompt_file: ../prompts/autodev.md
workdir: .
```

Issue-specific agent runs use `.a3/prompts/issue-agent.md` so each generated PR
body can describe the exact change, link the files that matter, and avoid
generic section titles.

See [Prompt files, task files, and GitHub Actions](task-actions.md) for the full
input reference.

## Install

```sh
go install ./cmd/a3
go install ./cmd/a3-testecho
```

`a3-testecho` is a deterministic test helper for local lifecycle checks without
a real agent CLI.

## CLI Usage

```sh
a3 ask --provider codex "Summarize this repository."
a3 run --provider claude "Help me refactor this package."
a3 ask --provider codex --codex-model gpt-5.5 "Use the latest project context."
a3 ask --provider gemini --gemini-model gemini-2.5-pro "Use Gemini for this prompt."
a3 ask --provider qwen --qwen-model qwen3-coder-plus "Use Qwen for this prompt."
a3 ps
a3 kill <run-id> --hard
```

`ask` runs non-interactive and streams provider output; `run` starts an
interactive session; `ps` lists recorded runs and `kill` stops one.

## Providers And State

Set `A3_STATE_DIR` to share run metadata across shells or test processes. Set
`A3_CLAUDE_BIN`, `A3_CODEX_BIN`, `A3_GEMINI_BIN`, `A3_QWEN_BIN`,
`A3_OPENCODE_BIN`, or `A3_TESTECHO_BIN` when a provider binary is not on the
default path.

Each provider authenticates with its own CLI credentials. Follow the
third-party auth docs to sign in or supply an API key before a run:

- Claude: [Claude Code setup](https://docs.claude.com/en/docs/claude-code/setup)
  (`ANTHROPIC_API_KEY`)
- Codex: [Codex CLI auth](https://github.com/openai/codex) (OpenAI CLI login or
  `OPENAI_API_KEY`)
- Gemini: [Gemini CLI auth](https://github.com/google-gemini/gemini-cli)
- Qwen: [Qwen Code auth](https://github.com/QwenLM/qwen-code)
- opencode: [opencode auth](https://opencode.ai/docs/providers/)

## Focused References

- [API and lifecycle](api-lifecycle.md): `Client`, `Request`, `Run`, `Pool`,
  events, messages, results, lifecycle hooks, conversations, and cancellation.
- [Task files and GitHub Actions](task-actions.md): `.a3/tasks/` files,
  `a3 task run`, action installation, optional Sigil export, and the autodev
  example.
- [Development and testing](development.md): test-first workflow, local commands,
  integration helpers, and doc conventions.

Run the test suite with `go test ./...`.
