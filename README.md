# a3

<p align="left">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/a3-logo-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/a3-logo-light.png">
    <img alt="a3 logo" src="docs/assets/a3-logo.png" width="160">
  </picture>
</p>

Package `github.com/grafana/a3` runs CLI coding agents behind one Go API. It
capabilities Claude, Codex, Gemini, Cursor, Qwen, opencode, and Pi while keeping
requests, conversation lifecycle, streaming events, and results provider-neutral.

> **Need cloud model APIs?** You may be looking for
> [grafana/ai-sdk](https://github.com/grafana/ai-sdk).

```sh
go get github.com/grafana/a3
```

## Ask

```go
import "github.com/grafana/a3"

client := a3.New()
defer client.Close()

result, err := client.Ask(ctx, a3.Request{
	Provider: a3.Codex,
	Prompt:   "Summarise this repository.",
})
if err != nil {
	return err
}
fmt.Print(result.Message)
```

## Start and wait

`Start` launches the provider immediately and returns a live conversation.
`Wait` blocks until that conversation settles and returns its final result. When
you do not call `Input`, it closes provider input automatically before waiting.

```go
conversation, err := client.Start(ctx, a3.Request{
	Provider: a3.Codex,
	Prompt:   "Review this repository.",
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

## Stream

The same conversation exposes text deltas, conversation lifecycle snapshots, and provider
activity such as commands or file changes.

```go
conversation, err := client.Start(ctx, a3.Request{
	Provider: a3.Codex,
	Prompt:   prompt,
})
if err != nil {
	return err
}

for event := range conversation.Stream(ctx) {
	switch event := event.(type) {
	case a3.TextEvent:
		fmt.Print(event.Delta)
	case a3.ConversationEvent:
		fmt.Println(event.State)
	case a3.ActivityEvent:
		fmt.Println(event.Kind, event.Status)
	}
}

if _, err := conversation.Wait(ctx); err != nil {
	return err
}
```

Use `Conversation.Input`, `Conversation.InterruptAgent`, `Conversation.Stop`, and
`Conversation.Wait` when the provider capabilities a longer-lived interaction. See the
[Go API guide](docs/go-api.md), [lifecycle guide](docs/api-lifecycle.md), and
[generated package reference](docs/go/index.html) for the complete API.

## Other entry points

- [CLI](docs/cli-usage.md)
- [GitHub Action](docs/github-action.md)
- [Vercel AI SDK adapter](pkg/a3/ai-ui/README.md)

## Provider compatibility

| Capability | Claude | Codex | Gemini | Cursor | Qwen | opencode | Pi |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Ask | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Text stream | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Tool activity | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Conversation resume | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Model selection | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Live input | Limited | — | Limited | Limited | Limited | Limited | ✓ |
| Agent interrupt | — | ✓ | — | — | — | — | ✓ |
| Sandbox | — | ✓ | — | — | — | — | — |
| GitHub Action install | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |

See the [API lifecycle guide](docs/api-lifecycle.md) for live-input and
interruption semantics, and the [GitHub Action guide](docs/github-action.md)
for provider installation and authentication details.
