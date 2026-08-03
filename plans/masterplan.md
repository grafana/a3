# A3 Agent Abstraction API Design

## Summary

Build a greenfield Go module `github.com/grafana/a3` with package `a3`, CLI
`cmd/a3`, and a test-only echo agent binary. A3 wraps Claude, Codex, Gemini,
Cursor, Qwen, opencode, and Pi behind one async-first API for enqueueing, observing,
waiting on, and terminating coding-agent sessions.

Use TDD throughout. First write failing tests for process lifecycle, signal handling, conversation IDs, provider command construction, and CLI behavior. Then implement the smallest code needed to pass.

## Key Interfaces And Behavior

- Public package `a3` exposes:
  - `Client.Enqueue(ctx, Request) (*Process, error)`
  - `Process.Stream(ctx) <-chan StreamEvent`
  - `Process.Input() io.WriteCloser`
  - `Process.Wait(ctx) (Result, error)`
  - `Process.Stop(ctx, force) error`
  - `Client.Ask(ctx, Request) (Result, error)` layered on `Enqueue`.
- Providers are process adapters for `claude`, `codex`, `gemini`, `cursor`, `qwen`,
  `opencode`, `pi`, and `testecho`.
- The process backend tracks process groups so child subprocesses are not
  orphaned when A3 exits, is interrupted, or kills a run.
- Multiple sub-agents are independent `Process` values. Upstream code can
  enqueue any number of same-provider or mixed-provider processes through one
  client-owned queue.
- Conversation IDs are base64url-encoded URL query strings, for example `claude=abc&codex=def&opencode=ghi`; unknown provider keys are preserved.
- User state dir stores active/known run metadata for `ps`, `kill`, diagnostics, and cleanup.

## Test Echo Agent

Add a small internal test CLI agent used by integration tests, not a production provider by default.

Behavior modes:
- `echo`: reads input and echoes predictable stdout events.
- `hang`: starts successfully and blocks until signaled.
- `error`: exits non-zero with predictable stderr.
- `slow`: emits partial output over time for streaming tests.
- `spawn`: starts a child subprocess that also hangs, used to verify process-group cleanup.

Use it to test:
- stdin/stdout/stderr capture
- PTY-backed interactive input
- long-running process lifecycle
- non-zero exit handling
- graceful shutdown
- hard kill fallback
- no orphaned child processes after parent A3 command exits

## CLI And Signals

- `a3 ask --provider claude|codex|gemini|cursor|qwen|opencode|pi|testecho [--conversation <id>] [--workdir <dir>] "<prompt>"`
  - Runs non-interactive mode and prints final output.
- `a3 run --provider ... [--conversation <id>] [--workdir <dir>] ["prompt"]`
  - Starts an interactive PTY-backed provider session.
- `a3 ps`
  - Lists known runs: run ID, provider, workdir, started/updated time, PID/process group, status, conversation ID.
- `a3 kill <process-id> [--hard]`
  - Graceful by default; hard kill with `--hard`.
- Signal behavior:
  - First `Ctrl+C` / `SIGINT`: initiate graceful shutdown for all child runs owned by the command, forward interrupt/termination to process groups, wait briefly, then exit cleanly if children stop.
  - Second `Ctrl+C`: immediately hard kill all owned process groups.
  - Normal CLI exit must also clean up owned child process groups unless a future explicit detach mode is added.
  - Parent process death must not leave test echo child processes running in tests.

## TDD Plan

- Write package contract tests first using fake process runners:
  - async lifecycle: start, events, send, wait, graceful shutdown, hard kill
  - cancellation behavior
  - concurrent independent runs
  - `Ask` delegates to async lifecycle
- Add real process integration tests using the test echo agent:
  - echo response
  - hanging process shutdown
  - error exit propagation
  - streaming output order
  - spawned child cleanup on graceful and hard termination
  - first/second interrupt behavior at CLI level
- Add conversation ID tests:
  - encode/decode query string
  - base64url without padding
  - provider update preserves other keys
  - invalid input returns typed errors
- Add provider command-builder tests:
  - Claude ask/resume command args
  - Codex app-server start/resume requests
  - Gemini, Qwen, opencode, and Pi command args
  - opencode run/session command args
  - testecho mode command args
- Add CLI tests with fake provider binaries and temp state dir:
  - flag parsing
  - output and exit codes
  - `ps` and `kill`
  - cleanup on command exit

## Assumptions

- Module path is `github.com/grafana/a3`.
- Package name is exactly `a3`.
- First-class production providers are Claude, Codex, Gemini, Cursor, Qwen, opencode,
  and Pi.
- `testecho` is for tests and local diagnostics; it should not complicate production provider APIs.
- A3 normalizes lifecycle, streaming, and conversation identity, but advanced provider-specific flags pass through via structured `ExtraArgs`.
