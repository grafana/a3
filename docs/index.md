---
title: a3
---

> **Experimental.** a3 is an early greenfield experiment, not production-ready.
> APIs, CLI flags, and provider behavior will change as the implementation
> evolves.

a3 is an experimental tool for teams that need to execute agent work across CLI
coding agents through one CLI and Go API. Use the local CLI to run prompts,
execute task files, or wire up GitHub Actions so a repository picks up issues
and opens reviewable pull requests.

Supported providers: Claude, Codex, Gemini, Qwen, opencode, Pi, and a test-only
`testecho` provider. The public Go package is `github.com/grafana/a3/pkg/a3`;
the CLI entry point is `cmd/a3`.

New to the Go API? Start with the [`pkg/a3` package README](../pkg/a3/README.md)
for a high-level tour of `Client`, `Request`, `Run`, and `Pool` before the
detailed reference pages below.

## Contents

- [Install the GitHub Action](#install-the-github-action) - pick up labelled
  issues and open pull requests.
- [Go API](#go-api) - call a3 from Go.
- [CLI usage](#cli-usage) - install the binaries and run prompts from your
  shell.
- [Providers](#providers) - supported agents, credentials, and run state.
- [API and lifecycle](api-lifecycle.md) - `Client`, `Request`, `Run`, `Pool`,
  events, and lifecycle hooks.
- [Task files and GitHub Actions](task-actions.md) - `.a3/tasks/` files,
  `a3 task run`, action inputs, and optional Sigil export.
- [Development and testing](development.md) - test-first workflow, local
  commands, and doc conventions.

## Install The GitHub Action

Use the action when a repository should pick up GitHub issues, run an agent, and
open reviewable pull requests. The copyable four-step setup - create the
`AGENT` label, add the workflow, add provider credentials, and label an issue -
lives in [`README.md`](../README.md).

Reusable prompts belong under `.a3/prompts/`. Issue-specific runs use
`.a3/prompts/issue-agent.md` so each generated PR body can describe the exact
change. See [Task files and GitHub Actions](task-actions.md) for the full input
reference, the autodev example, and optional Sigil export.

## Go API

```sh
go get github.com/grafana/a3/pkg/a3
```

The public package is `github.com/grafana/a3/pkg/a3`. Its main types are
`Client`, `Request`, `Run`, `Pool`, `PoolJob`, `Message`, and `Result`. Start
with `client.Ask` for one-shot prompts, use `Client.Start` when you need
streaming `Events()`, interactive input, `Shutdown`, or `Kill`, and attach a
`RunHandler` for logging, metrics, or telemetry.

Use `Pool` for batches of independent prompts with bounded concurrency, and use
`EncodeConversation` when a later request should resume a provider session. See
[API and lifecycle](api-lifecycle.md) for complete examples and lifecycle
details.

## CLI Usage

```sh
go install ./cmd/a3
go install ./cmd/a3-testecho
```

```sh
a3 ask --provider codex "Summarize this repository."
a3 run --provider claude "Help me refactor this package."
a3 ps
a3 kill <run-id> --hard
```

`ask` runs non-interactive and streams provider output; `run` starts an
interactive session; `ps` lists recorded runs and `kill` stops one. Pi uses one
JSONL RPC process for the initial prompt and later interactive messages, and a3
captures the Pi session ID when input closes so a later request can resume it.
`a3-testecho` is a deterministic test helper for local lifecycle checks without
a real agent CLI.

## Providers

Each provider authenticates with its own CLI credentials. Follow the third-party
auth docs to sign in or supply an API key before a run:

- Claude: [Claude Code setup](https://docs.claude.com/en/docs/claude-code/setup)
  (`ANTHROPIC_API_KEY`)
- Codex: [Codex CLI auth](https://github.com/openai/codex) (OpenAI CLI login or
  `OPENAI_API_KEY`)
- Gemini: [Gemini CLI auth](https://github.com/google-gemini/gemini-cli)
- Qwen: [Qwen Code auth](https://github.com/QwenLM/qwen-code)
- opencode: [opencode auth](https://opencode.ai/docs/providers/)
- Pi: [Pi provider auth](https://pi.dev/docs/latest/providers); credentials come
  from the backing model provider selected through Pi.

Set `A3_STATE_DIR` to share run metadata across shells or test processes. Set
`A3_CLAUDE_BIN`, `A3_CODEX_BIN`, `A3_GEMINI_BIN`, `A3_QWEN_BIN`,
`A3_OPENCODE_BIN`, `A3_PI_BIN`, or `A3_TESTECHO_BIN` when a provider binary is
not on the default path.

Add `--sigil` (or `sigil: true` in a task file, `sigil-wrap: true` on the
action) to run a provider under the [Sigil](https://github.com/grafana/sigil-sdk)
launcher for Grafana AI Observability capture. a3 runs `sigil <agent> -- <args>`,
so it works for `claude`, `codex`, `opencode`, and `pi`. Add `--sigil-tags
key=value,...` to label runs for filtering. The launcher reads `SIGIL_*`
credentials from the environment (or `~/.config/sigil/config.env`); set
`A3_SIGIL_BIN` when the `sigil` binary is not on the default path. See
[Sigil capture](task-actions.md#sigil-capture).

## Focused References

- [API and lifecycle](api-lifecycle.md): `Client`, `Request`, `Run`, `Pool`,
  events, messages, results, lifecycle hooks, conversations, and cancellation.
- [Task files and GitHub Actions](task-actions.md): `.a3/tasks/` files,
  `a3 task run`, action installation, optional Sigil export, and the autodev
  example.
- [Development and testing](development.md): test-first workflow, local
  commands, integration helpers, and doc conventions.

Run the test suite with `go test ./...`.
