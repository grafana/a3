---
title: Go API
---

Import the primary package as `github.com/grafana/a3`. For a browser chat built
with the Vercel AI SDK, use
[`github.com/grafana/a3/pkg/a3/ai-ui`](../pkg/a3/ai-ui/README.md); it accepts
`DefaultChatTransport` requests and streams the `UIMessage` protocol. The
[complete React example](../exp/examples/ai-ui) runs without a frontend build
step.

## Stream One Process

```go
client := a3.New()
defer client.Close()

process, err := client.Enqueue(ctx, a3.Request{
	Provider: a3.Pi,
	Prompt:   "Summarize this repository.",
})
if err != nil {
	return err
}

streamDone := make(chan struct{})
go func() {
	defer close(streamDone)
	for event := range process.Stream(ctx) {
		switch event := event.(type) {
		case a3.ProcessEvent:
			fmt.Printf("[%s] pid=%d pgid=%d exit=%d\n",
				event.State, event.PID, event.PGID, event.ExitCode)
		case a3.TextEvent:
			fmt.Print(event.Delta)
		case a3.ActivityEvent:
			fmt.Printf("[%s %s] %s @%d\n", event.Kind, event.Status, event.Label, event.TextOffset)
		}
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

Optional controls are advertised on the process. For example, a frontend can
combine the running lifecycle state with `process.Supports.Interrupt` before
calling the provider-aware operation:

```go
if process.Supports.Interrupt {
	if err := process.InterruptAgent(ctx); err != nil {
		return err
	}
}
```

Codex and Pi currently implement native agent interruption. See
[API and lifecycle](api-lifecycle.md#capabilities-and-agent-interruption) for
capability semantics, errors, and the distinction between interruption and
stopping a process.

`ProcessEvent` reports the provider-neutral queued, running, and terminal
lifecycle around the text and activity stream. `a3.ProcessStateRunning` is the
first state with a child PID; the terminal lifecycle event is the final stream
item for an uncanceled subscriber. See [API and lifecycle](api-lifecycle.md) for
the exact state and field-value contract.

Use `client.Ask` for one-shot prompts, `client.Enqueue` when you need the assistant
stream and lifecycle control, `client.EnqueueCommand` when an integration supplies
the exact command but still needs A3 lifecycle ownership, and `Request.Name`
to label persisted work. Use `a3.DiscoverProviders(ctx)` to
check which production provider CLIs are available before choosing one. See
[API and lifecycle](api-lifecycle.md) for the full `Client`,
`Request`, `Process`, and `Result` reference.

`Ask` still creates the same internal process lifecycle, but its convenience API
returns only `Result`. Use `Enqueue` when the caller needs to consume those
events.

## Run Batches

For batch work, configure concurrency on the client and enqueue each prompt as
its own independent agent call:

```go
client := a3.New(a3.WithMaxConcurrent(4))
defer client.Close()

processes := make([]*a3.Process, 0, len(files))
for _, path := range files {
	process, err := client.Enqueue(ctx, a3.Request{
		Provider: a3.Codex,
		Workdir:  repoDir,
		Prompt:   "Review " + path,
	})
	if err != nil {
		log.Fatal(err)
	}
	processes = append(processes, process)
}

for _, process := range processes {
	result, err := process.Wait(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Print(result.Message)
}
```

The CLI uses the same client queue when `--prompt-file` is repeated:

```sh
a3 ask --provider codex --prompt-file prompts/one.md --prompt-file prompts/two.md
```

Repeated prompt files are independent agent calls. The CLI prints each result
when it finishes, so output order is not guaranteed.

When 1000 processes are already waiting, `Enqueue` returns `a3.ErrQueueFull`
immediately. `Request.Conversation` is preserved; leave it empty for independent
batch sessions.

## Related Documentation

- [Generated primary package reference](go/index.html): the complete root API.
- [`pkg/a3` compatibility package README](../pkg/a3/README.md): the legacy
  import path retained for existing callers.
- [API and lifecycle](api-lifecycle.md): streams, input, results, lifecycle
  hooks, conversations, and cancellation.
- [Generated Go API reference](go/index.html): package documentation for every
  public Go package.
- [Migration guide](migration.md): breaking API changes after `v0.2.1`.
