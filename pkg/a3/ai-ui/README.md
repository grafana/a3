# A3 AI UI

`github.com/grafana/a3/pkg/a3/ai-ui` connects an A3 process to the Vercel AI
SDK `UIMessage` protocol. It accepts the request body produced by
`DefaultChatTransport` and writes the SSE stream consumed by `useChat` from
`@ai-sdk/react` or `@ai-sdk/svelte`.

The initial API supports user text, assistant text streaming, stable IDs,
message metadata, named data chunks, safe public errors, explicit aborts, and
the settled `a3.Result`. Authentication, persistence, and fan-out remain in the
application.

```go
http.Handle("/api/chat", aiui.NewHandler(client,
	func(r *http.Request, message aiui.Message) (aiui.Chat, error) {
		return aiui.Chat{
			Request: a3.Request{
				Provider: a3.ProviderCodex,
				Workdir:  workdir,
			},
			Options: aiui.ChatOptions{
				DisconnectPolicy: aiui.CancelProcess,
			},
		}, nil
	},
))
```

`NewHandler` validates POST requests up to 1 MiB, decodes the message, sets the
A3 prompt from its latest user text, and calls `ServeChat`. Set `Chat.Finished`
when the application needs to persist `result.Conversation` or log the detailed
backend error. Use `DecodeMessage` and `ServeChat` directly when an application
needs to control the HTTP lifecycle itself.

`ContinueProcess`, the default disconnect policy, lets A3 settle independently
of the HTTP request. `CancelProcess` gracefully stops A3 when the request ends.
In either case, `ServeChat` returns only after the A3 result has settled.

Run the complete React example from the repository root:

```sh
go run ./exp/examples/ai-ui -provider codex -workdir .
```

Then open <http://localhost:8080>. The page imports the official Vercel client
from an ESM CDN, so it requires browser internet access but no npm build step.

The wire fixtures are tested in Go and against the pinned Vercel client itself:

```sh
go test ./pkg/a3/ai-ui
(cd pkg/a3/ai-ui/testdata && npm ci && npm test)
```
