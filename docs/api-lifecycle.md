---
title: API And Lifecycle
---

The public package is `github.com/grafana/a3/pkg/a3`. Its central model is an
independent `Run` started by a `Client`.

## Client

`a3.NewClient` returns the client and a cleanup function. The client owns the
lifecycle of every subprocess it starts; calling cleanup tears down any runs it
is still tracking. The cleanup function is safe to call once and is an
idempotent no-op afterwards, so `defer cleanup()` is the usual pattern.

Create a client with defaults:

```go
client, cleanup := a3.NewClient()
defer cleanup()
```

Set an explicit state directory:

```go
client, cleanup := a3.NewClient(a3.WithStateDir("/tmp/a3-state"))
defer cleanup()
```

Tests can inject a process runner with `a3.WithProcessRunner`.

## Request

`a3.Request` describes one provider invocation:

```go
req := a3.Request{
	Provider:     a3.ProviderCodex,
	Prompt:       "Summarize this repository.",
	Conversation: conversationID,
	ExtraArgs:    []string{"--model", "gpt-5.5"},
	Env:          []string{"EXAMPLE=1"},
	OutputLogDir: "/tmp/a3-agent-logs",
}
```

Key fields:

| Field | Purpose |
| --- | --- |
| `Provider` | One of `claude`, `codex`, `gemini`, `qwen`, `opencode`, or `testecho`. |
| `Prompt` | Initial prompt or one-shot input. |
| `Workdir` | Provider process working directory. |
| `Conversation` | Encoded provider session values. |
| `ExtraArgs` | Native provider arguments appended after A3 command construction. |
| `Env` | Extra environment entries appended to the process environment. |
| `OutputLogDir` | Optional directory for timestamped stdout and stderr logs. |
| `TestEchoMode` | Test-only mode for the `testecho` provider. |

## Start, Events, Send, Wait

Use `Start` for streaming events or interactive input:

```go
run, err := client.Start(ctx, a3.Request{
	Provider: a3.ProviderCodex,
	Prompt:   "Summarize this repository.",
})
if err != nil {
	return err
}

go func() {
	for event := range run.Events() {
		fmt.Println(event.Type, event.Data)
	}
}()

if err := run.Send(ctx, a3.Message{Text: "follow-up"}); err != nil {
	return err
}

result, err := run.Wait(ctx)
```

`Run.Events()` yields:

| Event | Meaning |
| --- | --- |
| `started` | Process started; data includes PID and process group. |
| `stdout` | One captured stdout line. |
| `stderr` | One captured stderr line. |
| `exit` | Process exited; data includes exit details. |

`Send` writes normalized line input to the provider stdin. `Wait` blocks until
the process exits or the context is canceled. A canceled wait does not kill the
process; call `Shutdown` or `Kill` to stop the run.

## Ask

Use `Ask` for a one-shot request:

```go
result, err := client.Ask(ctx, a3.Request{
	Provider: a3.ProviderCodex,
	Prompt:   "Summarize this repository.",
})
if err != nil {
	return err
}

fmt.Print(result.Output)
```

`Ask` is layered on `Start` and `Wait`. For `testecho` echo mode it sends the
prompt through stdin, since that helper is designed to exercise stdin/stdout
behavior.

## Result

`a3.Result` contains:

| Field | Purpose |
| --- | --- |
| `RunID` | A3-generated run identifier. |
| `Provider` | Provider used by the run. |
| `Output` | Captured stdout with line endings. |
| `Stderr` | Captured stderr with line endings. |
| `ExitCode` | Provider exit code, or `-1` when unavailable. |
| `Conversation` | Conversation ID for the request. |
| `OutputLogPaths` | Output log file paths by stream when output logging is enabled. |

## Shutdown And Kill

Try graceful shutdown first:

```go
ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
defer cancel()

if err := run.Shutdown(ctx); err != nil {
	_ = run.Kill(context.Background())
}
```

`Shutdown` sends `SIGTERM` to the process group and waits for exit. `Kill` sends
`SIGKILL` and waits for exit.

## Conversations

Conversation IDs encode provider-specific session identifiers as base64url query
strings:

```go
id := a3.EncodeConversation(map[string]string{
	"codex": "codex-session-id",
})

codexID, err := id.Get(a3.ProviderCodex)
```

`WithProvider` updates one provider value while preserving the others:

```go
next, err := id.WithProvider(a3.ProviderClaude, "claude-session-id")
```
</content>
