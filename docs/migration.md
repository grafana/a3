---
title: Migration Guide
---

This guide covers the breaking Go API and task configuration changes after `v0.2.1`.
The current development API intentionally does not preserve the old entry points.

## Primary import and client lifecycle

The primary package now uses the module root, and its constructor, cleanup, and
provider names are shorter:

```go
import "github.com/grafana/a3"

client := a3.New()
defer client.Close()

result, err := client.Ask(ctx, a3.Request{
	Provider: a3.Codex,
	Prompt:   "Summarize this repository.",
})
```

The former `github.com/grafana/a3/pkg/a3` package was removed in `v0.8.0` when
its implementation moved to the module root. Update imports to
`github.com/grafana/a3`; request, process, event, and result behavior is
otherwise unchanged.

## One client-owned queue

`Client.Enqueue` replaces `Client.Start`.
`Client.EnqueueCommand` replaces `Client.StartCommand`.
Every provider-built request and exact command now enters the
same client-owned FIFO queue. Configure its active-process limit once with
`WithMaxConcurrent`; `Enqueue` returns a durable `Process` immediately even when that
process is waiting for a slot.

`Pool`, `PoolProcess`, `NewPool`, and the separate task-process API were removed.
For a batch, call `Enqueue` once per independent request and wait on the returned
processes. `Request.Name` labels persisted work when an application needs a
human-readable name. The task-file and CI use case remains:
`a3 task run` remains supported and uses the same client queue.

```go
client := a3.New(a3.WithMaxConcurrent(4))
defer client.Close()

process, err := client.Enqueue(ctx, a3.Request{
	Provider: a3.Codex,
	Prompt:   "Summarize this repository.",
})
if err != nil {
	return err
}
result, err := process.Wait(ctx)
if err != nil {
	return err
}
fmt.Print(result.Message)
```

Canceling the context passed to `Enqueue` cancels that queued or running
process. Canceling a context passed to `Wait` or `Stream` detaches only that
waiter or subscriber.

## One ordered process stream

Each process exposes one ordered `Process.Stream`. It yields the closed
`StreamEvent` interface, which now has three concrete implementations:
`ProcessEvent`, `TextEvent`, and `ActivityEvent`. Consume them with a type
switch:

```go
for event := range process.Stream(ctx) {
	switch event := event.(type) {
	case a3.ProcessEvent:
		fmt.Printf("[%s] pid=%d pgid=%d exit=%d\n",
			event.State, event.PID, event.PGID, event.ExitCode)
	case a3.TextEvent:
		fmt.Print(event.Delta)
	case a3.ActivityEvent:
		fmt.Printf("[%s %s] %s @%d\n",
			event.Kind, event.Status, event.Label, event.TextOffset)
	}
}
```

`ProcessEvent` progresses from queued to running and then to completed, failed,
or stopped; startup failure and queued cancellation can skip running. For an
uncanceled subscriber, the terminal event is the final stream item. Code with
an exhaustive type switch should add the new case. `Ask` produces the same
internal lifecycle but continues to return only `Result`.

`TextEvent.Delta` is newly available text and `TextEvent.Text` is the complete
assistant message accumulated so far. An activity keeps the same ID as its
status moves from running to completed, failed, or stopped. `TextOffset` counts
Unicode code points, allowing UIs to interleave activity with assistant text.

Providers without token-level streaming still use the same API and emit the
assistant text a3 can observe. `Result.Message` is the normalized assistant
reply assembled from the stream; `Result.Output` and `Result.Stderr` remain the
raw captured process streams.

## Request conversation field

`Request.ConversationID` has been renamed back to `Request.Conversation`. The
field still has type `ConversationID`, and `Result.Conversation` continues to
return the updated identifier:

```go
result, err := client.Ask(ctx, a3.Request{
	Provider:     a3.Pi,
	Prompt:       "Continue the review.",
	Conversation: previous.Conversation,
})
```

## Input and stopping

`Process.Input` returns an `io.WriteCloser`. Pi treats each write as a steering
prompt. Exact commands and providers that accept stdin receive newline-normalized
writes. Codex app-server owns its protocol stdin, so public input writes are not
available for Codex; supply its initial prompt in `Request.Prompt`.

`Stop(ctx, force)` is the single stopping API. A false `force` requests graceful
termination; true forces termination. The context bounds how long the caller
waits for the process to settle:

```go
stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
defer cancel()

err := process.Stop(stopCtx, false)
if errors.Is(err, context.DeadlineExceeded) {
	err = process.Stop(context.Background(), true)
}
if err != nil {
	return err
}
```

Canceling a `Wait` context does not stop the process. A process deliberately
stopped by its owner settles with `ErrStopped`, distinct from provider and
protocol failures.

## Managed model and sandbox settings

Use `Request.Model` for the provider model rather than duplicating a managed
`--model` flag in `ExtraArgs`. `Request.Sandbox` selects a typed Codex app-server
policy: `SandboxReadOnly`, `SandboxWorkspaceWrite`, or
`SandboxDangerFullAccess`. The corresponding task YAML fields are `model` and
`sandbox`.

Codex now uses its managed app-server protocol for normalized text, activity,
conversation, model, sandbox, and cancellation behavior. `EnqueueCommand` is
still available for integrations that truly own an exact command, but it uses
generic structured-output parsing and does not enable a provider's managed
native runtime.

## Agent o11y

The launcher integration uses generic o11y terminology and plugs into
`grafana/agento11y`. The default backend is `grafana_agent`, which runs:

```text
agento11y <agent> [--tag key=value] -- <provider args>
```

Supported wrapped providers are `claude`, `codex`, `opencode`, and `pi`.

## Vercel AI SDK UI

The `pkg/a3/ai-ui` handler now uses `Client.Enqueue` and the same ordered stream
for every provider. `NewHandler` decodes the standard `DefaultChatTransport`
request and delegates process ownership to `ServeChat`.

Durable applications can project captured work with `PipeStream`: construct its
opaque chunks with `Event`, `NamedData`, `Finish`, and `Abort`.
`FinishMetadata` can replace partial message metadata when the durable record
settles. See the [package guide](../pkg/a3/ai-ui/README.md) and the
[complete React example](../exp/examples/ai-ui/).
