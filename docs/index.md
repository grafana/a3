---
title: a3
---

> **Experimental.** a3 is an early greenfield experiment, not production-ready.
> APIs, CLI flags, and provider behavior will change as the implementation
> evolves.

a3 is an experimental tool for teams that need to execute agent work across CLI
coding agents through one CLI and Go API. Use the local CLI to run prompts or
wire up GitHub Actions so a repository picks up issues and opens reviewable
pull requests.

Supported providers: Claude, Codex, Gemini, Cursor, Qwen, opencode, Pi, and a test-only
`testecho` provider. The primary Go package is `github.com/grafana/a3`; the
Vercel AI SDK adapter remains
`github.com/grafana/a3/pkg/a3/ai-ui`; the CLI entry point is `cmd/a3`.

New to the Go API? Start with the [Go API guide](go-api.md) for a high-level
tour of `Client`, `Request`, and `Conversation` before the detailed reference pages
below. For browser chat, start with the
[`pkg/a3/ai-ui` package README](../pkg/a3/ai-ui/README.md) and its
[complete React example](../exp/examples/ai-ui/).

## Contents

- [GitHub Action](github-action.md) - pick up labelled issues and open pull
  requests.
- [Go API](go-api.md) - call a3 from Go.
- [Local CLI](cli-usage.md) - install the binaries and run prompts from your
  shell.
- [Providers](#providers) - supported agents, credentials, and run state.
- [API and lifecycle](api-lifecycle.md) - `Client`, `Request`, `Conversation`,
  events, and lifecycle hooks.
- [Generated Go API reference](go/index.html) - package documentation for every
  public Go package.
- [Migration guide](migration.md) - changes for the streaming API and o11y
  launcher rename.
- [Development and testing](development.md) - test-first workflow, local
  commands, and doc conventions.

## Install The GitHub Action

Use the action when a repository should pick up GitHub issues, run an agent, and
open reviewable pull requests. The copyable four-step setup - create the
`AGENT` label, add the workflow, add provider credentials, and label an issue -
lives in the [GitHub Action guide](github-action.md).

Reusable prompts can live under `.a3/prompts/`. Issue-specific runs can use
`.a3/prompts/issue-agent.md` so each generated PR body can describe the exact
change. See the [GitHub Action guide](github-action.md) for the full input
reference and optional agent o11y capture.

## Go API

```sh
go get github.com/grafana/a3
go get github.com/grafana/a3/pkg/a3/ai-ui
```

```go
client := a3.New()
defer client.Close()

result, err := client.Ask(ctx, a3.Request{
	Provider: a3.Codex,
	Prompt:   "Summarize this repository.",
})
```

The primary package is `github.com/grafana/a3`. Its main types are `Client`,
`Request`, `Conversation`, `Result`, and `StreamEvent`. Start with
`client.Ask` for one-shot prompts, use `Client.Start`
when you need `Stream(ctx)`, `Input()` writes, or `Stop(ctx, force)`, and use
`Client.StartCommand` when another integration supplies the exact command but
still needs A3 lifecycle ownership. Attach `Hook` callbacks for
logging, metrics, or telemetry.

Put a worker or semaphore limit around `Start` for bounded batches, and use
`EncodeContinuation` when a later request should resume a provider session. See
the [Go API guide](go-api.md) for streaming and batch examples,
[API and lifecycle](api-lifecycle.md) for complete lifecycle details, or browse
the [generated Go API reference](go/index.html) for every exported package
symbol.

The `github.com/grafana/a3/pkg/a3/ai-ui` package connects an A3 conversation to the
Vercel AI SDK `UIMessage` protocol. Its HTTP handler accepts
`DefaultChatTransport` requests and streams responses directly to `useChat`.
See the [package guide](../pkg/a3/ai-ui/README.md) and
[complete browser example](../exp/examples/ai-ui/).

## CLI Usage

```sh
go install ./cmd/a3
go install ./cmd/a3-testecho
```

```sh
a3 ask --provider codex "Summarize this repository."
a3 run --provider claude "Help me refactor this package."
```

`ask` runs non-interactive and streams provider output; `run` starts an
interactive session. Pi uses one JSONL RPC subprocess for the initial prompt and later input writes, and a3 captures
the Pi session ID after input is closed so a later request can resume it.
`a3-testecho` is a deterministic test helper for local lifecycle checks without
a real agent CLI. The [Local CLI guide](cli-usage.md) covers installation, Pi
sessions, and provider logs in full.

## Providers

Each provider authenticates with its own CLI credentials. Follow the third-party
auth docs to sign in or supply an API key before a run:

- Claude: [Claude Code setup](https://docs.claude.com/en/docs/claude-code/setup)
  (`ANTHROPIC_API_KEY`)
- Codex: [Codex CLI auth](https://github.com/openai/codex) (OpenAI CLI login or
  `OPENAI_API_KEY`)
- Gemini: [Gemini CLI auth](https://github.com/google-gemini/gemini-cli)
- Cursor: [Cursor CLI auth](https://docs.cursor.com/en/cli/reference/authentication)
  (`CURSOR_API_KEY`)
- Qwen: [Qwen Code auth](https://github.com/QwenLM/qwen-code)
- opencode: [opencode auth](https://opencode.ai/docs/providers/)
- Pi: [Pi provider auth](https://pi.dev/docs/latest/providers); credentials come
  from the backing model provider selected through Pi.

`A3_CLAUDE_BIN`, `A3_CODEX_BIN`, `A3_GEMINI_BIN`, `A3_CURSOR_BIN`, `A3_QWEN_BIN`,
`A3_OPENCODE_BIN`, `A3_PI_BIN`, or `A3_TESTECHO_BIN` when a provider binary is
not on the default path.

To record Grafana Agent Observability telemetry from Go, register the
`pkg/instrumentation/agento11y` hook with `a3.WithHook`; see the
[Go API guide](go-api.md#agent-observability).

## Focused References

- [API and lifecycle](api-lifecycle.md): `Client`, `Request`, `Conversation`,
  streams, input, results, lifecycle hooks, conversations, and cancellation.
- [Migration guide](migration.md): breaking API and configuration changes after
  `v0.2.1`.
- [Development and testing](development.md): test-first workflow, local
  commands, integration helpers, and doc conventions.
- [Vercel AI SDK adapter](../pkg/a3/ai-ui/README.md): serve A3 responses to
  `useChat` through `DefaultChatTransport`.

Run the test suite with `go test ./...`.
