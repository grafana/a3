---
title: Providers
layout: page
---

a3 runs seven production coding-agent providers behind the root `a3.Provider`
string type. Select one with `a3.Claude`, `a3.Codex`, `a3.Gemini`,
`a3.Cursor`, `a3.Qwen`, `a3.Opencode`, or `a3.Pi`.

Provider-specific command construction, resume behavior, structured event
parsing, continuation capture, and error interpretation live in a3's internal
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
arguments that a3 does not manage itself.

## Skill compatibility

Executable discovery and skill inspection serve different purposes.
`DiscoverProviders` remains a cheap, stable PATH lookup: it does not launch a
provider, probe a version, or retrieve a catalog. `InspectSkills` performs a
fresh inspection of one selected executable and workdir. It may start a
short-lived read-only structured protocol. Its result combines observations
from the installed executable with process controls implemented by the adapter:

```go
inspection, err := a3.InspectSkills(ctx, a3.SkillInspectionRequest{
	Provider:    a3.Codex,
	Workdir:     repoDir,
	CommandPath: customCodex,
})
if err != nil {
	return err
}
for _, skill := range inspection.Skills {
	fmt.Println(skill.Name, skill.Location)
}
```

Calling `InspectSkills` again performs another probe. A provider or version
without an authoritative structured catalog returns a successful inspection
with `SkillCatalogUnsupported`; missing executables, canceled contexts,
transport failures, and malformed structured responses return errors. Catalogs
are sorted by name and location, preserve duplicate names at different
locations, and never expose full SKILL.md instructions.

The CLI renders the same result as a table or stable JSON:

```sh
a3 skills --provider codex --workdir .
a3 skills --provider codex --workdir . --json
```

### Policy guarantees

Set `Request.Skills` on `Client.Start` or `Client.Ask` to apply a policy to one
conversation and all child work inside its provider process. `StartCommand`
ignores the policy because it executes the caller's `CommandSpec` exactly. The
policy's zero value preserves the provider's current behavior. `SkillModeNone`
requests an empty registry, `SkillModeOnly` selects a set of skill names, and
`SkillModeExcept` excludes a set of skill names. The
`github.com/grafana/a3/pkg/skills` package builds one policy per mode:
`skills.Allow(names...)`, `skills.Deny(names...)`, `skills.None()`, and
`skills.Default()`. Additional process-local roots use
`SkillPolicy.ExtraRoots` where inspection reports support; supported
combinations may depend on the selected mode and are validated at startup.

`SkillEnforcementExact` means excluded skills are unavailable through the
provider's native skill registry or tool for that process and its descendants.
It is not a filesystem security boundary: ordinary read, shell, or equivalent
tools may still access a SKILL.md file. `SkillEnforcementModelOnly` is weaker:
it hides or denies skills to the model but may not prevent direct user
invocation. A caller must set `AllowModelOnly` to accept that weaker guarantee.
Unsupported guarantees return an error wrapping `ErrSkillPolicyUnsupported`
before a3 submits the initial prompt or model turn.

```go
conversation, err := client.Start(ctx, a3.Request{
	Provider: a3.Pi,
	Prompt:   "Review the change.",
	Skills:   skills.Allow("review"),
})
if err != nil {
	return err
}
```

a3 uses only process-local flags, environment/config content, structured
runtime calls, and temporary supplemental files. It does not call persistent
provider configuration APIs or mutate user/project settings. Temporary policy
files are removed on startup failure, normal completion, stop, and client
cleanup. Typed policies reject conflicting provider-native skill arguments
instead of silently merging two sources of configuration.

### Provider and version limitations

The table summarizes current adapters. `InspectSkills` combines installed
structured protocol results with the process-local controls implemented by the
provider adapter. `Client.Start` validates the requested mode and option
combination before submitting a prompt, and providers with a live verification
surface can recheck the effective registry during startup.

| Provider | Structured catalog | None / Only / Except | Extra roots | Native skill activity | Notes |
| --- | --- | --- | --- | --- | --- |
| Claude | Unsupported | Unsupported | No | Native | a3 does not start an agent to harvest initialization metadata; only the exact native `Skill` tool is activity evidence. |
| Codex | Complete or partial when app-server `skills/list` is available | Unsupported | Feature-probed | Native when the dedicated app-server skill surface is available | a3 never calls the persistent `skills/config/write` API. |
| Gemini | Unsupported | Model-only when process-local `--policy` is available | No | Native | Requires `AllowModelOnly`; a3 does not parse `gemini skills list` terminal output. |
| Cursor | Unsupported | Unsupported | No | Unsupported | ACP's generic command list has no stable skill discriminator and is not relabeled as a catalog. |
| Qwen | Complete or partial when Serve advertises `workspace_skills` | Unsupported | No | Native when the structured Serve protocol is available | Cold catalogs use the advertised structured ACP preheat route; terminal skill listings are never parsed. |
| OpenCode | Complete when `debug skill` is available | Model-only | No | Native | Process-local permission content requires `AllowModelOnly`; older binaries report unsupported. |
| Pi | Complete when RPC `get_commands` is available | Exact when structured flag probes succeed | Feature-probed for default-mode additions | Unsupported | Inspection probes `--no-skills`, repeated `--skill` locations, and additive skill roots. Exact policies also verify the live registry before the first prompt. Extra roots cannot be combined with exact selection. |

Native activation is reported through the existing `ActivityEvent` with
`Kind == ActivityKindSkill`; there is no separate skill event. a3 accepts only
exact provider-native evidence (`Skill`, `activate_skill`, or `skill`, plus the
dedicated Codex app-server event) and never infers activation from generic file
reads or command names. In particular, a Pi read of SKILL.md remains an
ordinary file/tool activity.

Every skill activity preserves its native activity lifecycle and `ThreadID`.
Codex can therefore attribute skill activation to an interleaved child thread.
Providers that do not expose structured child identity emit root activity with
an empty `ThreadID`; a3 does not fabricate one. The policy itself still applies
to the whole provider process, including child work.

## Interaction compatibility

Provider-initiated permissions and questions are ordinary
`Conversation.Stream` content. `Capabilities.Interactions` reports whether the
selected native integration can emit a structured `InteractionEvent`; a3 does
not infer prompts from plain process output.

| Provider | Structured interactions | Native prompts mapped | Accepted replies |
| --- | --- | --- | --- |
| Claude | Yes | Tool-use permission requests | Allow, deny, or cancel |
| Codex | Yes | Command, file-change, and permission approvals; user-input questions | One offered choice, free text when `AllowText` is true, or cancel |
| Gemini | No | — | — |
| Cursor | No | — | — |
| Qwen | No | — | — |
| OpenCode | No | — | — |
| Pi | Yes | Extension UI select, confirm, input, and editor requests | One offered choice, text for input/editor, or cancel |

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
There is no auto-approval. Secret response values are sent only to the provider
and never enter stream events, replay, hooks, logs, or returned errors.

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
| Claude | No | No | Sub-agent details are not mapped from Claude's current a3 process stream. |
| Codex | Yes | Yes | App-server collaboration records provide parent/child lifecycle, and notification thread IDs attribute interleaved output. |
| Gemini | No | No | Child identity is not exposed through a3's current stream mapping. |
| Cursor | No | No | Child identity is not exposed through a3's current stream mapping. |
| Qwen | No | No | Qwen has sub-agent hooks, but a3 does not consume a separate hook transport. |
| OpenCode | No | No | Child sessions are not mapped from a3's current JSON process stream. |
| Pi | No | No | Sub-agent behavior is extension-dependent and has no stable core RPC mapping in a3. |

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
