# a3 AI UI

`github.com/grafana/a3/pkg/ai-ui` connects an a3 conversation to the Vercel AI
SDK `UIMessage` protocol. It accepts the request body produced by
`DefaultChatTransport` and writes the SSE stream consumed by `useChat` from
`@ai-sdk/react` or `@ai-sdk/svelte`.

The package projects a3's ordered provider-neutral stream, including conversation
lifecycle, native continuation discovery, live assistant text, and coding
activity, without exposing provider protocol types. Conversation and activity
updates use stable IDs so the Vercel client reconciles lifecycle changes such as
running to completed in place.
Authentication, persistence, and fan-out remain in the application.

## Start and serve a conversation

```go
http.Handle("/api/chat", aiui.NewHandler(client,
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
))
```

`NewHandler` validates POST requests up to 1 MiB, decodes the message, sets the
a3 prompt from its latest user text, and calls `ServeChat`. `ServeChat` works
with every a3 provider through the same `Conversation.Stream` contract. Set
`Chat.Finished` when the application needs to persist `result.Continuation` or
log the detailed backend error. Use `DecodeMessage` and `ServeChat` directly
when an application needs to control the HTTP lifecycle itself.

`ContinueConversation`, the default disconnect policy, lets a3 settle independently
of the HTTP request. `CancelConversation` gracefully stops a3 when the request ends.
In either case, `ServeChat` returns only after the a3 result has settled.
`NewHandler` and `ServeChat` are deliberately one-shot APIs and reject
`a3.InteractionRelay`; use an application-owned `Session` for provider-initiated
permissions, questions, and forms.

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

## Relay interactions across HTTP slices

`StartSession` starts one native conversation that can span several
`DefaultChatTransport` POSTs. Set `Request.Interactions` to
`a3.InteractionRelay`, retain the returned `*Session` in an authenticated
application registry keyed by `Message.ChatID()`, and pass each decoded
`Message` to `Session.Serve`:

```go
session, err := aiui.StartSession(r.Context(), client, a3.Request{
	Provider:     a3.Codex,
	Prompt:       message.UserText(),
	Workdir:      workdir,
	Interactions: a3.InteractionRelay,
}, aiui.ChatOptions{MessageID: "assistant-1"})
if err != nil {
	// Return an application-safe HTTP error.
}

slice, err := session.Serve(r.Context(), w, message)
if slice.Complete {
	// Delete this session from the application registry now, even when err
	// reports the provider's terminal failure. slice.Result is settled.
}
```

The first `Serve` validates the original user message. When a pending
interaction arrives, it projects all events through its replay cursor, emits an
AI SDK tool part, finishes that SSE slice with `finishReason: "tool-calls"`, and
returns `SliceResult{Complete: false}` without waiting for or stopping the
conversation. The next POST must contain the exact pending response. `Serve`
validates the authenticated chat ID, stable assistant message ID, tool and
approval IDs, normalized input, and response shape before opening SSE or
calling `Conversation.RespondInteraction`. Stale, duplicate, forged, and
mismatched responses are rejected.

Exactly binary allow-once/deny permissions use `tool-approval-request` and the
AI SDK's `addToolApprovalResponse`. Scoped permissions, questions, and forms use
a synthetic `dynamic-tool` and `addToolOutput`. Configure the client to submit
completed interactions automatically:

```ts
sendAutomaticallyWhen: options =>
  lastAssistantMessageIsCompleteWithToolCalls(options) ||
  lastAssistantMessageIsCompleteWithApprovalResponses(options)
```

For a form containing any secret question, keep every answer out of AI SDK
message history. Store only a redacted tool output and send the real response
in the per-call, namespaced body:

```ts
await chat.addToolOutput({
  tool: "a3_interaction",
  toolCallId: interactionId,
  output: { redacted: true },
  options: {
    body: {
      a3: {
        interactionResponse: {
          interactionId,
          answers: [{ questionId, values: [secret] }],
        },
      },
    },
  },
});
```

Use per-call `options.body`, not persistent transport body configuration, and
exclude this namespaced field from request logging. The application owns
authentication, registry locking, TTLs, and cleanup. An interrupted initial
slice can retry from the last successfully projected event. Remove a session
only after `SliceResult.Complete`, or explicitly call `Session.Stop` during
authenticated expiry cleanup.

If a continuation was accepted but its SSE connection failed, retrying the
same normalized continuation resumes from the projection cursor without
sending a second provider response. If provider timeout, resolution, or stop
wins the race first, the stale POST returns `a3.ErrInteractionClosed` before
opening SSE; retry it once to drain the terminal replay without provider I/O.
A secret retry reuses that normalized continuation and its redacted persisted
tool output, but must omit the ephemeral top-level `a3.interactionResponse`
because the response has already been accepted or rejected.

With the default `ContinueConversation` policy, an HTTP disconnect ends only
that stream subscriber. `CancelConversation` stops and settles the underlying
conversation and returns a complete slice so the application can remove it.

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
`ContinuationEvent` becomes `data-continuation`, an `InteractionEvent` becomes
persistent `data-interaction`, and an `ActivityEvent` becomes
persistent `data-activity` with its stable ID, kind, status, label, detail,
Unicode text offset, and timestamp. `NamedData` emits application-owned
`data-{name}` updates but reserves `conversation`, `continuation`, `activity`,
and `interaction` for a3's normalized schemas. `FinishMetadata` lets a durable
stream replace
partial message metadata with settled metadata on the final chunk.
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
