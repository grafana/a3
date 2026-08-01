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

Attach lifecycle consumers with `a3.WithRunHandler`:

```go
client, cleanup := a3.NewClient(a3.WithRunHandler(handler))
defer cleanup()
```

`RunHandler` is a small provider-neutral hook for best-effort consumers such as
logging, metrics, or telemetry. It receives `RunStarted`, `RunEvent`, and
`RunFinished` callbacks for each run. `RunStarted` may return a context that is
passed to the later callbacks for that same run. `WithRunHandler` is additive,
so callers can pass it more than once to notify multiple handlers.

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
| `Provider` | One of `claude`, `codex`, `gemini`, `qwen`, `opencode`, `pi`, or `testecho`. |
| `Prompt` | Initial prompt or one-shot input. |
| `Workdir` | Provider process working directory. |
| `Conversation` | Encoded provider session values. |
| `ExtraArgs` | Native provider arguments appended after A3 command construction. |
| `Env` | Extra environment entries appended to the process environment. |
| `OutputLogDir` | Optional directory for timestamped stdout and stderr logs. |
| `O11y` | Optional launcher wrapping for agent observability capture. |
| `TestEchoMode` | Test-only mode for the `testecho` provider. |

## Provider Discovery

Use `a3.DiscoverProviders(ctx)` to inspect which supported production provider
CLIs are available before starting a run:

```go
providers, err := a3.DiscoverProviders(ctx)
if err != nil {
	return err
}
for _, provider := range providers {
	fmt.Println(provider.Provider, provider.Available, provider.Command, provider.Path)
}
```

Discovery returns Claude, Codex, Gemini, Qwen, opencode, and Pi in stable
order. It does not include the test-only `testecho` provider. Missing
executables are returned with `Available` set to `false`; they do not fail the
whole call.

The checked command respects the same executable overrides used for process
startup: `A3_CLAUDE_BIN`, `A3_CODEX_BIN`, `A3_GEMINI_BIN`, `A3_QWEN_BIN`,
`A3_OPENCODE_BIN`, and `A3_PI_BIN`.

## Start, Stream, Send, Wait

Use `Start` for streaming assistant text or interactive input:

```go
job, err := client.Start(ctx, a3.Request{
	Provider: a3.ProviderCodex,
	Prompt:   "Summarize this repository.",
})
if err != nil {
	return err
}

for event := range job.Stream(ctx) {
	fmt.Print(event.Delta)
}

if err := job.Send(ctx, a3.Message{Text: "follow-up", More: true}); err != nil {
	return err
}

if err := job.Send(ctx, a3.Message{}); err != nil {
	return err
}

response, err := job.Wait(ctx)
```

`Stream(ctx)` yields provider-neutral `StreamEvent` values. `Delta` is the new
assistant text and `Text` is the complete assistant message accumulated so far.
Provider-native assistant events use the logical stream ID `agent`; plain
stdout fallback events use `stdout`.
Providers without native streaming still use the same API; a3 emits one or more
events from the output it can observe and closes the stream when the job is
done.

`Run.Events()` yields:

| Event | Meaning |
| --- | --- |
| `started` | Process started; data includes PID and process group. |
| `stdout` | One captured stdout line. |
| `stderr` | One captured stderr line. |
| `exit` | Process exited; data includes exit details. |

`Events()` is the raw process stream. Prefer `Stream(ctx)` for assistant text
unless you explicitly need stdout, stderr, or lifecycle events.

`Send` writes normalized input to the provider. Set `Message.More` when more
input will follow; send the zero `Message{}` to mark input complete without
adding text. `Wait` blocks until the process exits or the context is canceled
and returns the final `Response`. A canceled wait does not kill the process;
call `Stop(false)` or `Stop(true)` to stop the job.

## Ask

Use `Ask` for a one-shot request:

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

`Ask` is layered on `Start` and `Wait`. For `testecho` echo mode it sends the
prompt through stdin, since that helper is designed to exercise stdin/stdout
behavior. Pi uses JSONL RPC: `Start` sends the initial prompt, `Send` submits
later messages with steering behavior, and `Wait` returns the session ID in
`Response.Conversation`.
Select Pi's backing model provider with native arguments such as `ExtraArgs:
[]string{"--provider", "anthropic", "--model", "claude-sonnet-4-5"}`;
authentication comes from that backing provider.

## Pool

Use `Pool` to enqueue many independent prompts while keeping only the client's
configured maximum number of agents active:

```go
client, cleanup := a3.NewClient(a3.WithMaxConcurrent(4))
defer cleanup()

pool, err := a3.NewPool(client)
if err != nil {
	return err
}
defer pool.Close()

jobs := make([]*a3.PoolJob, 0, len(paths))
for _, path := range paths {
	job, err := pool.EnqueuePrompt(ctx, a3.Request{
		Provider: a3.ProviderCodex,
		Workdir:  repoDir,
	}, "Review "+path)
	if err != nil {
		return err
	}
	jobs = append(jobs, job)
}

for _, job := range jobs {
	result, err := job.Wait(ctx)
	if err != nil {
		return err
	}
	fmt.Print(result.Output)
}
```

Waiting over the saved jobs preserves submission order. If completion order is
enough, keep that policy in user code with `PoolJob.Done`:

```go
type completedJob struct {
	Job    *a3.PoolJob
	Result a3.Result
	Err    error
}

func completedJobs(ctx context.Context, jobs ...*a3.PoolJob) <-chan completedJob {
	out := make(chan completedJob, len(jobs))

	var wg sync.WaitGroup
	wg.Add(len(jobs))
	for _, job := range jobs {
		go func(job *a3.PoolJob) {
			defer wg.Done()
			select {
			case <-job.Done():
				result, err := job.Wait(context.Background())
				out <- completedJob{Job: job, Result: result, Err: err}
			case <-ctx.Done():
			}
		}(job)
	}

	go func() {
		wg.Wait()
		close(out)
	}()
	return out
}
```

`Pool` uses `WithMaxConcurrent` as the active-agent concurrency knob. The
default client limit is 3. `Pool` rejects clients configured with unlimited
concurrency, because large queues need a finite active-agent cap.

A pool accepts up to `PoolMaxQueueSize` queued jobs waiting behind active
workers. `PoolMaxQueueSize` is 1000.
`PoolJob.ID()` returns a pool-local string such as `a3-pool-1`; it is useful
for correlating queued work but is not persisted as run state.

Every pool job is independent: `Pool` copies submitted requests, clears `Request.Conversation`,
and never resumes provider context from another job.
When a job finishes or fails to start, its worker immediately claims the next
queued prompt.

`Enqueue` and `EnqueuePrompt` return `ErrPoolClosed` after `Close` has been
called. When the waiting queue is full, calls to `Enqueue` or `EnqueuePrompt`
return `ErrPoolQueueFull` immediately instead of blocking or starting another
agent. `PoolJob.Wait` returns the provider result and error for that single
prompt; canceling the wait context does not cancel the job, but canceling the
context passed to `Enqueue` cancels the job before or during execution.

The CLI uses the same mechanism when `a3 ask` receives multiple prompt files:

```sh
a3 ask --provider codex --prompt-file prompts/a.md --prompt-file prompts/b.md
```

Repeated prompt files are independent agent calls. The CLI prints each result
when it finishes, so output order is not guaranteed.

## Response

`a3.Response` contains:

| Field | Purpose |
| --- | --- |
| `RunID` | A3-generated run identifier such as `a3-job-20260801T203142-a1b2c3d4e5f6`. |
| `Provider` | Provider used by the run. |
| `Message` | Provider-neutral assistant response assembled from `Stream`. |
| `Output` | Captured stdout with line endings. |
| `Stderr` | Captured stderr with line endings. |
| `ExitCode` | Provider exit code, or `-1` when unavailable. |
| `Conversation` | Conversation ID for the request. |
| `StartedAt` | Time the provider process started. |
| `FinishedAt` | Time the run finished. |
| `Duration` | Elapsed time from `StartedAt` to `FinishedAt`. |
| `OutputLogPaths` | Output log file paths by stream when output logging is enabled. |

When `Request.OutputLogDir` is set, a3 records provider stdout and stderr to
timestamped files and returns their paths in `Result.OutputLogPaths`. The CLI
prints those paths after the run so raw provider output can be inspected outside
the terminal log. For Pi, the stdout log contains raw RPC JSONL, including
messages, tool calls and results, and extension payloads; treat it as sensitive
transcript data even though `Response.Message` contains normalized assistant
text.

## Run Lifecycle Metadata

`RunInfo` is the start payload delivered to `RunHandler.RunStarted` and the
shape persisted for `a3 ps`/state listing. It includes run identifiers, task
name, provider, workdir, process IDs, status, conversation, and start/update
timestamps.

Safe capture fields include:

| Field | Meaning |
| --- | --- |
| `ModelName` | Explicit model name parsed from provider model arguments when a3 can identify one. |
| `CommandPath` | Provider executable path used for the run. |
| `CommandArgCount` | Count of provider command arguments, without storing the full argument list. |
| `OutputLogDir` | Directory requested for stdout/stderr log files, delivered to handlers but not persisted in run state. |

The prompt is available to in-process run handlers for explicit opt-in uses,
but it is not persisted in run state. Full provider arguments and environment
values are not stored in `RunInfo`; a3 records the command path and argument
count instead.

## Shutdown And Kill

Use `Stop` for the public API:

```go
if err := job.Stop(false); err != nil {
	return err
}

if err := job.Stop(true); err != nil {
	return err
}
```

`Stop(false)` sends the provider a graceful termination signal and waits for it
to exit. `Stop(true)` forces termination and waits for exit. A completed job
returns nil. Otherwise the error reports a failed signal or kill request. The
agent's eventual non-zero exit status is returned by `Wait` or `Err`, not
`Stop`. The CLI maps the same behavior to interrupts: first Ctrl+C starts
graceful shutdown, second Ctrl+C forces the run to quit.

`Shutdown` and `Kill` remain lower-level helpers for callers that need explicit
contexts:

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
