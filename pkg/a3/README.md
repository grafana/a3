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
command, launches the process, and reports back through a `Response` or a live
assistant stream. Everything else — concurrency limits, run state on disk, lifecycle
hooks, conversation resumption — is layered on top of that core.

Reach for this package when you want to drive coding agents from Go rather than
by hand on the command line: one-shot prompts, long interactive sessions, or
fan-out batches of independent prompts with bounded concurrency.

A few ideas anchor the rest of this document:

- **`Client`** owns process tracking, the concurrency limit, and cleanup.
- **`Request`** describes one agent invocation in a provider-independent way.
- **`Run`** is a single live invocation you can stream, message, wait on, and stop.
- **`Response`** is the final outcome once a run has exited.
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

response, err := client.Ask(ctx, a3.Request{
	Provider: a3.ProviderClaude,
	Prompt:   "Summarize this repository.",
})
if err != nil {
	log.Fatal(err)
}
fmt.Print(response.Message)
```

`NewClient` returns the client and a `cleanup` function. Always `defer cleanup()`
— it tears down every subprocess the client is still tracking, and it is safe to
call exactly once.

## Core types

### Client

`NewClient(opts ...Option)` builds a `Client` and a `cleanup` function. The
client tracks every run it starts, enforces a concurrency cap (default 3), and
fans lifecycle callbacks out to any registered handlers. Useful options:

- `WithMaxConcurrent(n)` caps how many provider subprocesses run at once.
  `n <= 0` means unlimited. The default is 3.
- `WithStateDir(dir)` controls where run metadata is written.
- `WithRunHandler(h)` registers a best-effort lifecycle handler. It is additive,
  so call it more than once to attach several handlers.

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
- `O11y` — optional wrapping through an agent observability launcher such as
  `grafana/agento11y`.

Pi requests use the CLI's JSONL RPC mode. `Client.Start` sends the initial
prompt, later `Run.Send` calls steer the active Pi session, and `Wait` returns
the session ID in `Response.Conversation`.

### Run and Response

`Client.Start` returns a `*Run`: a single live invocation. Use it when you need
more than a captured string:

- `Stream(ctx)` streams provider-neutral assistant `StreamEvent` values.
- `Events()` streams raw process `Event` values (`started`, `stdout`, `stderr`, `exit`).
- `Send(ctx, Message{...})` writes input; `More` keeps the input stream open.
- `Wait(ctx)` blocks until the run finishes and returns a `Response`.
- `Stop(false)` asks the process to stop; `Stop(true)` forces it.

Send `Message{}` to mark input complete without adding text.

Run IDs are durable strings with an `a3-job-` prefix. Provider-native assistant
stream events use the logical stream ID `agent`; stdout fallback events use
`stdout`.

`Response` is the final outcome: `Message`, `Output`, `Stderr`, `ExitCode`, timing, the
`Conversation` to resume from, and `OutputLogPaths` when log capture is on. Pi
stdout log files contain raw RPC JSONL, including transcript and tool data, even
though `Response.Message` contains normalized assistant text.

`client.Ask` is the convenience wrapper around this lifecycle: it starts a run,
optionally sends the prompt on stdin, and waits for the `Response`.

### Pool

`NewPool(client)` queues independent requests and runs them through the client
at its configured concurrency. The client must have a finite
`WithMaxConcurrent` limit. Enqueue work and wait on each job:

```go
client, cleanup := a3.NewClient(a3.WithMaxConcurrent(4))
defer cleanup()

pool, err := a3.NewPool(client)
if err != nil {
	log.Fatal(err)
}
defer pool.Close()

job, err := pool.EnqueuePrompt(ctx, a3.Request{Provider: a3.ProviderCodex}, "Review main.go")
if err != nil {
	log.Fatal(err)
}
result, err := job.Wait(ctx)
```

Use `PoolJob.Done()` with `PoolJob.Wait()` when a batch can be handled in
completion order instead of submission order.

Pool job IDs are pool-local strings with an `a3-pool-` prefix.

Each pool job runs as its own independent agent call: the pool clears
`Request.Conversation` so jobs never share provider context. `Enqueue` and
`EnqueuePrompt` return `ErrPoolQueueFull` when the waiting queue is full and
`ErrPoolClosed` after `Close`.

## Detailed topics

### Conversations

Provider sessions resume through an opaque `ConversationID`. Build one with
`EncodeConversation`, or read the one returned on a `Result` and pass it back in
the next `Request.Conversation` to continue where the agent left off.

### Run handlers

A `RunHandler` receives `RunStarted`, `RunEvent`, and `RunFinished` callbacks for
logging, metrics, or telemetry. Handlers are best-effort: panics are isolated
from the run, and `MultiHandler` fans callbacks out to several handlers at once.

### Run state and processes

The client records each run as JSON under its state directory. `ListRuns` and
`ListTasks` read that state back — across processes — and `SignalRun` stops a run
by id. Set `A3_STATE_DIR` to share run metadata across shells. Set
`A3_CLAUDE_BIN`, `A3_CODEX_BIN`, `A3_GEMINI_BIN`, `A3_QWEN_BIN`,
`A3_OPENCODE_BIN`, `A3_PI_BIN`, or `A3_TESTECHO_BIN` when a provider binary is
not on `PATH`.

## Related documentation

- [API and lifecycle](../../docs/api-lifecycle.md) — the full `Client`,
  `Request`, `Run`, `Pool`, and `Result` reference with lifecycle details.
- [Documentation home page](../../docs/index.md) — the project overview, CLI
  usage, and GitHub Action setup.
- [Repository README](../../README.md) — installing the GitHub Action and the
  local CLI.
