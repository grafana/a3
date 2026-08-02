---
title: Migration Guide
---

# Version 0.2.0

This guide covers the `0.2.0` API and configuration changes.

## Go API

`Ask` and `Wait` now return a `Result` value whose `Message` field is the
provider-neutral assistant reply. `Output` and `Stderr` still contain raw process
streams.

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

Long-running calls should use `Enqueue`, `Stream`, `Input`, and `Wait`:

```go
process, err := client.Enqueue(ctx, req)
if err != nil {
	return err
}

streamDone := make(chan struct{})
go func() {
	defer close(streamDone)
	for event := range process.Stream(ctx) {
		switch event := event.(type) {
		case a3.TextEvent:
			fmt.Print(event.Delta)
		case a3.ActivityEvent:
			fmt.Printf("[%s %s] %s\n", event.Kind, event.Status, event.Label)
		}
	}
}()

input := process.Input()
if _, err := io.WriteString(input, "first"); err != nil {
	return err
}

if _, err := io.WriteString(input, "last"); err != nil {
	return err
}

if err := input.Close(); err != nil {
	return err
}

result, err := process.Wait(ctx)
<-streamDone
```

`CloseInput`, `SendAndClose`, `SendPartial`, `Send`, and `Close` were removed
from `Process`. Use `Input()` to get an `io.WriteCloser`:

```go
input := process.Input()
if _, err := io.WriteString(input, "first"); err != nil {
	return err
}
if err := input.Close(); err != nil {
	return err
}
```

Providers without native streaming use the same API. They emit the assistant
text a3 can observe and close the stream when the process is done.

Provider-native assistant stream events use `TextEvent.ID == "agent"`.
Process IDs look like `a3-process-YYYYMMDDTHHMMSS-xxxxxxxxxxxx`, with a UTC timestamp
and 12 lowercase hex characters. Pi RPC request IDs look like `a3-rpc-N`,
where `N` is the transport-local decimal request sequence.

Use `Stop(false)` for graceful stop and `Stop(true)` for forceful stop:

```go
if err := process.Stop(false); err != nil {
	return err
}

if err := process.Stop(true); err != nil {
	return err
}
```

`Shutdown(ctx)` and `Kill(ctx)` remain lower-level helpers when explicit wait
contexts are needed.

## Agent o11y

The launcher integration now uses generic o11y terminology and plugs into
`grafana/agento11y`.

The default backend is `grafana_agent`, which runs:

```text
agento11y <agent> [--tag key=value] -- <provider args>
```

Supported wrapped providers are `claude`, `codex`, `opencode`, and `pi`.

## Removed

The build-tagged lifecycle exporter package was removed from the CLI/action
path. Use the `ProcessHandler` interface for in-process lifecycle consumers, or use
`agento11y` wrapping when provider sessions should be captured in Grafana Agent
o11y.
