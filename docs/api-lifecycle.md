---
title: API And Lifecycle
---

The public package is `github.com/grafana/a3`. Its central model is an
independent `Conversation` started by a `Client`.

## Client

`a3.New` returns a client. The client owns every conversation it starts;
`Close` tears down any conversations it is still tracking and permanently
closes the client. `Close` is idempotent, so `defer client.Close()` is the usual
pattern. Any later `Start`, `StartCommand`, or `Ask` call returns
`a3.ErrClientClosed`.

Create a client with defaults:

```go
client := a3.New()
defer client.Close()
```

Set an explicit state directory:

```go
client := a3.New(a3.WithStateDir("/tmp/a3-state"))
defer client.Close()
```

Attach lifecycle consumers with `a3.WithConversationHooks`:

```go
hooks := func(ctx context.Context, event a3.ConversationLifecycleEvent) context.Context {
	switch event.Kind {
	case a3.ConversationLifecycleStarted:
		return context.WithValue(ctx, startedKey{}, event.Started.ID)
	case a3.ConversationLifecycleActivity:
		metrics.Record(event.Activity.Type)
	case a3.ConversationLifecycleFinished:
		logger.InfoContext(ctx, "conversation finished", "id", event.Finished.ID)
	}
	return ctx
}

client := a3.New(a3.WithConversationHooks(hooks))
defer client.Close()
```

`ConversationHooks` is one provider-neutral function type for best-effort
consumers such as logging, metrics, or telemetry. Its event kind is `started`,
`activity`, or `finished`; the matching `Started`, `Activity`, or `Finished`
payload is populated. A startup failure returns directly from `Start` and does
not call the hooks. A3 passes the context returned by each invocation to that
same callback for its next event, allowing optional per-conversation state.
Returning nil preserves the incoming context. Callbacks are isolated from
panics and from other registered callbacks.

`WithConversationHooks` is additive, so callers can pass it more than once.
Each registration receives and advances its own context. Activity payloads
include raw stdout and stderr records; the normalized conversation lifecycle is
also available through `Conversation.Stream` as described below.

## Request

`a3.Request` describes one provider invocation:

```go
req := a3.Request{
	Provider:     a3.Codex,
	Model:        "gpt-5.5",
	Sandbox:      a3.SandboxWorkspaceWrite,
	Prompt:       "Summarize this repository.",
	ConversationRefs: refs,
	Env:          []string{"EXAMPLE=1"},
	OutputLogDir: "/tmp/a3-agent-logs",
}
```

Key fields:

| Field | Purpose |
| --- | --- |
| `Name` | Optional human-readable name persisted with conversation state. |
| `Provider` | One of `claude`, `codex`, `gemini`, `cursor`, `qwen`, `opencode`, `pi`, or `testecho`. |
| `Model` | Provider model name. Empty uses the provider default. |
| `Sandbox` | Typed Codex sandbox policy: `SandboxReadOnly`, `SandboxWorkspaceWrite`, or `SandboxDangerFullAccess`. Empty uses the Codex default. |
| `Prompt` | Initial prompt or one-shot input. |
| `Workdir` | Provider subprocess working directory. |
| `CommandPath` | Optional provider executable override. |
| `ConversationRefs` | Encoded per-provider continuation references used to resume a request. |
| `ExtraArgs` | Native provider arguments not represented by a managed `Request` field. |
| `Env` | Extra environment entries appended to the subprocess environment. |
| `OutputLogDir` | Optional directory for timestamped stdout and stderr logs. |
| `Instrumenter` | Optional vendor-neutral command instrumentation immediately before process launch. |

### Process instrumentation

`Request.Instrumenter` implements the one-method interface from
`github.com/grafana/a3/pkg/instrumentation`:

```go
type Instrumenter interface {
	Instrument(context.Context, proc.Command) (proc.Command, error)
}
```

A3 calls it once after building the provider command and before starting the
child. Implementations can wrap the executable or add environment entries. The
returned command is snapshotted before launch. If instrumentation fails,
`Start` returns the error and does not launch or track a process.

Grafana Agent Observability is kept outside the core package in
`github.com/grafana/a3/pkg/instrumentation/grafana`:

```go
request.Instrumenter = grafanainstrumentation.New(
	grafanainstrumentation.Config{
		Agent: "claude",
		Tags:  []string{"project=a3"},
	},
)
```

The instrumentation contract is only about process launch. It does not receive
the provider-neutral `Conversation.Stream` or raw lifecycle callbacks.

## Provider Discovery

Use `a3.DiscoverProviders(ctx)` to inspect which supported production provider
CLIs are available before starting a conversation:

```go
providers, err := a3.DiscoverProviders(ctx)
if err != nil {
	return err
}
for _, provider := range providers {
	fmt.Println(provider.Provider, provider.Available, provider.Command, provider.Path)
}
```

Discovery returns Claude, Codex, Gemini, Cursor, Qwen, opencode, and Pi in stable
order. It does not include the test-only `testecho` provider. Missing
executables are returned with `Available` set to `false`; they do not fail the
whole call.

The checked command respects the same executable overrides used for conversation
startup: `A3_CLAUDE_BIN`, `A3_CODEX_BIN`, `A3_GEMINI_BIN`, `A3_CURSOR_BIN`, `A3_QWEN_BIN`,
`A3_OPENCODE_BIN`, and `A3_PI_BIN`.

## Start, Stream, Input, Wait

Use `Start` for streaming assistant text or interactive input:

```go
conversation, err := client.Start(ctx, a3.Request{
	Provider: a3.Pi,
	Prompt:   "Summarize this repository.",
})
if err != nil {
	return err
}

streamDone := make(chan struct{})
go func() {
	defer close(streamDone)
	for event := range conversation.Stream(ctx) {
		switch event := event.(type) {
		case a3.ConversationEvent:
			fmt.Printf("[%s] pid=%d pgid=%d exit=%d\n",
				event.State, event.PID, event.PGID, event.ExitCode)
		case a3.TextEvent:
			fmt.Print(event.Delta)
		case a3.ActivityEvent:
			fmt.Printf("[%s %s] %s @%d\n", event.Kind, event.Status, event.Label, event.TextOffset)
		}
	}
}()

input := conversation.Input()
if _, err := io.WriteString(input, "Focus on the public API."); err != nil {
	return err
}

if _, err := io.WriteString(input, "Call out migration risks."); err != nil {
	return err
}

if err := input.Close(); err != nil {
	return err
}

result, err := conversation.Wait(ctx)
<-streamDone
```

### Capabilities and agent interruption

Every conversation exposes a construction-time `ConversationSupport` snapshot through
`Conversation.Supports`. `Supports.Interrupt` reports provider-native agent
interruption, while `Supports.Input` reports whether A3 can deliver writes from
`Input()`. Treat the fields as read-only and operation errors as authoritative,
because lifecycle state can change after a capability check.

```go
if conversation.Supports.Interrupt {
	if err := conversation.InterruptAgent(ctx); err != nil {
		return err
	}
}
```

Native Codex and Pi conversations currently support `InterruptAgent(ctx)`. Codex
uses its app-server turn interrupt and Pi uses its RPC abort command; no raw
control byte is written to stdin. Other providers and every `StartCommand`
conversation return `ErrInterruptUnsupported`. A supported conversation that has not
started its provider-native turn may return `ErrInterruptUnavailable`, and
calling the method after the conversation has settled is harmless. Frontends should
enable an interrupt action only when `Supports.Interrupt` is true and the latest
lifecycle state is `running`.

Interruption asks the agent to end its active operation without directly
stopping the subprocess. Codex normally settles the interrupted turn and then
exits its managed runtime. Pi remains alive for later steering input. Use
`Stop(ctx, false)` or `Stop(ctx, true)` when the subprocess itself must end.

Consume `Stream(ctx)` concurrently when you also need to write input,
`Wait`, or `Stop`; ranging the stream inline blocks until the conversation is done.

`Stream(ctx)` yields ordered provider-neutral `StreamEvent` values. `ConversationEvent`
joins `TextEvent` and `ActivityEvent` as the third stream event, so the closed
interface has three provider-neutral event types. `TextEvent` contains the new
`Delta` and complete accumulated `Text`. `ActivityEvent` reuses a stable ID as
its status moves from running to completed, failed, or stopped. Its `TextOffset`
is a Unicode rune offset, so UIs can position activity among assistant text
without counting UTF-8 bytes.
`TextEvent.ID` identifies the provider's logical assistant part; plain stdout
fallback events use `stdout`.
Providers without native streaming still use the same API; a3 emits one or more
events from the output it can observe and closes the stream when the conversation is
done.

### Conversation lifecycle events

`ConversationEvent` is a complete lifecycle snapshot. Its ID, provider, and
`Supports` capability snapshot remain stable while its state follows one of
these paths:

```text
running → completed | failed | stopped
```

The fields have these values at each state:

| State | PID | PGID | ExitCode |
| --- | --- | --- | --- |
| `running` | actual | actual or `0` when unavailable | `-1` |
| `completed` | last known | last known | normally `0` |
| `failed` | last known | last known | provider exit code or `-1` |
| `stopped` | last known | last known | exit code or `-1` |

State and `ExitCode` are independent. A protocol or capture failure can have a
zero OS exit code, while a successful managed shutdown can have no available
exit code (`-1`). State is the authoritative outcome.

For an uncanceled `Stream(ctx)` subscription, the terminal `ConversationEvent` is the
final item before stream closure. A subscription whose context is canceled may
observe only a prefix. A3 emits this same lifecycle for every provider and
`StartCommand`; it does not depend on provider output parsing.

`Ask` is built on `Start` and `Wait`, so it generates the same internal
lifecycle events but returns only the `Result`; callers that need the events
should use `Start` and `Stream`. When startup fails, `Start` returns the error
directly; no `Conversation` exists and no `ConversationEvent` or hooks callback is
emitted.

Raw stdout and stderr capture accepts line-delimited records up to 16 MiB. A
scanner overflow or underlying stream read error is returned by `Wait`; complete
lines captured before the failure remain available in `Result`, but the conversation
is not reported as successful.

### Exact Commands

Use `StartCommand` when an integration already has the exact subprocess command
but still needs A3 to own its lifecycle. Exact commands use generic output
parsing and do not select a provider's managed native runtime:

```go
conversation, err := client.StartCommand(ctx, a3.Request{
	Provider: a3.Gemini,
	Prompt:   "Summarize this repository.",
}, a3.CommandSpec{
	Path:    "/opt/custom-agent",
	Args:    []string{"--json"},
	Env:     []string{"EXAMPLE=1"},
	Workdir: repoDir,
})
if err != nil {
	return err
}
```

`StartCommand` launches the `CommandSpec` without rebuilding it or merging
`Request.CommandPath`, `Request.ExtraArgs`, `Request.Env`, or
`Request.Workdir`. `Request.Instrumenter` is the one command-affecting request
field: A3 applies it to the exact spec immediately before launch. The request
remains the source of provider and prompt metadata, generic structured-output
parsing, conversation state, and output logging policy. The returned `Conversation`
uses the same callbacks, state tracking, input, stream, stop, wait, and cleanup
path as `Start`.

`Input()` returns an `io.WriteCloser` for provider input. Pi interprets each
write as a steering prompt. Codex app-server owns its protocol stdin, so Codex
input writes return an error; supply the initial prompt in `Request.Prompt`.
Other providers and exact commands receive newline-normalized stdin when their
CLI supports it. `Close` marks provider input complete without stopping the
conversation. `Wait` blocks until the underlying provider command exits or the
context is canceled and returns the final `Result`. A canceled wait does not
stop the conversation; call `Stop(ctx, false)` or `Stop(ctx, true)` explicitly.

## Ask

Use `Ask` for a one-shot request:

```go
result, err := client.Ask(ctx, a3.Request{
	Provider: a3.Codex,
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
returns the session ID in `Result.ConversationRefs`.
Select Pi's backing provider with `ExtraArgs: []string{"--provider",
"anthropic"}` and its backing model with `Model: "claude-sonnet-4-5"`;
authentication comes from that backing provider.

## Concurrency

`Start` and `StartCommand` launch immediately. The client has no queue,
concurrency limit, retry policy, or admission cap; applications own those
choices and can place a semaphore or worker pool around `Start`. The
[Go API guide](go-api.md#run-batches) includes a bounded batch example.

Startup failures return directly from `Start`. Canceling the context passed to
`Start` stops the running conversation, while canceling a `Wait` or `Stream` context
only detaches that waiter or subscriber. `Request.ConversationRefs` and optional
`Request.Name` remain attached to each independently started conversation. The CLI
owns a three-conversation limit when `a3 ask` receives multiple prompt files.

## Result

`a3.Result` contains:

| Field | Purpose |
| --- | --- |
| `ID` | A3-generated conversation identifier like `a3-conversation-YYYYMMDDTHHMMSS-xxxxxxxxxxxx`, where the timestamp is UTC and the suffix is 12 lowercase hex characters. |
| `Provider` | Provider used by the conversation. |
| `Message` | Provider-neutral assistant response assembled from `Stream`. |
| `Output` | Captured stdout with line endings. |
| `Stderr` | Captured stderr with line endings. |
| `ExitCode` | Provider exit code, or `-1` when unavailable. |
| `ConversationRefs` | Provider continuation references after the conversation. |
| `StartedAt` | Time the provider subprocess started. |
| `FinishedAt` | Time the conversation finished. |
| `Duration` | Elapsed time from `StartedAt` to `FinishedAt`. |
| `OutputLogPaths` | Output log file paths by stream when output logging is enabled. |

When `Request.OutputLogDir` is set, a3 records provider stdout and stderr to
timestamped files and returns their paths in `Result.OutputLogPaths`. The CLI
prints those paths after the run so raw provider output can be inspected outside
the terminal log. For Pi, the stdout log contains raw RPC JSONL, including
messages, tool calls and results, and extension payloads; treat it as sensitive
transcript data even though `Result.Message` contains normalized assistant
text.

## Conversation Lifecycle Metadata

`ConversationInfo` is the `Started` payload in a
`ConversationLifecycleEvent` and the shape persisted for `a3 conversations`.
It includes the conversation identifier, task name, provider, workdir,
subprocess IDs, status, continuation references, and start/update timestamps.

Safe capture fields include:

| Field | Meaning |
| --- | --- |
| `ModelName` | Explicit model name selected by `Request.Model` (or identifiable exact-command arguments). |
| `CommandPath` | Provider executable path used for the underlying subprocess. |
| `CommandArgCount` | Count of provider command arguments, without storing the full argument list. |
| `OutputLogDir` | Directory requested for stdout/stderr log files, delivered to callbacks but not persisted in conversation state. |

The prompt is available to local callbacks for explicit opt-in uses, but it is
not persisted in conversation state. Full provider arguments and environment
values are not stored in `ConversationInfo`; a3 records the command path and argument
count instead.

## Stop

Use one context-aware method for graceful and forceful termination:

```go
stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
err := conversation.Stop(stopCtx, false)
cancel()
if errors.Is(err, context.DeadlineExceeded) {
	err = conversation.Stop(context.Background(), true)
}
if err != nil {
	return err
}
```

`Stop(ctx, false)` requests graceful process-group termination and waits for the
conversation to settle. `Stop(ctx, true)` forces termination and waits. The
context bounds that wait. A completed conversation returns nil. Otherwise the error
reports a failed signal or kill request, or the context error. The agent's
eventual non-zero exit status is returned by `Wait`, not `Stop`. The CLI maps
the same behavior to interrupts: first Ctrl+C starts graceful shutdown, second
Ctrl+C forces the conversation to quit.

## Conversation References

`ConversationRefs` bundles provider-specific session references as a base64url
query string:

```go
id := a3.EncodeConversationRefs(map[string]string{
	"codex": "codex-session-id",
})

codexID, err := id.Get(a3.Codex)
```

`WithProvider` updates one provider value while preserving the others:

```go
next, err := id.WithProvider(a3.Claude, "claude-session-id")
```
