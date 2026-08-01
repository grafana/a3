---
title: Migration Guide
---

# Version 0.2.0

This guide covers the `0.2.0` API and configuration changes.

## Go API

`Ask` and `Wait` now return a response object whose `Message` field is the
provider-neutral assistant reply. `Output` and `Stderr` still contain raw process
streams.

```go
response, err := client.Ask(ctx, a3.Request{
	Provider: a3.ProviderCodex,
	Prompt:   "Summarize this repository.",
})
if err != nil {
	return err
}
fmt.Print(response.Message)
```

Long-running calls should use `Start`, `Stream`, and `Wait`:

```go
job, err := client.Start(ctx, req)
if err != nil {
	return err
}

for event := range job.Stream(ctx) {
	fmt.Print(event.Delta)
}

response, err := job.Wait(ctx)
```

Providers without native streaming use the same API. They emit the assistant
text a3 can observe and close the stream when the job is done.

Use `Stop(false)` for graceful stop and `Stop(true)` for forceful stop:

```go
if err := job.Stop(false); err != nil {
	return err
}

if err := job.Stop(true); err != nil {
	return err
}
```

`Shutdown(ctx)` and `Kill(ctx)` remain lower-level helpers when explicit wait
contexts are needed.

## Agent o11y

The launcher integration was renamed to generic o11y terminology and now uses
`grafana/agento11y`.

| Before | After |
| --- | --- |
| `Request{Sigil: true}` | `Request{O11y: a3.O11y{Enabled: true}}` |
| `SigilTags: []string{"issue=123"}` | `O11y: a3.O11y{Enabled: true, Tags: []string{"issue=123"}}` |
| `--sigil` | `--o11y` |
| `--sigil-tags issue=123,team=ai` | `--o11y-tag issue=123 --o11y-tag team=ai` |
| `sigil: true` in task YAML | `o11y: true` |
| `sigil_tags` in task YAML | `o11y_tags` |
| `sigil-wrap: true` action input | `o11y: true` |
| `sigil-version` action input | `o11y-version` |
| `sigil-tags` action input | `o11y-tags` |
| `A3_SIGIL_BIN` | `A3_O11Y_BIN` |

The default backend is `grafana_agent`, which runs:

```text
agento11y <agent> [--tag key=value] -- <provider args>
```

Supported wrapped providers are `claude`, `codex`, `opencode`, and `pi`.

## Removed

The build-tagged lifecycle exporter package was removed from the CLI/action
path. Use the `RunHandler` interface for in-process lifecycle consumers, or use
`agento11y` wrapping when provider sessions should be captured in Grafana Agent
o11y.
