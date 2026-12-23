<p align="left"><img alt="a3 Signal Echo logo" src="docs/assets/a3-logo-transparent.png" width="160"></p>

a3 (Agent Abstraction API) is a Go API for CLI-backed agents, including local
coding agents and Grafana Assistant through `gcx`.
For direct cloud model APIs, use [grafana/ai-sdk](https://github.com/grafana/ai-sdk).

## License

a3 is licensed under the [Apache License 2.0](LICENSE). See [NOTICE](NOTICE)
for attribution notices.

<p align="left">
  <a href="https://github.com/anthropics/claude-code" title="Claude Code"><img src="docs/assets/providers/claude-code.png" alt="Claude Code" width="40" height="40"></a>
  <a href="https://github.com/openai/codex" title="Codex"><img src="docs/assets/providers/codex.png" alt="Codex" width="40" height="40"></a>
  <a href="https://github.com/google-gemini/gemini-cli" title="Gemini CLI"><img src="docs/assets/providers/gemini-cli.png" alt="Gemini CLI" width="40" height="40"></a>
  <a href="https://github.com/cursor/cursor" title="Cursor"><img src="docs/assets/providers/cursor.png" alt="Cursor" width="40" height="40"></a>
  <a href="https://github.com/QwenLM/qwen-code" title="Qwen Code"><img src="docs/assets/providers/qwen-code.png" alt="Qwen Code" width="40" height="40"></a>
  <a href="https://github.com/anomalyco/opencode" title="OpenCode"><img src="docs/assets/providers/opencode.png" alt="OpenCode" width="40" height="40"></a>
  <a href="https://github.com/earendil-works/pi" title="Pi Coding Agent"><img src="docs/assets/providers/pi.svg" alt="Pi Coding Agent" width="40" height="40"></a>
</p>

## Getting started

a3 v0.10.0 requires Go 1.26 or later. In your Go module, run

```sh
go get github.com/grafana/a3@v0.10.0
```

Import `github.com/grafana/a3`. These examples assume an authenticated
`codex` executable on your PATH and a `context.Context` named `ctx`.

```go
client := a3.New()
defer func() {
	if err := client.Close(); err != nil {
		log.Printf("close a3 client: %v", err)
	}
}()

result, err := client.Ask(ctx, a3.Request{
	Provider: a3.Codex,
	Prompt:   "Summarize this repository.",
})
if err != nil {
	return err
}
fmt.Println(result.Message)
```

For a live conversation, use the same client with `Start` in place of `Ask`.
This example prints each text delta once and cancels interactive prompts.

```go
conversation, err := client.Start(ctx, a3.Request{
	Provider: a3.Codex,
	Prompt:   "Review the open changes.",
})
if err != nil {
	return err
}

for event := range conversation.StreamDeltas(ctx) {
	switch event := event.(type) {
	case a3.TextEvent:
		fmt.Print(event.Delta)
	case a3.InteractionEvent:
		if event.Status == a3.StatusRunning {
			// Replace cancellation with a validated choice or text response.
			response := a3.InteractionResponse{Cancel: true}
			if err := conversation.InteractionReply(ctx, event.ID, response); err != nil {
				return err
			}
		}
	}
}
if _, err := conversation.Wait(ctx); err != nil {
	return err
}
```

Use `conversation.Stream(ctx)` if you also need the cumulative text.
To add instructions while an agent is working, call `conversation.Steer(ctx, text)`.
See [steering an active turn](docs/providers.md#steering-an-active-turn) for provider support.
For native goal operations and goal state events, see [native goals](docs/native-goals.md).

Applications can instead install a default handler with
`a3.WithInteractionHandler`; `Request.InteractionHandler` overrides it for one
conversation. If neither a handler nor a public stream owns interactions,
`Wait` cancels pending prompts rather than hanging or approving them.

To build the CLI, check out the v0.10.0 source and run `go build ./cmd/a3`
from the repository root with the Go workspace enabled. The separate CLI
module at that tag references a revision unavailable from the public Go proxy.

Trusted unattended callers can opt into permission-only autoreplies with
`Request.PermissionAutoreply` or `--permission-autoreply=approve|deny`. a3
selects only a unique, ephemeral permission effect; it never answers ordinary
questions or chooses session/persistent grants. This setting is not a sandbox:
an approval runs with the provider process's existing authority.

Provider-neutral conversations · Streamed events · [Provider interactions](docs/providers.md#interaction-compatibility) · [Child threads](docs/providers.md#child-thread-compatibility) · [Continuation](docs/providers.md#continuation-compatibility) · Lifecycle hooks · Exact-command execution · Capability-aware follow-ups · Agent interruption

- [Documentation](https://grafana.github.io/a3/)
- [Go API reference](https://grafana.github.io/a3/go/)

## Provider compatibility

| Provider | Continuation | Child threads | Interrupt | Follow-up | Interactions |
| --- | --- | --- | --- | --- | --- |
| Claude | Yes | Yes | — | Yes | Permission, questions |
| Codex | Yes | Yes | Yes | — | Permission, selection, text |
| Gemini | Yes | — | Yes | Yes | Permission |
| Cursor | Yes | — | Yes | Yes | Permission, questions |
| Cursor SDK | Yes | Yes | Yes | — | — |
| Antigravity | Yes | Yes | Yes | Yes | Permission, questions |
| Qwen | Yes | — | Yes | Yes | Permission |
| OpenCode | Yes | Yes | Yes | Yes | Permission, questions |
| Pi | Yes | — | Yes | Yes | Selection, text, editor |
| Grafana Assistant | Yes | — | — | — | — |

Set `Request.FollowSubagents` to `true` to observe child threads in OpenCode and Antigravity.

Gemini, Cursor, Qwen, OpenCode, and Antigravity run over the [Agent Client
Protocol](https://agentclientprotocol.com), so one shared a3 runtime gives all
providers the same prompts, cancellation, and session resume.

Grafana Assistant is an intentionally narrower provider. It streams one
observability prompt through `gcx`, resumes with the returned Assistant context
ID, and requires an existing browser OAuth login. It has no local checkout
access, live stdin follow-up, structured approval bridge, or remote task
cancellation. See [provider compatibility](docs/providers.md#grafana-assistant-through-gcx)
for setup and limitations.

Use images and attachments, answer structured questions, inspect MCP Apps, or
control native sessions through the same client. See [session controls](docs/session-controls.md)
for supported capabilities, configuration and replay limits.

See [provider compatibility](docs/providers.md) for the native mappings and
event timing behind this summary.
