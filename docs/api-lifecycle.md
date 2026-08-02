---
title: API And Lifecycle
---

The public package is `github.com/grafana/a3/pkg/a3`. Its central model is an
independent `Process` started by a `Client`.

## Client

`a3.NewClient` returns the client and a cleanup function. The client owns the
lifecycle of every subprocess it starts; calling cleanup tears down any runs it
is still tracking and permanently closes the client. The cleanup function is
idempotent, so `defer cleanup()` is the usual pattern. Any later `Start`,
`StartCommand`, `StartTask`, or `Ask` call returns `a3.ErrClientClosed`.

Create a client with defaults:

```go
client, cleanup := a3.NewClient()
defer cleanup()
```

Set an explicit state directory:

```go
client, cleanup := a3.NewClient(a3.WithStateDir("/tmp/a3-state"))
defer cleanup()
```

Tests can inject a process runner with `a3.WithProcessRunner`.

Attach lifecycle consumers with `a3.WithHandler`:

```go
client, cleanup := a3.NewClient(a3.WithHandler(handler))
defer cleanup()
```

`ProcessHandler` is a small provider-neutral hook for best-effort consumers such as
logging, metrics, or telemetry. It receives `Started`, `Event`, and
`Finished` callbacks for each process. `Started` may return a context that is
passed to the later callbacks for that same process. `WithHandler` is additive,
so callers can pass it more than once to notify multiple handlers.
Raw stdout, stderr, and lifecycle events are available to handlers rather than
through the `Process` control surface.

## Request

`a3.Request` describes one provider invocation:

```go
req := a3.Request{
	Provider:     a3.ProviderCodex,
	Prompt:       "Summarize this repository.",
	Conversation: conversationID,
	ExtraArgs:    []string{"--model", "gpt-5.5"},
	Env:          []string{"EXAMPLE=1"},
	OutputLogDir: "/tmp/a3-agent-logs",
}
```

Key fields:

| Field | Purpose |
| --- | --- |
| `Provider` | One of `claude`, `codex`, `gemini`, `qwen`, `opencode`, `pi`, or `testecho`. |
| `Prompt` | Initial prompt or one-shot input. |
| `Workdir` | Provider process working directory. |
| `Conversation` | Encoded provider session values. |
| `ExtraArgs` | Native provider arguments appended after A3 command construction. |
| `Env` | Extra environment entries appended to the process environment. |
| `OutputLogDir` | Optional directory for timestamped stdout and stderr logs. |
| `O11y` | Optional launcher wrapping for agent o11y capture. |
| `TestEchoMode` | Test-only mode for the `testecho` provider. |

## Provider Discovery

Use `a3.DiscoverProviders(ctx)` to inspect which supported production provider
CLIs are available before starting a process:

```go
providers, err := a3.DiscoverProviders(ctx)
if err != nil {
	return err
}
for _, provider := range providers {
	fmt.Println(provider.Provider, provider.Available, provider.Command, provider.Path)
}
```

Discovery returns Claude, Codex, Gemini, Qwen, opencode, and Pi in stable
order. It does not include the test-only `testecho` provider. Missing
executables are returned with `Available` set to `false`; they do not fail the
whole call.

The checked command respects the same executable overrides used for process
startup: `A3_CLAUDE_BIN`, `A3_CODEX_BIN`, `A3_GEMINI_BIN`, `A3_QWEN_BIN`,
`A3_OPENCODE_BIN`, and `A3_PI_BIN`.

## Start, Stream, Input, Wait

Use `Start` for streaming assistant text or interactive input:

```go
process, err := client.Start(ctx, a3.Request{
	Provider: a3.ProviderCodex,
	Prompt:   "Summarize this repository.",
})
if err != nil {
	return err
}

streamDone := make(chan struct{})
go func() {
	defer close(streamDone)
	for event := range process.Stream(ctx) {
		fmt.Print(event.Delta)
	}
}()

input := process.Input()
if _, err := io.WriteString(input, "Focus on the public API."); err != nil {
	return err
}

if _, err := io.WriteString(input, "Call out migration risks."); err != nil {
	return err
}

if err := input.Close(); err != nil {
	return err
}

result, err := process.Wait(ctx)
<-streamDone
```

Consume `Stream(ctx)` concurrently when you also need to write input,
`Wait`, or `Stop`; ranging the stream inline blocks until the process is done.

`Stream(ctx)` yields provider-neutral `StreamEvent` values. `Delta` is the new
assistant text and `Text` is the complete assistant message accumulated so far.
Provider-native assistant events use the logical stream ID `agent`; plain
stdout fallback events use `stdout`.
Providers without native streaming still use the same API; a3 emits one or more
events from the output it can observe and closes the stream when the process is
done.

Raw stdout and stderr capture accepts line-delimited records up to 16 MiB. A
scanner overflow or underlying stream read error is returned by `Wait`; complete
lines captured before the failure remain available in `Result`, but the process
is not reported as successful. Exact commands can opt into `RawStdio` to use
arbitrary byte chunks instead, without a line-size limit.

### Exact Commands

Use `StartCommand` when an integration already has the exact subprocess command
but still needs A3 to own its lifecycle:

```go
process, err := client.StartCommand(ctx, a3.Request{
	Provider: a3.ProviderCodex,
	Prompt:   "Summarize this repository.",
}, a3.CommandSpec{
	Path:     "codex",
	Args:     []string{"app-server", "--stdio"},
	Env:      []string{"EXAMPLE=1"},
	Workdir:  repoDir,
	RawStdio: true,
})
if err != nil {
	return err
}
```

`StartCommand` launches the `CommandSpec` without calling `BuildCommand` or
merging `Request.CommandPath`, `Request.ExtraArgs`, `Request.Env`,
`Request.Workdir`, or `Request.O11y`. The request remains the source of provider
and prompt metadata, provider-aware stream and protocol behavior, conversation
state, and output logging policy. The returned `Process` uses the same
concurrency limit, handlers, state tracking, input, stream, stop, wait, and
cleanup path as `Start`.

`CommandSpec.RawStdio` preserves input, output, CRLF sequences, and partial
final records byte-for-byte. Stdout and stderr handler events contain arbitrary
chunks in `Event.Data`, and retained `Result.Output` and `Result.Stderr` contain
the exact concatenated bytes. Provider-neutral stream parsing is disabled for
raw commands because chunk boundaries do not imply protocol record boundaries.

Handler-only integrations can construct the client with
`WithOutputRetention(false)`. Handlers still synchronously receive every
lifecycle event, but A3 does not retain or enqueue stdout/stderr payloads and
does not build raw result or cumulative stream replay state. This keeps retained
memory bounded for consumers that parse long protocol streams as they arrive.

`Input()` returns an `io.WriteCloser` for provider input. `Write` writes
normalized input and leaves input open for later writes. `Close` marks provider
input complete without stopping the process. `Wait` blocks until the process
exits or the context is canceled and returns the final `Result`. A canceled wait
does not kill the process; call `Stop(false)` or `Stop(true)` to stop the
process. `Signal` forwards a specific signal to the process or process group.

## Ask

Use `Ask` for a one-shot request:

```go
result, err := client.Ask(ctx, a3.Request{
	Provider: a3.ProviderCodex,
	Prompt:   "Summarize this repository.",
})
if err != nil {
	return err
}

fmt.Print(result.Message)
```

`Ask` is layered on `Start` and `Wait`. For `testecho` echo mode it sends the
prompt through stdin, since that helper is designed to exercise stdin/stdout
behavior. Pi uses JSONL RPC: `Start` sends the initial prompt, later input
writes submit steering prompts, input `Close` marks input complete, and `Wait`
returns the session ID in `Result.Conversation`.
Select Pi's backing model provider with native arguments such as `ExtraArgs:
[]string{"--provider", "anthropic", "--model", "claude-sonnet-4-5"}`;
authentication comes from that backing provider.

## Pool

Use `Pool` to enqueue many independent prompts while keeping only the client's
configured maximum number of agents active:

```go
client, cleanup := a3.NewClient(a3.WithMaxConcurrent(4))
defer cleanup()

pool, err := a3.NewPool(client)
if err != nil {
	return err
}
defer pool.Close()

processes := make([]*a3.PoolProcess, 0, len(paths))
for _, path := range paths {
	process, err := pool.EnqueuePrompt(ctx, a3.Request{
		Provider: a3.ProviderCodex,
		Workdir:  repoDir,
	}, "Review "+path)
	if err != nil {
		return err
	}
	processes = append(processes, process)
}

for _, process := range processes {
	result, err := process.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Print(result.Output)
}
```

Waiting over the saved processes preserves submission order. If completion order is
enough, keep that policy in user code with `PoolProcess.Done`:

```go
type completedProcess struct {
	Process   *a3.PoolProcess
	Result a3.Result
	Err    error
}

func completedProcesses(ctx context.Context, processes ...*a3.PoolProcess) <-chan completedProcess {
	out := make(chan completedProcess, len(processes))

	var wg sync.WaitGroup
	wg.Add(len(processes))
	for _, process := range processes {
		go func(process *a3.PoolProcess) {
			defer wg.Done()
			select {
			case <-process.Done():
				result, err := process.Wait(context.Background())
				out <- completedProcess{Process: process, Result: result, Err: err}
			case <-ctx.Done():
			}
		}(process)
	}

	go func() {
		wg.Wait()
		close(out)
	}()
	return out
}
```

`Pool` uses `WithMaxConcurrent` as the active-agent concurrency knob. The
default client limit is 3. `Pool` rejects clients configured with unlimited
concurrency, because large queues need a finite active-agent cap.

A pool accepts up to `PoolMaxQueueSize` queued processes waiting behind active
workers. `PoolMaxQueueSize` is 1000.
`PoolProcess.ID()` returns a pool-local string like `a3-pool-N`, where `N` is a
decimal sequence starting at 1 for each pool. It is useful for correlating
queued work but is not persisted as process state.

Every pool process is independent: `Pool` copies submitted requests, clears `Request.Conversation`,
and never resumes provider context from another process.
When a process finishes or fails to start, its worker immediately claims the next
queued prompt.

`Enqueue` and `EnqueuePrompt` return `ErrPoolClosed` after `Close` has been
called. When the waiting queue is full, calls to `Enqueue` or `EnqueuePrompt`
return `ErrPoolQueueFull` immediately instead of blocking or starting another
agent. `PoolProcess.Wait` returns the provider result and error for that single
prompt; canceling the wait context does not cancel the process, but canceling the
context passed to `Enqueue` cancels the process before or during execution.

The CLI uses the same mechanism when `a3 ask` receives multiple prompt files:

```sh
a3 ask --provider codex --prompt-file prompts/a.md --prompt-file prompts/b.md
```

Repeated prompt files are independent agent calls. The CLI prints each result
when it finishes, so output order is not guaranteed.

## Result

`a3.Result` contains:

| Field | Purpose |
| --- | --- |
| `ID` | A3-generated process identifier like `a3-process-YYYYMMDDTHHMMSS-xxxxxxxxxxxx`, where the timestamp is UTC and the suffix is 12 lowercase hex characters. |
| `Provider` | Provider used by the process. |
| `Message` | Provider-neutral assistant response assembled from `Stream`. |
| `Output` | Captured stdout with line endings. |
| `Stderr` | Captured stderr with line endings. |
| `ExitCode` | Provider exit code, or `-1` when unavailable. |
| `Conversation` | Conversation ID for the request. |
| `StartedAt` | Time the provider process started. |
| `FinishedAt` | Time the process finished. |
| `Duration` | Elapsed time from `StartedAt` to `FinishedAt`. |
| `OutputLogPaths` | Output log file paths by stream when output logging is enabled. |

When `Request.OutputLogDir` is set, a3 records provider stdout and stderr to
timestamped files and returns their paths in `Result.OutputLogPaths`. The CLI
prints those paths after the run so raw provider output can be inspected outside
the terminal log. For Pi, the stdout log contains raw RPC JSONL, including
messages, tool calls and results, and extension payloads; treat it as sensitive
transcript data even though `Result.Message` contains normalized assistant
text.

## Process Lifecycle Metadata

`ProcessInfo` is the start payload delivered to `ProcessHandler.Started` and the
shape persisted for `a3 ps`/state listing. It includes process identifiers, task
name, provider, workdir, process IDs, status, conversation, and start/update
timestamps.

Safe capture fields include:

| Field | Meaning |
| --- | --- |
| `ModelName` | Explicit model name parsed from provider model arguments when a3 can identify one. |
| `CommandPath` | Provider executable path used for the process. |
| `CommandArgCount` | Count of provider command arguments, without storing the full argument list. |
| `OutputLogDir` | Directory requested for stdout/stderr log files, delivered to handlers but not persisted in process state. |

The prompt is available to in-process process handlers for explicit opt-in uses,
but it is not persisted in process state. Full provider arguments and environment
values are not stored in `ProcessInfo`; a3 records the command path and argument
count instead.

## Shutdown And Kill

Use `Stop` for the public API:

```go
if err := process.Stop(false); err != nil {
	return err
}

if err := process.Stop(true); err != nil {
	return err
}
```

`Stop(false)` sends the provider a graceful termination signal and waits for it
to exit. `Stop(true)` forces termination and waits for exit. A completed process
returns nil. Otherwise the error reports a failed signal or kill request. The
agent's eventual non-zero exit status is returned by `Wait` or `Err`, not
`Stop`. The CLI maps the same behavior to interrupts: first Ctrl+C starts
graceful shutdown, second Ctrl+C forces the process to quit.

`Shutdown` and `Kill` remain lower-level helpers for callers that need explicit
contexts:

```go
ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
defer cancel()

if err := process.Shutdown(ctx); err != nil {
	_ = process.Kill(context.Background())
}
```

`Shutdown` sends `SIGTERM` to the process group and waits for exit. `Kill` sends
`SIGKILL` and waits for exit.

## Conversations

Conversation IDs encode provider-specific session identifiers as base64url query
strings:

```go
id := a3.EncodeConversation(map[string]string{
	"codex": "codex-session-id",
})

codexID, err := id.Get(a3.ProviderCodex)
```

`WithProvider` updates one provider value while preserving the others:

```go
next, err := id.WithProvider(a3.ProviderClaude, "claude-session-id")
```
</content>
