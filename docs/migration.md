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

Long-running calls should use `Start`, `Stream`, and `Wait`:

```go
chat, err := client.Start(ctx, req)
if err != nil {
	return err
}

for event := range chat.Stream(ctx) {
	fmt.Print(event.Delta)
}

result, err := chat.Wait(ctx)
```

`CloseInput` was removed. Use `Send` for input that may continue and
`SendAndClose` for final input:

```go
if err := chat.Send(ctx, "first"); err != nil {
	return err
}
if err := chat.SendAndClose(ctx, ""); err != nil {
	return err
}
```

Providers without native streaming use the same API. They emit the assistant
text a3 can observe and close the stream when the chat is done.

Default provider-native stream events now use `StreamEvent.ID == "agent"`.
Chat IDs look like `a3-chat-YYYYMMDDTHHMMSS-xxxxxxxxxxxx`, with a UTC timestamp
and 12 lowercase hex characters. Pool chat IDs look like `a3-pool-N`, where `N`
is a pool-local decimal sequence. Pi RPC request IDs look like `a3-rpc-N`,
where `N` is the transport-local decimal request sequence.

Use `Stop(false)` for graceful stop and `Stop(true)` for forceful stop:

```go
if err := chat.Stop(false); err != nil {
	return err
}

if err := chat.Stop(true); err != nil {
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
path. Use the `ChatHandler` interface for in-process lifecycle consumers, or use
`agento11y` wrapping when provider sessions should be captured in Grafana Agent
o11y.
