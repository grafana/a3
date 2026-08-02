# a3

`github.com/grafana/a3/pkg/a3` is the public Go package behind a3. It runs CLI
coding agents — Claude, Codex, Gemini, Qwen, opencode, and Pi — as child processes
and gives you one small, uniform API to start them, stream their output, manage
their lifecycle, and run batches of them concurrently.

> **Experimental.** a3 is an early greenfield experiment. APIs, flags, and
> provider behavior change as the implementation evolves. Pin a version and
> expect breaking changes.

## Overview

`github.com/grafana/a3/pkg/a3` hides the per-provider command line behind a
single `Request`. You
say which `Provider` to run and what `Prompt` to send; a3 builds the right
command, launches the process, and reports back through a `Result` or a live
assistant stream. Everything else — concurrency limits, run state on disk, lifecycle
hooks, conversation resumption — is layered on top of that core.

Reach for this package when you want to drive coding agents from Go rather than
by hand on the command line: one-shot prompts, long interactive sessions, or
fan-out batches of independent prompts with bounded concurrency.

A few ideas anchor the rest of this document:

- **`Client`** owns process tracking, the concurrency limit, and cleanup.
- **`Request`** describes one agent invocation in a provider-independent way.
- **`Process`** is a single live invocation you can stream, write input to, wait on, and stop.
- **`Result`** is the final outcome once a process has exited.
- **`Pool`** queues many independent requests and runs them under the client's
  concurrency limit.

The high-level usage below gets you running; the [core types](#core-types) and
[detailed topics](#detailed-topics) sections explain each piece in depth.

## Quick start

Install the package:

```sh
go get github.com/grafana/a3/pkg/a3
```

Run a one-shot prompt with `client.Ask` and read the assistant message:

```go
client, cleanup := a3.NewClient()
defer cleanup()

result, err := client.Ask(ctx, a3.Request{
	Provider: a3.ProviderClaude,
	Prompt:   "Summarize this repository.",
})
if err != nil {
	log.Fatal(err)
}
fmt.Print(result.Message)
```

`NewClient` returns the client and a `cleanup` function. Always `defer cleanup()`
— it tears down every subprocess the client is still tracking and permanently
closes the client. Later starts return `ErrClientClosed`. Cleanup is idempotent.

## Core types

### Client

`NewClient(opts ...Option)` builds a `Client` and a `cleanup` function. The
client tracks every process it starts, enforces a concurrency cap (default 3), and
fans lifecycle callbacks out to any registered handlers. Useful options:

- `WithMaxConcurrent(n)` caps how many provider subprocesses run at once.
  `n <= 0` means unlimited. The default is 3.
- `WithStateDir(dir)` controls where process metadata is written.
- `WithHandler(h)` registers a best-effort lifecycle handler. It is additive,
  so call it more than once to attach several handlers.
- `WithOutputRetention(false)` disables raw result capture, stdout/stderr event
  queue payloads, and provider-neutral stream replay state while synchronously
  preserving lifecycle handler events. Use it for handler-only consumers that
  process long protocol streams incrementally.

### Request

`Request` describes one invocation independently of any provider's flags:

- `Provider` — one of `ProviderClaude`, `ProviderCodex`, `ProviderGemini`,
  `ProviderQwen`, `ProviderOpencode`, `ProviderPi`, or the test-only
  `ProviderTestEcho`.
- `Prompt` — the text sent to the agent.
- `Workdir` — working directory for the process; defaults to the current
  directory.
- `Conversation` — a `ConversationID` used to resume a prior provider session.
- `ExtraArgs`, `Env`, `CommandPath`, `OutputLogDir` — provider-native flags,
  environment, an explicit binary path, and a directory for captured logs.
- `O11y` — optional wrapping through an agent o11y launcher such as
  `grafana/agento11y`.

Pi requests use the CLI's JSONL RPC mode. `Client.Start` sends the initial
prompt, later `Process.Input` writes steer the active Pi session, and `Wait`
returns the session ID in `Result.Conversation`.

### Process and Result

`Client.Start` returns a `*Process`: a single live invocation. Use it when you
need more than a captured string:

- `Stream(ctx)` streams provider-neutral assistant `StreamEvent` values.
- `Input()` returns an `io.WriteCloser` for provider input.
- `Wait(ctx)` blocks until the process finishes and returns a `Result`.
- `Stop(false)` asks the process to stop; `Stop(true)` forces it.

Close the input writer to mark input complete without stopping the process.

```go
input := process.Input()
if _, err := io.WriteString(input, "first"); err != nil {
	return err
}
if err := input.Close(); err != nil {
	return err
}
```

Use `Client.StartCommand` when another integration must provide the exact
executable, arguments, environment additions, and workdir while retaining A3's
process lifecycle:

```go
process, err := client.StartCommand(ctx, a3.Request{
	Provider: a3.ProviderCodex,
	Prompt:   prompt,
}, a3.CommandSpec{
	Path:     "codex",
	Args:     []string{"app-server", "--stdio"},
	Workdir:  repoDir,
	RawStdio: true,
})
```

`StartCommand` does not call `BuildCommand` and does not merge command fields
from `Request`. The request still supplies provider-aware stream and protocol
behavior, lifecycle and result metadata, and output logging policy. Exact
commands share the same concurrency limit, handlers, input, stop, wait,
tracking, and cleanup behavior as `Start`.

Set `RawStdio` for byte-exact input and output. Raw stdout and stderr handler
events contain arbitrary chunks, retained results concatenate those chunks
without adding delimiters, and provider-neutral stream parsing is disabled.

Process IDs look like `a3-process-YYYYMMDDTHHMMSS-xxxxxxxxxxxx`, where the timestamp
is UTC and the suffix is 12 lowercase hex characters. Provider-native assistant
stream events use the logical stream ID `agent`; stdout fallback events use
`stdout`.

`Result` is the final outcome: `Message`, `Output`, `Stderr`, `ExitCode`, timing, the
`Conversation` to resume from, and `OutputLogPaths` when log capture is on. Pi
stdout log files contain raw RPC JSONL, including transcript and tool data, even
though `Result.Message` contains normalized assistant text.

`client.Ask` is the convenience wrapper around this lifecycle: it starts a process,
optionally sends the prompt on stdin, and waits for the `Result`.

### Pool

`NewPool(client)` queues independent requests and runs them through the client
at its configured concurrency. The client must have a finite
`WithMaxConcurrent` limit. Enqueue work and wait on each process:

```go
client, cleanup := a3.NewClient(a3.WithMaxConcurrent(4))
defer cleanup()

pool, err := a3.NewPool(client)
if err != nil {
	log.Fatal(err)
}
defer pool.Close()

process, err := pool.EnqueuePrompt(ctx, a3.Request{Provider: a3.ProviderCodex}, "Review main.go")
if err != nil {
	log.Fatal(err)
}
result, err := process.Wait(ctx)
```

Use `PoolProcess.Done()` with `PoolProcess.Wait()` when a batch can be handled in
completion order instead of submission order.

Pool process IDs look like `a3-pool-N`, where `N` is a pool-local decimal sequence.

Each pool process runs as its own independent agent call: the pool clears
`Request.Conversation` so processes never share provider context. `Enqueue` and
`EnqueuePrompt` return `ErrPoolQueueFull` when the waiting queue is full and
`ErrPoolClosed` after `Close`.

## Detailed topics

### Conversations

Provider sessions resume through an opaque `ConversationID`. Build one with
`EncodeConversation`, or read the one returned on a `Result` and pass it back in
the next `Request.Conversation` to continue where the agent left off.

### Process handlers

A `ProcessHandler` receives `Started`, `Event`, and `Finished` callbacks for
logging, metrics, or telemetry. Handlers are best-effort: panics are isolated
from the process, and `MultiHandler` fans callbacks out to several handlers at once.
Raw stdout, stderr, and lifecycle events are available to handlers rather than
through the `Process` control surface.

### Process state

The client records each process as JSON under its state directory. `ListProcesses` and
`ListTasks` read that state back — across processes — and `SignalProcess` stops a process
by id. Set `A3_STATE_DIR` to share process metadata across shells. Set
`A3_CLAUDE_BIN`, `A3_CODEX_BIN`, `A3_GEMINI_BIN`, `A3_QWEN_BIN`,
`A3_OPENCODE_BIN`, `A3_PI_BIN`, or `A3_TESTECHO_BIN` when a provider binary is
not on `PATH`.

## Related documentation

- [API and lifecycle](../../docs/api-lifecycle.md) — the full `Client`,
  `Request`, `Process`, `Pool`, and `Result` reference with lifecycle details.
- [Documentation home page](../../docs/index.md) — the project overview, CLI
  usage, and GitHub Action setup.
- [Repository README](../../README.md) — installing the GitHub Action and the
  local CLI.
