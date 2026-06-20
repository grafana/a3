# Sigil instrumentation for a3

## Summary

Issue #177 asks for a plan to add Sigil instrumentation to a3. The goal is to
make a3 agent runs observable in Sigil without making the core process lifecycle
fragile or forcing Sigil configuration on every caller.

The recommended shape is a single, general run-lifecycle hook in `pkg/a3`, plus
an optional Sigil adapter package built on top of it. The core hook is not about
observability: it exposes the moments worth handling — start, per-run events, and
completion — and lets any number of sinks consume them. Sigil generation
recording is one sink. Structured logging is another. Metrics, audit trails, or
local debugging dumps could be more. Following issue #195, the interface
deliberately avoids "observer" vocabulary so observability reads as one use case
rather than the defining one.

a3 already emits run lifecycle moments internally: `pkg/a3/types.go` defines an
`Event` type (`started`, `stdout`, `stderr`, `exit`) and `Run.Events()` exposes a
channel of them, while `pkg/cesslog` is an existing consumer that captures a run's
streams to disk. The general hook formalizes and enriches that existing flow into
a push interface, so a sink does not have to range over a channel and reassemble
run context itself.

## Local context

The sibling `grafana/sigil` checkout shows the Go SDK as the production baseline
for generation recording. Its explicit lifecycle is:

- `StartGeneration` for one-shot generation recording.
- `StartStreamingGeneration` for streaming generation recording.
- `SetResult` when a run completes successfully.
- `SetCallError` when a run fails.
- `Shutdown` to flush pending generation export before process exit.

a3 already has a useful wrapper precedent in `pkg/cesslog/cesslog.go`: it wraps
processes without changing the process runner contract. That is the right spirit
for Sigil too. Instrumentation should be non-fatal, best-effort, and unable to
change provider process behavior.

## Recommended API shape

Add one small, general interface near the `Client` consumer surface in
`pkg/a3/types.go`. It describes a destination for run-lifecycle moments — a
`RunSink` — and says nothing about observability, logging, or any single
consumer:

```go
// RunSink receives the lifecycle of a single a3 run. Implementations are
// best-effort consumers: logging, telemetry, metrics, or local debugging.
// Sigil is one such sink, not the contract.
type RunSink interface {
	// RunStarted is called once when a run begins. The returned context is
	// passed back to RunEvent and RunFinished so a sink can carry a span,
	// generation handle, or correlation value across the run's lifetime.
	RunStarted(context.Context, RunInfo) context.Context
	// RunEvent is called for each lifecycle event (stdout, stderr, exit, …).
	RunEvent(context.Context, RunEvent)
	// RunFinished is called once when a run completes, with its final result.
	RunFinished(context.Context, RunResult)
}
```

The method vocabulary stays neutral (`Started` / `Event` / `Finished`) and the
payload types (`RunInfo`, `RunEvent`, `RunResult`) carry plain a3 facts —
request metadata, the existing `Event` data, and the final `Result`. No method
or field names a sink's purpose, so a logging sink and a Sigil sink implement
the exact same interface.

Then add a client option that attaches sinks:

```go
client, cleanup := a3.NewClient(a3.WithRunSink(sink))
```

`WithRunSink` should be additive so callers can attach more than one sink; when
several are registered, a3 fans each lifecycle call out to all of them and
isolates panics or errors so one sink cannot break another or the run. A small
exported `MultiSink(sinks ...RunSink) RunSink` helper documents that fan-out
shape for callers who prefer to compose explicitly.

This makes the two motivating consumers symmetric:

```go
// observability: an optional adapter, kept outside core a3
sigilSink := a3sigil.New(sigilClient, a3sigil.Options{AgentName: "a3"})

// logging: a sink that lives in or beside pkg/a3 with no extra dependencies
logSink := a3log.NewSink(logger)

client, cleanup := a3.NewClient(a3.WithRunSink(sigilSink), a3.WithRunSink(logSink))
```

Keep Sigil-specific code in the optional `a3sigil` adapter package, which
implements `RunSink` and translates lifecycle calls into Sigil generations. This
avoids forcing Sigil, OpenTelemetry, gRPC, or exporter dependencies into the base
package unless a caller opts in. A logging sink, by contrast, needs nothing
beyond the standard library and can ship with core a3, demonstrating that the
interface is genuinely general rather than Sigil-shaped.

## Run to Sigil mapping

This mapping is the responsibility of the `a3sigil` sink, not the core
interface. It is the worked example of how one sink turns the neutral
`RunInfo` / `RunEvent` / `RunResult` payloads into its own model. Start with one
a3 run mapped to one Sigil generation.

Use the a3 request and result fields as the stable first pass:

- `Request.Provider` maps to Sigil provider metadata.
- `Request.Prompt` maps to the user input message.
- `Result.Output` maps to the assistant output message.
- `Result.Stderr` is diagnostic metadata, not assistant content.
- `Result.ExitCode` controls success versus `SetCallError`.
- `ConversationID` maps to Sigil conversation metadata.
- `Result.OutputLogPaths` maps to debug metadata so reviewers can find raw logs.
- Run ID, task name, workdir, command path, command args policy, PID, PGID, and
  duration should be metadata.

Leave model, token usage, cost, and tool fields empty until a provider exposes
stable structured data. Guessing those fields would make the telemetry look
more precise than it is.

## Concrete a3 integration points

- `pkg/a3/types.go`: define `RunSink`, the `RunInfo` / `RunEvent` / `RunResult`
  payload structs, `WithRunSink`, and `MultiSink`. Keep the interface narrow,
  concrete, and free of any sink-specific vocabulary.
- `pkg/a3/run.go`: call the sink from `Client.start`, `Run.emit`, and `Run.wait`.
  The sink should see start metadata, stdout/stderr events, exit status, final
  output, errors, and cleanup. Reuse the existing `Event` already constructed in
  `emit` rather than inventing a parallel event path.
- `pkg/cesslog/cesslog.go`: use it as the model for wrapping behavior without
  changing core process semantics, and as the precedent for a logging consumer
  of run lifecycle data. Consider expressing a logging sink in the same `RunSink`
  terms so observability and logging share one extension point.
- `cmd/a3/render.go`: reuse or extract the Claude stream-json parsing only
  after the baseline run-level generation exists.
- `pkg/a3/taskfile.go`: add task YAML fields later, once the package API has
  settled.
- `cmd/a3/main.go` and `action.yml`: expose CLI/action configuration later via
  explicit flags and environment variables, not provider args.

## Provider-specific phases

Phase 1: baseline run-level generation for every provider. Record prompt,
stdout, stderr summary, exit code, provider, run ID, ConversationID,
OutputLogPaths, and timing. Use `StartGeneration` first unless streaming adds
clear review value immediately.

Phase 2: Claude stream-json enrichment. Claude already has structured streaming
output in `cmd/a3/render.go`; parse text, thinking, and tool-use events into
Sigil message parts only where the parser is covered by tests.

Phase 3: opencode enrichment. Sigil's local `plugins/opencode` captures session
ID, model ID, tokens, cost, tools, and terminal assistant messages. Use that
plugin as the reference for opencode-specific mapping after the baseline works.

Phase 4: Codex, Gemini, and Qwen enrichment. Add provider-specific parsing only
where those CLIs expose stable structured output. Otherwise keep the run-level
generation and metadata.

## Testing plan

Use TDD before implementing any API. Test the general `RunSink` interface first,
with a fake sink, before writing any Sigil-specific code:

- Fake-sink tests around `Client.Start` and `Client.Ask` asserting `RunStarted`,
  `RunEvent`, and `RunFinished` are called with the expected payloads.
- Event tests around `Run.emit` for stdout, stderr, and exit events.
- Completion tests around `Run.Wait`, nonzero exits, cancellation, and cleanup.
- Context-threading tests proving the context returned by `RunStarted` reaches
  `RunEvent` and `RunFinished`.
- Multi-sink tests proving `WithRunSink` is additive and `MultiSink` fans out to
  every sink.
- Non-fatal tests proving a sink that errors or panics cannot fail or hang a
  provider run, and cannot break a second sink.
- A logging-sink test as the second concrete consumer, so the interface is
  exercised by more than just Sigil.
- Adapter tests that assert Sigil generation payload shape without talking to a
  real Sigil service.
- CLI/action tests only after configuration is exposed.

The first adapter test should cover a successful testecho run. The second should
cover a nonzero exit and verify `SetCallError` is used. A shutdown test should
verify the adapter calls Sigil `Shutdown` during cleanup or provides a clear
caller-owned shutdown path.

## Risks and open questions

- Core dependency risk: importing Sigil directly into `pkg/a3` would pull
  observability dependencies into every a3 user. The general `RunSink` interface
  keeps the core dependency-free; only the optional `a3sigil` adapter pulls in
  Sigil, OpenTelemetry, gRPC, and exporters.
- Interface generality risk: a sink interface designed only around Sigil's
  generation lifecycle would leak observability concepts back into core a3.
  Validate generality by implementing a logging sink against the same interface
  before, or alongside, the Sigil sink — if logging needs fields the interface
  cannot express, the interface is still too Sigil-shaped.
- Streaming mode: `StartStreamingGeneration` may be the right long-term model,
  but `StartGeneration` is simpler for the baseline because a3 currently
  normalizes final output more strongly than structured message deltas.
- Content capture and redaction: prompts, stdout, stderr, and output logs can
  contain secrets. Default capture should be conservative, with explicit
  redaction controls before recording full content in shared environments.
- Provider parsing stability: Claude stream-json is the first enrichment target.
  Other providers should stay metadata-only until their structured output is
  stable enough to test.
- Shutdown ownership: if callers provide the Sigil client, they may expect to
  own `Shutdown`. If `a3sigil` creates the client, it should own shutdown and
  flush behavior.

## Bottom line

Add one small, general `RunSink` hook to core a3 first — neutral vocabulary, no
sink-specific fields — then build the optional `a3sigil` adapter as one sink on
top of it and a logging sink as another to prove the interface is general.
Record baseline run-level generations before provider-specific message parsing.
Keep the instrumentation non-fatal, test-first, and explicit about content
capture.
