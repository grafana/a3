---
title: Providers
layout: page
---

A3 runs seven production coding-agent providers behind the root `a3.Provider`
string type. Select one with `a3.Claude`, `a3.Codex`, `a3.Gemini`,
`a3.Cursor`, `a3.Qwen`, `a3.Opencode`, or `a3.Pi`.

Provider-specific command construction, resume behavior, structured event
parsing, continuation capture, and error interpretation live in A3's internal
provider integrations. Callers use the root `a3.Client` API; no provider
implementation package import is needed to start or continue a session. The
separate `github.com/grafana/a3/pkg/codex` package contains the public Codex options
used by `Request.Codex`.

## Supported providers

| Provider | Default binary | Environment override | Native resume input |
| --- | --- | --- | --- |
| Claude | `claude` | `A3_CLAUDE_BIN` | `--resume <session-id>` |
| Codex | `codex` | `A3_CODEX_BIN` | app-server thread resume |
| Gemini | `gemini` | `A3_GEMINI_BIN` | `--resume <session-id>` |
| Cursor | `cursor-agent` | `A3_CURSOR_BIN` | `--resume <session-id>` |
| Qwen | `qwen` | `A3_QWEN_BIN` | `--resume <session-id>` |
| OpenCode | `opencode` | `A3_OPENCODE_BIN` | `--session <session-id>` |
| Pi | `pi` | `A3_PI_BIN` | `--session <session-id>` |

`Request.CommandPath` overrides both the environment setting and the default
binary. `Request.ExtraArgs` remains the escape hatch for provider-native
arguments that A3 does not manage itself.

## Child thread compatibility

A3 represents provider-created child work as threads on the same ordered
conversation stream. The root `Conversation` is implicit: an empty `ThreadID`
on `TextEvent` or `ActivityEvent` means the root conversation. A non-empty ID
attributes the event to a child announced by `ThreadEvent`. A `ThreadEvent`
contains only structural lifecycle data (`ID`, `ParentID`, and `Status`);
conversation content remains in ordinary text and activity events.

`ThreadID` and `Continuation` serve different scopes. A continuation is the
provider-native ID used to resume the root conversation later. A thread ID
identifies child work inside the current conversation and is not a resume token.

| Provider | `ThreadEvent` | Child text/activity attribution | Current behavior |
| --- | --- | --- | --- |
| Claude | No | No | Sub-agent details are not mapped from Claude's current A3 process stream. |
| Codex | Yes | Yes | App-server collaboration records provide parent/child lifecycle, and notification thread IDs attribute interleaved output. |
| Gemini | No | No | Child identity is not exposed through A3's current stream mapping. |
| Cursor | No | No | Child identity is not exposed through A3's current stream mapping. |
| Qwen | No | No | Qwen has sub-agent hooks, but A3 does not consume a separate hook transport. |
| OpenCode | No | No | Child sessions are not mapped from A3's current JSON process stream. |
| Pi | No | No | Sub-agent behavior is extension-dependent and has no stable core RPC mapping in A3. |

Providers without structured child identity keep their existing output. A3
does not infer or fabricate thread IDs. Consumers should therefore treat child
thread events as optional provider fidelity, while continuing to handle the
root stream for every provider.

## Continuation compatibility

`a3.Continuation` is one opaque, provider-native session or thread ID. It is
not a multi-provider bundle: `Request.Provider` determines which provider
interprets it. This means A3 can continue a conversation originally started
directly with a provider. A caller that already knows the matching native ID
can convert it directly and start with a new prompt:

```go
nativeThreadID := "thread-started-outside-a3"
conversation, err := client.Start(ctx, a3.Request{
	Provider:     a3.Codex,
	Continuation: a3.Continuation(nativeThreadID),
	Prompt:       "Continue the review.",
})
if err != nil {
	return err
}
```

The provider must match the ID: A3 treats the value as opaque and passes it
through that provider's native resume mechanism. The resulting conversation
emits a replayable `ContinuationEvent` when the ID is known (immediately for
this resumed case), and `Result.Continuation` retains the latest/final native
value after completion.

Older A3 releases encoded several providers' IDs into one continuation bundle.
Before upgrading persisted state, decode that bundle with the older release and
store only the native ID for the selected provider. The current API does not
auto-detect legacy bundles because an encoded string may also be a valid opaque
native ID.

Continuation is an integration contract for all managed production providers;
it is not a live `Conversation.Capabilities` flag. Capture and event timing
depend on when the native CLI or protocol reveals an ID:

| Provider | Native ID | Capture supported | `ContinuationEvent` for a new session | Native ID normally becomes known |
| --- | --- | --- | --- | --- |
| Claude | Session ID | Yes, from `session_id` in stream JSON | Expected when Claude emits `session_id`; otherwise it does not fire | The first structured record carrying `session_id`, normally initialization output |
| Codex | Thread ID | Yes, from the app-server protocol | Expected from the thread start/resume response or `thread/started`; it does not fire if startup fails before a thread is reported | The successful thread start/resume response, with `thread/started` as a confirming notification |
| Gemini | Session ID | Yes, from `session_id` in stream JSON | Expected when the initialization record includes `session_id`; otherwise it does not fire | The `init` record near startup |
| Cursor | Session ID | Yes, from `session_id` in stream JSON | Expected when Cursor emits `session_id`; otherwise it does not fire | The `system` / `init` record near startup |
| Qwen | Session ID | Yes, from `session_id` in stream JSON | Expected when Qwen emits `session_id`; otherwise it does not fire | The first structured record carrying `session_id`, often the first streamed content record |
| OpenCode | Session ID | Yes, from `sessionID` in JSON output | Expected when OpenCode emits `sessionID`; otherwise it does not fire | The first JSON output record carrying `sessionID`, often a text or tool record |
| Pi | Session ID | Yes, from `sessionId` in RPC state | Expected after a successful state response that includes `sessionId`; otherwise it does not fire | The `get_state` response after the turn settles |

For a resumed conversation, a non-empty `Request.Continuation` is already
known. A3 emits its `ContinuationEvent` promptly after the running lifecycle
event, without waiting for the provider to echo the ID. Each conversation emits
at most one continuation event, and the ordered stream journal replays it to
late subscribers.

For a new conversation, the event can appear before or after text and activity
events. If the provider omits its ID, exits before reporting it, or returns an
unusable protocol record, there is no continuation event. Code should therefore
treat the event as the earliest opportunity to persist the ID, not as an
unconditional first event:

```go
for event := range conversation.Stream(ctx) {
	switch event := event.(type) {
	case a3.ContinuationEvent:
		// Persist early so the native session can be resumed before Wait returns.
		if err := saveContinuation(ctx, event.Continuation); err != nil {
			return err
		}
	case a3.TextEvent:
		fmt.Print(event.Delta)
	case a3.ActivityEvent:
		// Render provider-neutral activity.
	}
}
```

After completion, `Result.Continuation` remains the authoritative latest native
ID. It is populated even when the same ID was delivered earlier in a
`ContinuationEvent`; if a provider reports a newer ID later, the event is not
repeated and the final result holds the newer value.
