# a3

`github.com/grafana/a3/pkg/a3` is the compatibility implementation package
behind the primary `github.com/grafana/a3` API. It runs CLI
coding agents — Claude, Codex, Gemini, Cursor, Qwen, opencode, and Pi — as child processes
and gives you one small, uniform API to enqueue them, stream their output, manage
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

- **`Client`** owns the process queue, concurrency limit, tracking, and cleanup.
- **`Request`** describes one agent invocation in a provider-independent way.
- **`Process`** is a single invocation you can stream, write input to, wait on, and stop.
- **`Result`** is the final outcome once a process has exited.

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
closes the client. Later enqueue calls return `ErrClientClosed`. Cleanup is idempotent.

## Core types

### Client

`NewClient(opts ...Option)` builds a `Client` and a `cleanup` function. The
client tracks every process it accepts, enforces a concurrency cap (default 3), and
fans lifecycle callbacks out to any registered handlers. Useful options:

- `WithMaxConcurrent(n)` caps how many provider subprocesses run at once.
  `n <= 0` means unlimited. The default is 3.
- `WithStateDir(dir)` controls where process metadata is written.
- `WithHandler(h)` registers a best-effort lifecycle handler. It is additive,
  so call it more than once to attach several handlers.

### Request

`Request` describes one invocation independently of any provider's flags:

- `Provider` — one of `ProviderClaude`, `ProviderCodex`, `ProviderGemini`, `ProviderCursor`,
  `ProviderQwen`, `ProviderOpencode`, `ProviderPi`, or the test-only
  `ProviderTestEcho`.
- `Name` — optional human-readable work name persisted with process state.
- `Model` — provider model name; empty uses the provider default.
- `Sandbox` — a typed Codex policy such as `SandboxWorkspaceWrite`; empty uses
  the Codex default.
- `Prompt` — the text sent to the agent.
- `Workdir` — working directory for the process; defaults to the current
  directory.
- `Conversation` — a `ConversationID` used to resume a prior provider session.
- `ExtraArgs`, `Env`, `CommandPath`, `OutputLogDir` — provider-native flags,
  environment, an explicit binary path, and a directory for captured logs.
- `O11y` — optional wrapping through an agent o11y launcher such as
  `grafana/agento11y`.

Pi requests use the CLI's JSONL RPC mode. `Client.Enqueue` sends the initial
prompt, later `Process.Input` writes steer the active Pi session, and `Wait`
returns the session ID in `Result.Conversation`.

### Process and Result

`Client.Enqueue` returns a `*Process`: a single invocation. Use it when you
need more than a captured string:

- `Stream(ctx)` streams provider-neutral assistant `StreamEvent` values.
- `Input()` returns an `io.WriteCloser` for provider input.
- `Supports` reports which optional process operations are implemented.
- `InterruptAgent(ctx)` interrupts a supported active agent turn.
- `Wait(ctx)` blocks until the process finishes and returns a `Result`.
- `Stop(ctx, false)` asks the process to stop; `Stop(ctx, true)` forces it. The
  context bounds how long the caller waits.

Close the input writer to mark input complete without stopping the process.
Pi interprets each write as a steering prompt. Codex app-server owns its
protocol stdin, so Codex input writes return an error; put its initial prompt in
`Request.Prompt`. Other providers and exact commands receive normalized stdin
when their CLI supports it.

```go
input := process.Input()
if _, err := io.WriteString(input, "first"); err != nil {
	return err
}
if err := input.Close(); err != nil {
	return err
}
```

`Process.Supports` is fixed when the process is enqueued. Check
`process.Supports.Interrupt` before offering an interrupt control, then call the
operation and handle its error as authoritative:

```go
if process.Supports.Interrupt {
	if err := process.InterruptAgent(ctx); err != nil {
		return err
	}
}
```

Native Codex and Pi processes support agent interruption through their
protocols. Other providers and every `EnqueueCommand` process return
`ErrInterruptUnsupported`; a supported process that is still queued returns
`ErrInterruptUnavailable`. Interruption targets the active agent operation, not
arbitrary keyboard input: Codex settles its interrupted turn, while Pi remains
available for later `Input` writes. Use `Stop` when the process itself must end.
`process.Supports.Input` reports whether A3 can deliver public writes; it is
false for managed Codex and true for the current stdin and Pi transports.

Use `Client.EnqueueCommand` when another integration must provide the exact
executable, arguments, environment additions, and workdir while retaining A3's
process lifecycle. Exact commands use generic output parsing and do not select
a provider's managed native runtime:

```go
process, err := client.EnqueueCommand(ctx, a3.Request{
	Provider: a3.ProviderGemini,
	Prompt:   prompt,
}, a3.CommandSpec{
	Path:    "/opt/custom-agent",
	Args:    []string{"--json"},
	Workdir: repoDir,
})
```

`EnqueueCommand` does not rebuild the command or merge command fields from
`Request`. The request still supplies generic structured-output parsing,
lifecycle and result metadata, and output logging policy. Exact
commands share the same concurrency limit, handlers, input, stop, wait,
tracking, and cleanup behavior as `Enqueue`.

Process IDs look like `a3-process-YYYYMMDDTHHMMSS-xxxxxxxxxxxx`, where the timestamp
is UTC and the suffix is 12 lowercase hex characters. The ordered stream has
three event types: `ProcessEvent` reports queued, running, and terminal process
state; `TextEvent` reports assistant text; and `ActivityEvent` reports coding
work. For an uncanceled subscriber, the terminal event is last before the
stream closes. `TextEvent.ID` identifies the provider's logical assistant part;
plain stdout fallback uses `stdout`.

The shared scheduler emits `ProcessEvent` for every provider and exact command.
Each event carries the same `ProcessSupport` snapshot as `Process.Supports`, so
stream consumers do not need the live process pointer to render controls.
Its PID and PGID are zero while queued and hold the last-known child identifiers
after startup. State is authoritative: it remains independent from the OS exit
code when startup, protocol, capture, or managed-shutdown behavior has no useful
code.

`Result` is the final outcome: `Message`, `Output`, `Stderr`, `ExitCode`, timing, the
`Conversation` to resume from, and `OutputLogPaths` when log capture is on. Pi
stdout log files contain raw RPC JSONL, including transcript and tool data, even
though `Result.Message` contains normalized assistant text.

`client.Ask` is the convenience wrapper around this lifecycle: it enqueues a
process, completes provider input, and waits for the `Result`. The same internal
process events are generated, but `Ask` returns only the result; use `Enqueue`
and `Stream` when the caller needs lifecycle events.

### Client queue

Every request enters the client's FIFO queue. Configure its active process
limit once, enqueue each request, and wait on the returned durable process:

```go
client, cleanup := a3.NewClient(a3.WithMaxConcurrent(4))
defer cleanup()

process, err := client.Enqueue(ctx, a3.Request{
	Provider: a3.ProviderCodex,
	Prompt:   "Review main.go",
})
if err != nil {
	log.Fatal(err)
}
result, err := process.Wait(ctx)
```

Enqueue returns immediately, including while the process is waiting. Each
process receives its final durable ID at admission. Requests retain their
conversation state; pass an empty `Conversation` when a batch should start
independent sessions. `Enqueue` returns `ErrQueueFull` when 1000 processes are
already waiting behind active work.

## Detailed topics

### Conversations

Provider sessions resume through an opaque `ConversationID`. Build one with
`EncodeConversation`, or read the one returned on a `Result` and pass it back in
the next `Request.Conversation` to continue where the agent left off.

### Process handlers

A `ProcessHandler` receives `Started`, `Event`, and `Finished` callbacks for
logging, metrics, or telemetry. Handlers are best-effort: panics are isolated
from the process. Register multiple handlers by passing `WithHandler` more than
once.
Handler `Event` callbacks expose raw stdout and stderr records; the normalized
process lifecycle is available from `Process.Stream` as `ProcessEvent` values.

### Process state

The client records each process as JSON under its state directory. `ListProcesses`
reads that state back across processes, and `SignalProcess` stops a process
by id. Set `A3_STATE_DIR` to share process metadata across shells. Set
`A3_CLAUDE_BIN`, `A3_CODEX_BIN`, `A3_GEMINI_BIN`, `A3_CURSOR_BIN`, `A3_QWEN_BIN`,
`A3_OPENCODE_BIN`, `A3_PI_BIN`, or `A3_TESTECHO_BIN` when a provider binary is
not on `PATH`.

## Related documentation

- [API and lifecycle](../../docs/api-lifecycle.md) — the full `Client`,
  `Request`, `Process`, and `Result` reference with lifecycle details.
- [Documentation home page](../../docs/index.md) — the project overview, CLI
  usage, and GitHub Action setup.
- [Go API guide](../../docs/go-api.md) — runnable streaming and batch examples
  for this package.
- [GitHub Action](../../docs/github-action.md) and
  [Local CLI](../../docs/cli-usage.md) — the other ways to run a3.
- [Repository README](../../README.md) — the project overview and its use cases.
