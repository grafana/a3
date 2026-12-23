---
title: Providers
layout: page
---

a3 runs ten production agent providers behind the root `a3.Provider` string
type. Select one with `a3.Claude`, `a3.Codex`, `a3.Gemini`, `a3.Cursor`,
`a3.Qwen`, `a3.Opencode`, `a3.Pi`, `a3.Antigravity`, `a3.CursorSDK`, or
`a3.GrafanaAssistant`.

Provider-specific command construction, resume behavior, structured event
parsing, continuation capture, and error interpretation live in a3's internal
provider integrations. Callers use the root `a3.Client` API; no provider
implementation package import is needed to start or continue a session. The
separate `github.com/grafana/a3/pkg/codex` package contains the public Codex options
used by `Request.Codex`.

## Supported providers

| Provider | Default binary | Environment override | Native transport | Native resume input |
| --- | --- | --- | --- | --- |
| Claude | `claude` | `A3_CLAUDE_BIN` | bidirectional stream-json | `--resume <session-id>` |
| Codex | `codex` | `A3_CODEX_BIN` | app-server JSON-RPC | app-server thread resume |
| Gemini | `gemini` | `A3_GEMINI_BIN` | Agent Client Protocol | `session/load` |
| Cursor | `cursor-agent` | `A3_CURSOR_BIN` | Agent Client Protocol | `session/load` |
| Antigravity | `agy` | `A3_ANTIGRAVITY_BIN` | Agent Client Protocol | `session/load` |
| Cursor SDK | `node` | `A3_CURSOR_SDK_NODE` | embedded Node worker | SDK conversation ID |
| Qwen | `qwen` | `A3_QWEN_BIN` | Agent Client Protocol | `session/load` |
| OpenCode | `opencode` | `A3_OPENCODE_BIN` | Agent Client Protocol | `session/load` |
| Pi | `pi` | `A3_PI_BIN` | JSONL RPC | `--session <session-id>` |
| Grafana Assistant | `gcx` | `A3_GCX_BIN` | Assistant NDJSON over gcx | `--context-id <context-id>` |

`Request.CommandPath` overrides both the environment setting and the default
binary. `Request.ExtraArgs` remains the escape hatch for provider-native
arguments that a3 does not manage itself.

## Grafana Assistant through gcx

`a3.GrafanaAssistant` is the provider name exposed by a3. It runs the `gcx`
binary and targets gcx's `grafana_assistant_cli` backend agent; these two names
are intentionally different. Install `gcx`, then authenticate a Grafana Cloud
stack with browser OAuth before starting a request:

```sh
gcx login my-stack \
  --server https://YOUR-STACK.grafana.net \
  --oauth

a3 ask --provider grafana-assistant "What alerts are firing?"
```

OAuth requires `grafana-assistant-app.tokens.gcx:access`, normally supplied by
the gcx User role to Viewer-or-higher users. Assistant access through gcx does
not support service-account tokens, so this provider is not suitable for an
ordinary unattended GitHub Actions login. See Grafana's [gcx authentication
documentation](https://grafana.com/docs/grafana/latest/as-code/observability-as-code/grafana-cli/gcx/configuration/).

The provider invokes the stable explicit JSON stream:

```text
gcx assistant prompt --agent-id grafana_assistant_cli --json \
  [--context-id <continuation>] -- <prompt>
```

Each streamed `contextId` becomes an a3 `Continuation`. Pass
`Result.Continuation` into a later request to continue the conversation:

```go
first, err := client.Ask(ctx, a3.Request{
	Provider: a3.GrafanaAssistant,
	Prompt:   "What alerts are firing?",
})
if err != nil {
	return err
}

followUp, err := client.Ask(ctx, a3.Request{
	Provider:     a3.GrafanaAssistant,
	Continuation: first.Continuation,
	Prompt:       "Investigate the most urgent one.",
})
```

a3 deliberately uses explicit `--context-id`, not gcx's `--continue`, because
gcx stores only one user-global persisted last context and concurrent
conversations can replace it. `--json`, `--no-stream`, `--agent`, `--agent-id`,
`--context-id`, and `--continue` are transport-owned and rejected in
`Request.ExtraArgs`. Other gcx flags, such as `--timeout`, `--context`, and
`--config`, remain available through `Request.ExtraArgs` or their prefixed CLI
forms, for example `--grafana-assistant-timeout 60`.

This integration is intentionally one-shot:

- `Capabilities` is empty. Continue with a new request rather than writing a
  live follow-up to `Conversation.Input()`; writes return
  `ErrFollowUpUnsupported`.
- gcx machine output auto-denies Assistant approval requests and omits the IDs
  needed for a3 to answer them, so interactions and permission autoreply are
  unsupported.
- Stopping the gcx subprocess closes the local request, but gcx has no prompt
  task-cancellation command and the remote task can continue processing.
- The Assistant can use its Grafana-side tools, but gcx exposes only tool names,
  without stable call IDs or completion events. a3 therefore does not fabricate
  `ActivityEvent` values for them.
- `Request.Workdir` controls the gcx subprocess and config discovery only. It
  does not give the remote Assistant access to local files, commands, or the
  checkout. `Request.Model` is rejected because gcx Assistant has no model
  selector.

Use `a3 ask` for the CLI workflow. `a3 run` can start the same one-shot prompt,
but typed stdin cannot become a live follow-up. Assistant requests consume
billable Grafana Assistant tokens.

The `grafana/a3` GitHub Action deliberately does not install gcx: Assistant's
browser OAuth requirement is incompatible with its ordinary unattended
provider-login workflow.

## Agent Client Protocol providers

Gemini, Cursor, Qwen, OpenCode, and Antigravity expose an [Agent Client
Protocol](https://agentclientprotocol.com) agent over stdio, and a3 selects it
for every conversation started by `Client.Start` or `Client.Ask`. ACP is a
JSON-RPC 2.0 protocol. a3 stays inside its subprocess-and-stdio boundary and
advertises no client-side filesystem or terminal capabilities, so those optional
agent requests are declined rather than served.

Because the protocol carries the conversation, argv carries only the transport
flag plus whatever `Request.ExtraArgs` adds:

| Provider | Command | Prompt | Resume | Model |
| --- | --- | --- | --- | --- |
| Gemini | `gemini --acp` | `session/prompt` | `session/load` | `session/set_config_option` |
| Cursor | `cursor-agent acp` | `session/prompt` | `session/load` | `session/set_config_option` |
| Qwen | `qwen --acp` | `session/prompt` | `session/load` | `session/set_config_option` |
| OpenCode | `opencode acp` | `session/prompt` | `session/load` | `session/set_config_option` |

Consequences worth knowing:

- `Request.Prompt`, `Request.Continuation`, and `Request.Model` travel over the
  protocol. Passing the equivalent native flags through `Request.ExtraArgs` is
  rejected because a3 manages them.
- Resuming replays the stored conversation before `session/load` returns. a3
  suppresses that replay, so a resumed conversation streams only new content.
- ACP accepts one prompt turn per session at a time. Writes to
  `Conversation.Input()` queue and are sent as the previous turn settles.
- `Conversation.InterruptAgent` sends `session/cancel`, so these providers report
  `Capabilities.Interrupt`.
- An ACP agent stays available after a turn settles, so a3 owns shutdown. It
  closes agent input once the caller has finished input and then asks the process
  to exit; `Client.Ask` does this for you.
- `StartCommand` does not select ACP. An exact command keeps whatever transport
  the caller built, including each provider's one-way structured output.

## Interaction compatibility

Provider-initiated permissions and questions are ordinary
`Conversation.Stream` content. `Capabilities.Interactions` reports whether the
selected native integration can emit a structured `InteractionEvent`;
`Capabilities.PermissionInteractions` separately reports whether authorization
choices carry typed effects suitable for a3 autoreply. a3 does not infer
prompts from plain process output.

| Provider | Structured interactions | Native prompts mapped | Accepted replies |
| --- | --- | --- | --- |
| Claude | Yes | Tool-use permission requests and AskUserQuestion | Allow, deny, answer, or cancel |
| Codex | Yes | Command, file-change, and permission approvals; user-input questions | One offered choice, free text when `AllowText` is true, or cancel |
| Gemini | Yes | ACP `session/request_permission` tool-call approvals | One offered choice, or cancel |
| Cursor | Yes | ACP permissions and questions | Choose, answer, or cancel |
| Qwen | Yes | ACP `session/request_permission` tool-call approvals | One offered choice, or cancel |
| OpenCode | Yes | ACP permissions and questions | Choose, answer, or cancel |
| Antigravity | Yes | ACP permissions and questions | Choose, answer, or cancel |
| Cursor SDK | No | None | None |
| Pi | Yes | Extension UI select, confirm, input, and editor requests | One offered choice, text for input/editor, or cancel |
| Grafana Assistant | No | gcx machine mode auto-denies Assistant approvals | None |

ACP permission prompts offer only the options the agent supplies, so `AllowText`
is always false for them and applications must not invent a free-text answer.
The offered option IDs are provider-defined. a3 preserves their semantic
`PermissionEffect`, including once, turn, session, and persistent scopes,
without inferring from IDs, labels, or ordering. Each interaction reuses the
ACP tool-call ID, so a caller can match a prompt to the `ActivityEvent` it
belongs to. Pi confirmations remain generic selections because Pi RPC does not
identify them as authorization requests.

The internal TestEcho provider also implements interactions so applications
can exercise the contract deterministically. Exact commands started through
`Client.StartCommand` do not acquire a provider-specific interaction protocol.

Each event includes a stable ID, kind, status, prompt, any structured choices,
and the thread that requested it. `Choices` and `AllowText` are independent: a
prompt can accept choices, free text, or either. `Multiple` applies only to
choice IDs. Applications must not invent a free-text option when `AllowText` is
false.

When no handler is configured, the public stream receives one running event.
Reply through the same conversation:

```go
for event := range conversation.Stream(ctx) {
	interaction, ok := event.(a3.InteractionEvent)
	if !ok || interaction.Status != a3.StatusRunning {
		continue
	}

	response, err := promptUser(interaction)
	if err != nil {
		return err
	}
	if err := conversation.InteractionReply(ctx, interaction.ID, response); err != nil {
		return err
	}
}
```

A successful reply settles exactly once. The already-delivered live event
remains running; a3 replaces its replay snapshot with the terminal state so a
late subscriber cannot act on a stale prompt. Callers can use `errors.Is` with
`a3.ErrInteractionUnknown`, `a3.ErrInteractionCompleted`,
`a3.ErrInteractionInvalid`, and `a3.ErrInteractionTransport`. Lookup and
validation errors do not send a provider response, so a valid running prompt
can be retried. A transport failure settles it as failed.

For policy-driven handling, pass `a3.WithInteractionHandler` to `a3.New`.
`Request.InteractionHandler`, when non-nil, takes precedence for that request.
The handler runs without blocking provider protocol reads; a3 pauses ordered
public delivery and emits one terminal interaction event before releasing any
buffered content. A handler error fails closed with a safe cancellation,
denial, or provider error.

If neither mode takes ownership—there is no handler and the caller invokes
`Wait` without first requesting the public stream—a3 cancels pending prompts
before waiting. Conversation shutdown also cancels unresolved interactions.
Secret response values are sent only to the provider and never enter stream
events, replay, hooks, logs, or returned errors.

### Permission autoreply

Set `Request.PermissionAutoreply` to `PermissionAutoreplyApprove` or
`PermissionAutoreplyDeny` for a trusted unattended request. The CLI exposes the
same request setting as `--permission-autoreply=off|approve|deny`; the composite
action input is `permission-autoreply`. Empty and `off` preserve ordinary
interaction ownership.

Autoreply intercepts only `InteractionKindPermission`. Selection, text, editor,
secret-input, and caller-input interactions continue through
`InteractionHandler` or the public stream. Approval selects one unique
`allow_once` choice, falling back to one unique `allow_turn`; denial selects one
unique `deny_once`. Session and persistent effects are never selected. A
provider without typed permission interactions fails before launch with
`ErrPermissionAutoreplyUnsupported`. An ambiguous or broader-only prompt is
cancelled safely and makes `Wait`/`Ask` return
`ErrPermissionAutoreplyUnresolvable`.

Permission autoreply does not relax a provider sandbox, hard-deny policy, OS
permissions, network boundary, or credential scope. Conversely, `approve` is
not itself a sandbox: every eligible permission is approved with the runner's
existing authority. CI should enable it only after authenticating the actor and
constraining the checkout, credentials, filesystem, and network appropriately.

## Child thread compatibility

a3 represents provider-created child work as threads on the same ordered
conversation stream. The root `Conversation` is implicit. Use
`conversation.IsRootThread(event.ThreadID)` to distinguish root output from
child work announced by `ThreadEvent`. A `ThreadEvent` contains only structural
lifecycle data (`ID`, `ParentID`, and `Status`); conversation content remains in
ordinary text and activity events.

`ThreadID` and `Continuation` serve different scopes. A continuation is the
provider-native ID used to resume the root conversation later. A thread ID
identifies child work inside the current conversation and is not a resume token.

| Provider | `ThreadEvent` | Child text/activity attribution | Current behavior |
| --- | --- | --- | --- |
| Claude | Yes | Yes | Task lifecycle records and parent tool IDs identify subagent output. |
| Codex | Yes | Yes | App-server collaboration records provide parent/child lifecycle, and notification thread IDs attribute interleaved output. |
| Gemini | No | No | Child identity is not exposed through a3's current stream mapping. |
| Cursor SDK | Yes | Yes | Task IDs identify subagent output. |
| Antigravity | Yes | Yes | Enable `FollowSubagents` to observe child work. |
| Cursor | No | No | Child identity is not exposed through a3's current stream mapping. |
| Qwen | No | No | Qwen has sub-agent hooks, but a3 does not consume a separate hook transport. |
| OpenCode | Yes | Yes | Enable `FollowSubagents` to observe child sessions. |
| Pi | No | No | Sub-agent behavior is extension-dependent and has no stable core RPC mapping in a3. |
| Grafana Assistant | No | No | gcx exposes no child-agent identity in its Assistant stream. |

Providers without structured child identity keep their existing output. a3
does not infer or fabricate thread IDs. Consumers should therefore treat child
thread events as optional provider fidelity, while continuing to handle the
root stream for every provider.

## Continuation compatibility

`a3.Continuation` is one opaque, provider-native session or thread ID. It is
not a multi-provider bundle: `Request.Provider` determines which provider
interprets it. This means a3 can continue a conversation originally started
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

The provider must match the ID: a3 treats the value as opaque and passes it
through that provider's native resume mechanism. The resulting conversation
emits a replayable `ContinuationEvent` when the ID is known (immediately for
this resumed case), and `Result.Continuation` retains the latest/final native
value after completion.

Older a3 releases encoded several providers' IDs into one continuation bundle.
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
| Grafana Assistant | Context ID | Yes, from `contextId` in gcx JSON events | Expected when gcx emits the initial Assistant status or message; otherwise it does not fire | Usually the first working status from the Assistant stream |

For a resumed conversation, a non-empty `Request.Continuation` is already
known. a3 emits its `ContinuationEvent` promptly after the running lifecycle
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

## Steering an active turn

Call `Conversation.Steer(ctx, text)` to add input to a running Claude Code,
Codex, Pi, or OpenCode turn. Claude Code must report message lifecycle events.
OpenCode responds when its prompt completes. Canceling the context stops the
caller from waiting. The provider may already have read the message, so retrying
on cancellation can deliver it twice.

Use `SteerWithDrop` when you need to hear that Claude Code discarded a queued
message before reading it. Keep the callback short. It can run on the provider's
reader goroutine.

### Observing prompt and background work

`Conversation.PromptRunning()` and `Conversation.BackgroundOnly()` return the
non-generic `a3.SupportedValue` (`Value bool`, `Supported bool`). `Supported`
denotes transport capability, including during startup and after completion:

| Getter | Supported native conversations |
| --- | --- |
| `PromptRunning` | ACP: Gemini, Cursor, Qwen, OpenCode, Antigravity |
| `BackgroundOnly` | Claude Code; Antigravity (holds when `FollowSubagents` is enabled) |

Other providers and exact `StartCommand` conversations return the zero value.
`Value` is true only when the transport observes the condition: an unanswered
ACP prompt in an existing session, or all Claude replies ended while background
tasks keep input open. It is false before readiness, without a runtime, and after
completion. During startup or protocol failure, false means no positive
observation; it does **not** confirm that the agent is idle. The two booleans
cannot distinguish unknown state from an observed false condition. These getters
are observations, not completion signals; retain the existing `Wait` lifecycle.

Migration from the previous boolean getters: check `Supported` before consuming
`Value`. Replace `if conversation.PromptRunning()` with:

```go
if state := conversation.PromptRunning(); state.Supported && state.Value {
    // The ACP transport observes an unanswered prompt.
}
if state := conversation.BackgroundOnly(); state.Supported && state.Value {
    // Claude Code answered every message and still runs background work.
}
```

Code needing to display unknown separately must keep its own lifecycle/error
context; `Supported` must never be treated as a readiness or activity flag.

## Native sessions, attachments and MCP Apps

See [session controls](session-controls.md) for structured questions, native
fork/compaction options, attachment fallbacks, MCP Apps and bounded replay.
Cursor SDK needs a Node installation and an SDK directory containing
`node_modules/@cursor/sdk`, selected by `Request.CursorSDK.SDKDir` or
`A3_CURSOR_SDK_DIR`. Its authentication and sandbox options live in `pkg/cursorsdk`.
