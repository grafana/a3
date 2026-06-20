# Sigil instrumentation for a3

## Summary

Issue #177 asks for a plan to add Sigil instrumentation to a3. The goal is to
make a3 agent runs observable in Sigil without making the core process lifecycle
fragile or forcing Sigil configuration on every caller.

The recommended shape is a small observer hook in `pkg/a3`, plus an optional
Sigil adapter package. Core a3 should expose the moments worth observing. The
adapter should translate those moments into Sigil generations.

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

Add a tiny observer interface near the `Client` consumer surface in
`pkg/a3/types.go`:

```go
type RunObserver interface {
	RunStarted(context.Context, RunObservation) context.Context
	RunEvent(context.Context, RunEventObservation)
	RunFinished(context.Context, RunResultObservation)
}
```

Then add a client option such as `WithRunObserver(observer RunObserver)`.

Keep Sigil-specific code outside core a3, for example in an adapter package
named `a3sigil`. That package can expose:

```go
observer := a3sigil.New(sigilClient, a3sigil.Options{AgentName: "a3"})
client, cleanup := a3.NewClient(a3.WithRunObserver(observer))
```

This avoids forcing Sigil, OpenTelemetry, gRPC, or exporter dependencies into
the base package unless a caller opts in. It also leaves room for a future
multi-observer helper if another sink is needed.

## Run to Sigil mapping

Start with one a3 run mapped to one Sigil generation.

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

- `pkg/a3/types.go`: define `RunObserver`, observation structs, and the client
  option. Keep the interface narrow and concrete.
- `pkg/a3/run.go`: call the observer from `Client.start`, `Run.emit`, and
  `Run.wait`. The observer should see start metadata, stdout/stderr events,
  exit status, final output, errors, and cleanup.
- `pkg/cesslog/cesslog.go`: use it as the model for wrapping behavior without
  changing core process semantics.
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

Use TDD before implementing any API:

- Fake observer tests around `Client.Start` and `Client.Ask`.
- Event tests around `Run.emit` for stdout, stderr, and exit events.
- Completion tests around `Run.Wait`, nonzero exits, cancellation, and cleanup.
- Non-fatal tests proving observer errors cannot fail or hang provider runs.
- Adapter tests that assert Sigil generation payload shape without talking to a
  real Sigil service.
- CLI/action tests only after configuration is exposed.

The first adapter test should cover a successful testecho run. The second should
cover a nonzero exit and verify `SetCallError` is used. A shutdown test should
verify the adapter calls Sigil `Shutdown` during cleanup or provides a clear
caller-owned shutdown path.

## Risks and open questions

- Core dependency risk: importing Sigil directly into `pkg/a3` would pull
  observability dependencies into every a3 user. Prefer the optional `a3sigil`
  adapter unless a real use case needs tighter coupling.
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

Add a small a3 observer hook first, then build an optional `a3sigil` adapter on
top of it. Record baseline run-level generations before provider-specific
message parsing. Keep the instrumentation non-fatal, test-first, and explicit
about content capture.
