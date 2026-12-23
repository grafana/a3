# a3 AI UI

`github.com/grafana/a3/pkg/ai-ui` connects an a3 conversation to the Vercel AI
SDK `UIMessage` protocol. It accepts the request body produced by
`DefaultChatTransport` and writes the SSE stream consumed by `useChat` from
`@ai-sdk/react` or `@ai-sdk/svelte`.

The package projects a3's ordered provider-neutral stream, including conversation
lifecycle, native continuation discovery, live assistant text, coding activity,
and provider-initiated interactions, without exposing provider protocol types.
Conversation, activity, and interaction updates use stable IDs so the Vercel
client can reconcile lifecycle changes in place.
Authentication, persistence, and fan-out remain in the application.

## Start and serve a conversation

```go
handler := aiui.NewHandler(client,
	func(r *http.Request, message aiui.Message) (aiui.Chat, error) {
		return aiui.Chat{
			Request: a3.Request{
				Provider: configuredProvider,
				Workdir:  workdir,
			},
			Options: aiui.ChatOptions{
				DisconnectPolicy: aiui.CancelConversation,
			},
		}, nil
	},
)

http.Handle("/api/chat", handler)
http.Handle("/api/interactions/reply", handler.InteractionReplies(authorizeInteractionReply))
```

`NewHandler` validates POST requests up to 1 MiB, decodes the message, sets the
a3 prompt from its latest user text, and calls `ServeChat`. `ServeChat` works
with every a3 provider through the same `Conversation.Stream` contract. Set
`Chat.Finished` when the application needs to persist `result.Continuation` or
log the detailed backend error. Use `DecodeMessage` and `ServeChat` directly
when an application needs to control the HTTP lifecycle itself. Direct
`ServeChat` calls are not registered with a `Handler`, so applications using
that lower-level path must also own interaction reply routing; use `NewHandler`
for the built-in authenticated reply endpoint.

`InteractionReplies` is a separate POST endpoint for conversations started by
that `Handler`. Its `InteractionReplyAuthorizer` receives the request and the
submitted conversation ID; it must authenticate the caller and verify that the
caller may control that conversation. Authorization happens before live
conversation lookup, and a nil authorizer rejects every request. Keep the
endpoint behind the application's normal authentication middleware as well.

The browser submits the stable IDs from `data-conversation` and
`data-interaction` with one normalized response:

```json
{
  "conversationId": "a3-conversation-...",
  "interactionId": "permission-1",
  "response": {
    "choiceIds": ["allow"],
    "text": "",
    "cancel": false
  }
}
```

A successful reply returns `204 No Content`. Invalid responses return 400,
unknown or expired conversations/interactions return 404, completed prompts
return 409, and provider transport failures return 502. Response bodies use
generic HTTP text and never include submitted values or provider error detail.
The live-conversation registration is removed when the chat handler settles.

`ContinueConversation`, the default disconnect policy, lets a3 settle independently
of the HTTP request. Once the browser is gone, it safely cancels pending and
future interactions rather than leaving the provider waiting.
`CancelConversation` gracefully stops a3 when the request ends. In either case,
`ServeChat` returns only after the a3 result has settled.

The preparation callback receives a validated, deliberately small `Message`.
Use `ChatID` to load conversation state, `ID` for the triggering message,
`Trigger` to distinguish submit from regeneration, and `UserMetadata` for
application-owned metadata. `NewHandler` sets `Request.Prompt` from `UserText`
after preparation, so the callback only needs to supply trusted server-side a3
settings.

`ChatOptions` keeps transport customization explicit:

- `MessageID` and `TextPartID` provide durable UI IDs. `ServeChat` derives empty
  values from the a3 conversation; `PipeStream` generates them.
- `MessageMetadata` is attached at message start and `FinishMetadata` can replace
  it when the stream settles.
- `InitialData` sends application data before conversation events. Use `NamedData`
  for updates captured after the stream starts.
- `PublicError` is the only backend error text sent to the browser. Detailed
  errors remain in the return value and `Chat.Finished` callback.
- `DisconnectPolicy` selects `ContinueConversation` or `CancelConversation` as described
  above.

## Project a captured stream

Durable workers can capture `a3.StreamEvent` values and the settled result,
then replay them into an HTTP response without transferring ownership of the
conversation to that request:

```go
chunks := make(chan aiui.Chunk, len(record.Events)+2)
chunks <- aiui.NamedData(aiui.Data{
	Name:  "lane-status",
	ID:    record.LaneID,
	Value: map[string]any{"phase": "queued"},
})
for _, event := range record.Events {
	chunks <- aiui.Event(event)
}
chunks <- aiui.Finish(record.Result, record.Err)
close(chunks)

result, err := aiui.PipeStream(r.Context(), w, chunks, aiui.ChatOptions{
	MessageID:       record.MessageID,
	MessageMetadata: map[string]any{"state": "partial"},
	FinishMetadata:  map[string]any{"state": "settled"},
	PublicError:     "The agent could not complete the request.",
})
```

`Chunk` is opaque: construct it with `Event`, `NamedData`, `Finish`, or `Abort`.
`Event` accepts a3's closed provider-neutral stream interface and preserves
event order. A `ConversationEvent` becomes persistent `data-conversation`, a
`ContinuationEvent` becomes `data-continuation`, an `ActivityEvent` becomes
persistent `data-activity`, and an `InteractionEvent` becomes persistent
`data-interaction`. Interaction parts carry the prompt shape and stable ID used
by `InteractionReplies`; terminal response data is omitted whenever `secret` is
true. `NamedData` emits application-owned `data-{name}` updates but reserves
`conversation`, `continuation`, `activity`, and `interaction` for a3's
normalized schemas. New library events use the following literal names; only
these concrete keys are additionally reserved:

| Go event | Data name | Wire part type |
| --- | --- | --- |
| `ReasoningEvent` | `a3.reasoning` | `data-a3.reasoning` |
| `ContextUsageEvent` | `a3.contextUsage` | `data-a3.contextUsage` |
| `CompactionEvent` | `a3.compaction` | `data-a3.compaction` |
| `NoticeEvent` | `a3.notice` | `data-a3.notice` |
| `ExtensionStatusEvent` | `a3.extensionStatus` | `data-a3.extensionStatus` |
| `ExtensionWidgetEvent` | `a3.extensionWidget` | `data-a3.extensionWidget` |
| `EditorTextEvent` | `a3.editorText` | `data-a3.editorText` |
| `SessionOptionsEvent` | `a3.sessionOptions` | `data-a3.sessionOptions` |
| `SessionTreeEvent` | `a3.sessionTree` | `data-a3.sessionTree` |
| `ReplayGapEvent` | `a3.replayGap` | `data-a3.replayGap` |
| `GoalEvent` | `a3.goal` | `data-a3.goal` |
| `SessionBusyEvent` | `a3.sessionBusy` | `data-a3.sessionBusy` |

The existing `data-conversation`, `data-continuation`, `data-activity`,
`data-interaction` and `data-thread` spellings stay unchanged. Bare names such as
`notice` remain available to applications, so an application `data-notice` and
library `data-a3.notice` can appear in the same stream. Other `a3.*` names are
also available unless explicitly reserved above.

Vercel treats the entire suffix after `data-` as a literal key. Match
`part.type === "data-a3.notice"` in a browser consumer and use the quoted key
`"a3.notice"` in `UIMessage` data types and `dataSchemas`/`dataPartSchemas`;
it is not a nested `a3.notice` property path:

```ts
type ChatMessage = UIMessage<unknown, {
  notice: { message: string }; // application-owned
  "a3.notice": { id: string; level: string; title: string; message: string;
    source: string; customType: string };
}>;
```

`FinishMetadata` lets a durable stream replace partial message metadata with
settled metadata on the final chunk.
`PipeStream` returns when it receives a terminal `Finish` or `Abort`; a source
that closes without one returns an error. Detailed errors remain in the return
value while only `PublicError` is sent to the browser.

### Conversation data

Every lifecycle snapshot uses the durable a3 conversation ID as its stable part ID,
so the browser reconciles running and terminal updates in place. The
full wire shape is:

```json
{
  "type": "data-conversation",
  "id": "a3-conversation-...",
  "data": {
    "state": "running",
    "provider": "codex",
    "capabilities": {
      "interrupt": true,
      "followUp": false,
      "interactions": true
    },
    "pid": 43122,
    "pgid": 43122,
    "exitCode": -1,
    "time": "2026-08-04T22:00:00Z"
  }
}
```

`capabilities` is the conversation capability snapshot and remains stable across its
running and terminal updates. Capabilities describe whether the selected
provider mode implements an operation, not whether the operation is currently
valid; applications should also consider lifecycle state and handle errors from
the operation itself. Frontends reading conversation parts persisted by older a3
versions should treat an absent capability as `false`.

PID and PGID expose the underlying provider subprocess for developer diagnostics.
They are host-local, short-lived values and must not be used as
browser-supplied control identifiers; use the durable a3 conversation ID for stop or
lookup operations. Applications that expose this stream beyond a trusted local
environment should account for that disclosure.

### Interaction data

Running provider prompts use their interaction ID as the persistent part ID:

```json
{
  "type": "data-interaction",
  "id": "permission-1",
  "data": {
    "kind": "permission",
    "status": "running",
    "title": "Run tests",
    "prompt": "Allow go test?",
    "choices": [
      {"id": "allow", "label": "Allow", "description": "Run once"}
    ],
    "allowText": false,
    "multiple": false,
    "secret": false
  }
}
```

Render only the response forms described by `choices`, `allowText`, and
`multiple`. A secret terminal interaction reports its status but never includes
the response field.

The AI SDK's `finishReason: "stop"` means normal generation completion. It is
separate from a3's `ConversationStateStopped`, which means the conversation was deliberately
stopped or canceled. The terminal `data-conversation` domain event precedes the AI SDK
finish, error, or abort transport chunk.

`PipeStream` does not own or cancel an a3 conversation. If its HTTP context ends, it
returns `ErrAborted`; the application decides what happens to durable work.

## Complete React example

Run the complete React example from the repository root:

```sh
go run ./exp/examples/ai-ui -provider codex -workdir .
```

Then open <http://localhost:8080>. The page imports the official Vercel client
from an ESM CDN, so it requires browser internet access but no npm build step.
Pass any configured a3 provider to `-provider`; the HTTP and frontend APIs do
not change between providers.

The wire fixtures are tested in Go and against the pinned Vercel client itself:

```sh
go test ./pkg/ai-ui
(cd pkg/ai-ui/testdata && npm ci && npm test)
```

`testdata/namespaced-events.sse` is checked against the Go projector and the
pinned Vercel SDK transport, runtime message parts and literal schema keys.
`testdata/namespace-types.ts` also checks the SDK's TypeScript data-part types;
with an existing TypeScript compiler, run from `testdata`:

```sh
tsc --noEmit --strict --skipLibCheck --module NodeNext --target ES2022 namespace-types.ts
```
