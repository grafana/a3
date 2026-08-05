---
title: Go API
---

Import the primary package as `github.com/grafana/a3`. For a browser chat built
with the Vercel AI SDK, use
[`github.com/grafana/a3/pkg/a3/ai-ui`](../pkg/a3/ai-ui/README.md); it accepts
`DefaultChatTransport` requests and streams the `UIMessage` protocol. The
[complete React example](../exp/examples/ai-ui) runs without a frontend build
step.

## Stream One Conversation

```go
client := a3.New()
defer client.Close()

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

If a conversation needs no additional input, call `Wait` directly. It closes
provider input automatically before waiting. Once `Input()` has been called,
close that writer after the final message; call `Input()` before `Wait`, because
`Wait` may otherwise close input before a later write.

Optional controls are advertised on the conversation. For example, a frontend can
combine the running lifecycle state with `conversation.Supports.Interrupt` before
calling the provider-aware operation:

```go
if conversation.Supports.Interrupt {
	if err := conversation.InterruptAgent(ctx); err != nil {
		return err
	}
}
```

Codex and Pi currently implement native agent interruption. See
[API and lifecycle](api-lifecycle.md#capabilities-and-agent-interruption) for
capability semantics, errors, and the distinction between interruption and
stopping a conversation.

`ConversationEvent` reports the provider-neutral running and terminal lifecycle
around the text and activity stream. The terminal lifecycle event is the final
stream item for an uncanceled subscriber. See
[API and lifecycle](api-lifecycle.md) for the exact state and field-value
contract.

Use `client.Ask` for one-shot prompts, `client.Start` when you need the assistant
stream and lifecycle control, `client.StartCommand` when an integration supplies
the exact command but still needs A3 lifecycle ownership, and `Request.Name`
to label application-level work. Use `a3.DiscoverProviders(ctx)` to
check which production provider CLIs are available before choosing one. See
[API and lifecycle](api-lifecycle.md) for the full `Client`,
`Request`, `Conversation`, and `Result` reference.

`Ask` still creates the same internal conversation lifecycle, but its convenience API
returns only `Result`. Use `Start` when the caller needs to consume those
events.

## Instrument Process Launches

Set `Request.Instrumenter` when a process command should be wrapped or have
environment added immediately before launch. The interface lives in the focused
`github.com/grafana/a3/pkg/instrumentation` package and receives a
`proc.Command`:

```go
type Instrumenter interface {
	Instrument(context.Context, proc.Command) (proc.Command, error)
}
```

Grafana Agent Observability is an implementation rather than a core A3
dependency:

```go
import grafanainstrumentation "github.com/grafana/a3/pkg/instrumentation/grafana"

process, err := client.Start(ctx, a3.Request{
	Provider: a3.Codex,
	Prompt:   "Review this repository.",
	Instrumenter: grafanainstrumentation.New(grafanainstrumentation.Config{
		Agent: "codex",
		Tags:  []string{"project=a3", "team=ai"},
	}),
})
```

The instrumenter runs once after A3 builds a provider command and immediately
before it launches the process. It also applies to `StartCommand`; that method
still preserves the supplied command exactly before instrumentation. An
instrumentation error is returned directly from `Start` or `StartCommand`, and
no process is launched.

Instrumentation is intentionally not an event hook. Consume `Conversation.Stream`
for provider-neutral text, activity, and lifecycle events, or use the separate
`Hooks` API when raw lifecycle callbacks are needed.

## Run Batches

`Client` deliberately has no queue or concurrency policy. For batch work, put
the limit in the application and start each prompt as its own independent agent
call:

```go
client := a3.New()
defer client.Close()

type outcome struct {
	result a3.Result
	err    error
}
limit := make(chan struct{}, 4)
outcomes := make(chan outcome, len(files))
for _, path := range files {
	path := path
	go func() {
		limit <- struct{}{}
		defer func() { <-limit }()

		conversation, err := client.Start(ctx, a3.Request{
			Provider: a3.Codex,
			Workdir:  repoDir,
			Prompt:   "Review " + path,
		})
		if err != nil {
			outcomes <- outcome{err: err}
			return
		}
		result, err := conversation.Wait(ctx)
		outcomes <- outcome{result: result, err: err}
	}()
}

for range files {
	got := <-outcomes
	if got.err != nil {
		return got.err
	}
	fmt.Print(got.result.Message)
}
```

The CLI owns a three-conversation concurrency limit when `--prompt-file` is repeated:

```sh
a3 ask --provider codex --prompt-file prompts/one.md --prompt-file prompts/two.md
```

Repeated prompt files are independent agent calls. The CLI prints each result
when it finishes, so output order is not guaranteed. `Request.Continuation` is
preserved; leave it empty for independent batch sessions.

## Related Documentation

- [Generated primary package reference](go/index.html): the complete root API.
- [API and lifecycle](api-lifecycle.md): streams, input, results, lifecycle
  hooks, conversations, and cancellation.
- [Migration guide](migration.md): breaking API changes after `v0.2.1`.
