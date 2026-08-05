---
title: Migration Guide
---

This guide covers the breaking Go API and task configuration changes after `v0.2.1`.
The current development API intentionally does not preserve the old entry points.

## Conversation API rename

The public runtime model now describes a live coding-agent conversation. This
is an intentional breaking rename with no compatibility aliases:

| Previous API | Current API |
| --- | --- |
| `Process` | `Conversation` |
| `ProcessEvent`, `ProcessState`, `ProcessSupport` | `ConversationEvent`, `ConversationState`, `ConversationSupport` |
| `ProcessInfo`, `ListProcesses`, `SignalProcess` | `ConversationInfo`, `ListConversations`, `StopConversation` |
| continuation type `Conversation` | `ConversationRefs` |
| `EncodeConversation` | `EncodeConversationRefs` |
| `Request.Conversation`, `Result.Conversation` | `Request.ConversationRefs`, `Result.ConversationRefs` |
| `ProcessHandler`, `WithHandler` | `ConversationHooks`, `WithConversationHooks` |
| `a3log.NewHandler` | `a3log.NewConversationHooks` |

`ConversationHooks` is a single callback function rather than a three-method
interface. Switch on `ConversationLifecycleEvent.Kind` and use the matching
`Started`, `Activity`, or `Finished` payload. A3 passes the callback's returned
`context.Context` to its next lifecycle event, preserving optional
per-conversation state without forcing callers to implement no-op methods.
Multiple registrations remain additive, and each callback is best-effort,
panic-isolated, and given its own context chain.

Durable IDs now use the `a3-conversation-` prefix. The AI UI adapter emits
`data-conversation` parts and uses `ContinueConversation` /
`CancelConversation`. CLI equivalents are now `a3 conversations`,
`a3 stop <conversation-id> [--force]`, and `--conversation-refs`; task YAML uses
`conversation_refs`.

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
`github.com/grafana/a3`; request, conversation, event, and result behavior is
otherwise unchanged.

## Immediate conversation start

In `v0.9.0`, `Client.Start` replaces `Client.Enqueue`, and
`Client.StartCommand` replaces `Client.EnqueueCommand`. The client no longer
owns a queue or concurrency policy. `WithMaxConcurrent`, `ErrQueueFull`, and
`ProcessStateQueued` were removed.

`Start` now returns after the provider subprocess has launched. A startup failure is
returned directly with a nil conversation instead of being deferred to
`Conversation.Wait`. Successful streams begin with `ConversationStateRunning`.

```go
client := a3.New()
defer client.Close()

conversation, err := client.Start(ctx, a3.Request{
	Provider: a3.Codex,
	Prompt:   "Summarize this repository.",
})
if err != nil {
	return err
}
result, err := conversation.Wait(ctx)
if err != nil {
	return err
}
fmt.Print(result.Message)
```

For a batch, put the desired worker or semaphore limit around `Start` in the
application. The A3 CLI owns a three-conversation concurrency limit for repeated prompt files.
`Request.Name` still labels persisted work when an application needs a
human-readable name, and `a3 task run` remains supported.

Canceling the context passed to `Start` stops that running conversation. Canceling a
context passed to `Wait` or `Stream` detaches only that waiter or subscriber.

## One ordered conversation stream

Each conversation exposes one ordered `Conversation.Stream`. It yields the closed
`StreamEvent` interface, which now has three concrete implementations:
`ConversationEvent`, `TextEvent`, and `ActivityEvent`. Consume them with a type
switch:

```go
for event := range conversation.Stream(ctx) {
	switch event := event.(type) {
	case a3.ConversationEvent:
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

`ConversationEvent` progresses from running to completed, failed, or stopped. For an
uncanceled subscriber, the terminal event is the final stream item. Code with
an exhaustive type switch should handle `ConversationEvent`. `Ask` produces the same
internal lifecycle but continues to return only `Result`.

`TextEvent.Delta` is newly available text and `TextEvent.Text` is the complete
assistant message accumulated so far. An activity keeps the same ID as its
status moves from running to completed, failed, or stopped. `TextOffset` counts
Unicode code points, allowing UIs to interleave activity with assistant text.

Providers without token-level streaming still use the same API and emit the
assistant text a3 can observe. `Result.Message` is the normalized assistant
reply assembled from the stream; `Result.Output` and `Result.Stderr` remain the
raw captured subprocess streams.

## Conversation references

The encoded continuation type is now `ConversationRefs`; the former
`Conversation` and `ConversationID` names were removed.
`Request.ConversationRefs` accepts it and
`Result.ConversationRefs` returns the updated value:

```go
result, err := client.Ask(ctx, a3.Request{
	Provider:     a3.Pi,
	Prompt:       "Continue the review.",
	ConversationRefs: previous.ConversationRefs,
})
```

## Input and stopping

`Conversation.Input` returns an `io.WriteCloser`. Pi treats each write as a steering
prompt. Exact commands and providers that accept stdin receive newline-normalized
writes. Codex app-server owns its protocol stdin, so public input writes are not
available for Codex; supply its initial prompt in `Request.Prompt`.

`Stop(ctx, force)` is the single stopping API. A false `force` requests graceful
termination; true forces termination. The context bounds how long the caller
waits for the conversation to settle:

```go
stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
defer cancel()

err := conversation.Stop(stopCtx, false)
if errors.Is(err, context.DeadlineExceeded) {
	err = conversation.Stop(context.Background(), true)
}
if err != nil {
	return err
}
```

Canceling a `Wait` context does not stop the conversation. A conversation deliberately
stopped by its owner settles with `ErrStopped`, distinct from provider and
protocol failures.

## Managed model and sandbox settings

Use `Request.Model` for the provider model rather than duplicating a managed
`--model` flag in `ExtraArgs`. `Request.Sandbox` selects a typed Codex app-server
policy: `SandboxReadOnly`, `SandboxWorkspaceWrite`, or
`SandboxDangerFullAccess`. The corresponding task YAML fields are `model` and
`sandbox`.

Codex now uses its managed app-server protocol for normalized text, activity,
conversation, model, sandbox, and cancellation behavior. `StartCommand` is
still available for integrations that truly own an exact command, but it uses
generic structured-output parsing and does not enable a provider's managed
native runtime.

## Process instrumentation and Agent o11y

The Go API now exposes a vendor-neutral process-launch extension point instead
of Grafana-specific configuration in the root package. `Request.O11y`, `O11y`,
`O11yBackend`, `O11yGrafanaAgent`, and the root `ErrO11y*` errors were removed.
Configure Grafana Agent Observability through its implementation package:

```go
import grafanainstrumentation "github.com/grafana/a3/pkg/instrumentation/grafana"

request.Instrumenter = grafanainstrumentation.New(
	grafanainstrumentation.Config{
		Agent: "codex",
		Tags:  []string{"project=a3"},
	},
)
```

Custom integrations implement `instrumentation.Instrumenter`, which transforms
a `proc.Command` immediately before launch. It is deliberately separate from
the A3 process stream and lifecycle callback APIs. Instrumentation now applies
to both provider-built `Start` commands and exact `StartCommand` specs.
Grafana-specific validation errors are now `grafana.ErrInvalidTag` and
`grafana.ErrUnsupportedAgent`.

The A3 CLI, task YAML, and GitHub Action retain their `o11y` flags and fields.
The root `LoadTaskFile` helpers no longer construct vendor-specific
instrumentation; Go callers that load a task file directly must attach an
instrumenter themselves. This is the unavoidable compatibility break that
keeps core A3 independent of Grafana-specific code.

The Grafana implementation continues to run:

```text
agento11y <agent> [--tag key=value] -- <provider args>
```

Supported wrapped agents remain `claude`, `codex`, `opencode`, and `pi`.

## Vercel AI SDK UI

The `pkg/a3/ai-ui` handler now uses `Client.Start` and the same ordered stream
for every provider. `NewHandler` decodes the standard `DefaultChatTransport`
request and delegates conversation ownership to `ServeChat`.

Durable applications can project captured work with `PipeStream`: construct its
opaque chunks with `Event`, `NamedData`, `Finish`, and `Abort`.
`FinishMetadata` can replace partial message metadata when the durable record
settles. See the [package guide](../pkg/a3/ai-ui/README.md) and the
[complete React example](../exp/examples/ai-ui/).
