# Trimming a3 if all we care about is the GitHub Action

This plan answers GitHub issue #135: *"What does this project have that it
doesn't need if all we care about is the GitHub Action?"*

It is an analysis-only document. It proposes no code changes; it maps the
project against the action's real runtime path so any future trimming is
grounded in what the action actually invokes.

## What "the GitHub Action" actually runs

There are two layers:

1. **The composite action** (`action.yml`). It sets up Go, installs a3 with
   `go install github.com/grafana/a3/cmd/a3@...` (or builds `./cmd/a3` from a
   local `source-dir`), optionally installs provider CLIs via npm, then runs one
   of exactly two commands:
   - `a3 task run --stream-output --output-log-dir <dir> <task-file>`
   - `a3 ask --stream-output --provider <p> --output-log-dir <dir> [provider-args...] <prompt|--prompt-file>`
2. **This repo's own workflow** (`.github/workflows/agent.yml`) that dogfoods the
   action. On an `AGENT`-labelled issue it calls `uses: ./` with
   `provider: claude`, `install-provider-tools: claude`, and a `prompt:` (no
   task-file). So in practice the live path is **`a3 ask` with the claude
   provider**, streaming output, writing logs to `--output-log-dir`.

### The code the action's runtime path touches

Tracing `a3 ask` / `a3 task run` through `cmd/a3` and `pkg/a3`:

- `cmd/a3/main.go` — but only the `ask` and `task` command arms, the
  provider-prefixed-flag extraction (`--claude-...` etc.), prompt/prompt-file
  input, streaming setup (`clientAsk`), and output-log handling.
- `cmd/a3/render.go` — the compact/streaming conversation renderer used by
  `--stream-output` (understands Claude `stream-json`).
- `pkg/a3`: `run.go`, `process.go`, `provider.go`, `taskfile.go`,
  `conversation.go`, `id.go`, `types.go`, `state.go` (because `Client.Start`
  calls `writeRunState`), and the platform signal files
  (`signal_unix.go` / `signal_other.go`).
- `pkg/cess` (`cess.go`, `os_unix.go`, `os_other.go`, `os_pipe.go`) and
  `pkg/cesslog` (`cesslog.go`) — subprocess spawn/stream/wait and stdout/stderr
  log recording. Required because `--output-log-dir` wraps the process with
  `cesslog`.

Everything else in the repo is, to varying degrees, outside this path.

---

## (a) Almost-certainly removable

These are not on the action's runtime path at all and are not pulled in by the
code that is.

| Path | What it is | Why it's not needed for the action |
| --- | --- | --- |
| `exp/` (whole tree: `exp/termview/`, `exp/examples/tui/`, `exp/examples/web/`, `exp/README.md`) | Experimental PTY "termview" library plus a Bubble Tea TUI and an SSE web demo. | Explicitly experimental. Nothing the action runs imports it. **It is the *only* consumer of the four heavy direct dependencies** `charm.land/bubbletea/v2`, `charm.land/lipgloss/v2`, `github.com/creack/pty`, `github.com/hinshun/vt10x` (verified: those imports appear only under `exp/`). Removing `exp/` lets all four — and their long indirect chain (`colorprofile`, `ultraviolet`, `x/ansi`, `x/term`, `x/termios`, `x/windows`, `displaywidth`, `uax29`, `go-colorful`, `go-runewidth`, `cancelreader`, `uniseg`, `xo/terminfo`) — drop out of `go.mod`/`go.sum`. This is by far the biggest single win. |
| `pkg/mockproc/` (`mockproc.go`, `mockproc_test.go`, `example_test.go`) | Test double for faking commands such as `gh`. | Test-only helper. Imported only by tests (`readme_test.go`, `pkg/a3/integration_test.go`, `cmd/a3/main_test.go`, its own example). No runtime use. |
| `cmd/a3-testecho/main.go` | The test-only echo agent binary. | A diagnostics/integration aid, never installed or run by the action (the action installs only `./cmd/a3`). The `testecho` provider is for tests and local diagnostics by design (see `plans/masterplan.md`). |
| `testcontracts/docker_runtime_test.go` | Test asserting the Docker runtime image bundles the CLIs. | Tests the Docker image, which the action does not use. |
| `Dockerfile`, `.dockerignore` | Docker runtime image bundling a3 + all provider CLIs. | The action installs a3 with `go install` and provider CLIs with npm directly on the runner; it never builds or uses this image. |

Note on tests: the repo's root-level tests (`ci_workflow_test.go`,
`task_action_test.go`, `readme_test.go`, `cmd/a3/render_test.go`,
`cmd/a3/main_test.go`, and the `pkg/a3/*_test.go` suite) are not part of the
*shipped* runtime, but several of them protect the action's own behavior
(`ci_workflow_test.go` and `task_action_test.go` assert `action.yml` /
`agent.yml` semantics; `render_test.go` covers the streaming renderer). Keep
those that guard the action; only `mockproc`/`testecho`-centric tests become
dead once their subjects are removed.

---

## (b) Probably removable (CLI surface the action never calls)

The action only ever calls `ask` and `task run`. These commands and their
supporting code are genuine product features but are dead weight if the action
is the sole goal. They are riskier to cut because they are intertwined with code
that *is* needed, so removal requires careful surgery rather than deleting a
directory.

| Path / symbol | What it is | Why it's likely unneeded, and the risk |
| --- | --- | --- |
| `a3 run` interactive command (`runInteractive`, `handleInteractiveSignals`, `gracefulThenKill`, `forwardInput` in `cmd/a3/main.go`) | Interactive session that forwards stdin line-by-line and handles Ctrl+C graceful-then-hard shutdown. | The action runs non-interactively (`ask`/`task run`); stdin is closed. Risk: shares `client.Start`, `Run.Send`, `Run.Shutdown`, `Run.Kill`, and the signal files with the kept path, so you can delete the command and its helpers but **not** the underlying `Run` lifecycle methods. |
| `a3 ps` / `a3 kill` (`runPS`, `runKill` in `cmd/a3/main.go`; `ListRuns`, `SignalRun` in `pkg/a3/state.go`) | List/terminate recorded runs from the user state dir. | The action runs one process to completion and exits; it never enumerates or kills runs. Risk: `state.go` also contains `writeRunState`, which **is** on the action path (called from `Client.Start`), so you can drop `ListRuns`/`SignalRun` and the `RunInfo` reader plumbing but must keep the state *writer*. (Even the writer is arguably optional for the action, since the action never reads state back — but it is cheap and on the happy path, so treat it as keep.) |
| Multi-provider command builders for providers the action won't use (`buildCodexCommand`, `buildGeminiCommand`, `buildQwenCommand`, `buildOpencodeCommand`, `buildTestEchoCommand` in `pkg/a3/provider.go`) | Command construction for codex/gemini/qwen/opencode/testecho. | This repo's `agent.yml` hard-codes `provider: claude`. If the *only* goal is this repo's own action, only `buildClaudeCommand` is exercised. Risk: **high coupling to product intent.** The composite `action.yml` and README advertise codex/gemini/qwen/opencode as first-class; the masterplan names Claude/Codex/opencode as production providers. Cutting these narrows the action from "general a3 action" to "claude-only action." Only do this if #135's intent is the narrowest possible claude-only action. |
| `provider-args` / provider-prefixed flag plumbing for non-claude providers (`extractProviderPrefixedArgs`, `providerNativeArg` handling of codex/gemini/qwen/opencode in `cmd/a3/main.go`) | Translates `--codex-*`, `--gemini-*`, etc. into native flags. | Same reasoning as above — `agent.yml` passes only `--claude-*` args. Lower priority; this is small and the parsing is generic. |
| `--log-output` / `defaultOutputLogDir` CLI flag (`cmd/a3/main.go`) | Convenience flag writing logs under `/tmp`. | The action always passes an explicit `--output-log-dir`, so the `/tmp` fallback flag is unused by the action. Tiny; low value to remove. |

---

## (c) Keep — needed by the action's runtime path

| Path | Role on the action path |
| --- | --- |
| `action.yml` | The composite action itself. The whole point. |
| `.github/workflows/agent.yml` | The workflow that invokes the action on labelled issues. |
| `cmd/a3/main.go` (the `ask` + `task` arms, prompt input, `clientAsk`, claude provider-arg extraction, output-log printing) | Entry point for `a3 ask` / `a3 task run`. |
| `cmd/a3/render.go` (+ `render_test.go`) | Streaming/compact renderer used by `--stream-output`, including Claude `stream-json` parsing. |
| `pkg/a3/run.go` | `Client.Start` / `Client.Ask` / `Run` lifecycle that `clientAsk` drives. |
| `pkg/a3/process.go` | Process construction and wiring to `cess`. |
| `pkg/a3/provider.go` (at minimum `buildClaudeCommand` + dispatch) | Builds the claude command line the action runs. |
| `pkg/a3/taskfile.go` (+ `LoadTaskFileWithDefaults`) | Required for `a3 task run` (task-file mode of the action). |
| `pkg/a3/conversation.go`, `pkg/a3/id.go` | Conversation IDs are parsed in `buildClaudeCommand` (`req.Conversation.Get`) and run IDs are minted on `Start`. |
| `pkg/a3/types.go` | `Request` / `Result` / `Event` / `Provider` core types used everywhere on the path. |
| `pkg/a3/state.go` (`writeRunState` only) | Called by `Client.Start`; keep the writer even if `ps`/`kill` readers go. |
| `pkg/a3/signal_unix.go`, `pkg/a3/signal_other.go` | Platform process-group signalling used by the run lifecycle. |
| `pkg/cess/` (`cess.go`, `os_unix.go`, `os_other.go`, `os_pipe.go`) | Subprocess start/stream/wait used by every run. |
| `pkg/cesslog/cesslog.go` | Records provider stdout/stderr to `--output-log-dir` (always set by the action). |
| `go.mod` / `go.sum` (minus the `exp/`-only deps) | Build metadata. Only `gopkg.in/yaml.v3` and `golang.org/x/sync` / `golang.org/x/sys` remain genuinely needed after `exp/` is removed. |
| `mise.toml` | Convenience for installing the CLI; harmless, but its `a3-testecho` install line becomes moot if `cmd/a3-testecho` is removed. |
| `CLAUDE.md`, `AGENTS.md`, `.rules`, `.cursor/`, `.opencode/`, `.hatch/`, `.agents/`, `.claude/` | Agent guidance the coding agent consumes *at runtime inside the action* (the prompt tells it to follow `CLAUDE.md`). Not strictly part of the binary, but they shape the agent's behavior when the action runs, so treat as keep. (`.codex` is empty.) |

---

## Suggested trimming order (lowest risk first)

1. **Delete `exp/`** and drop the four now-unused direct dependencies (plus their
   indirect chain) from `go.mod`/`go.sum`, then `go mod tidy`. Biggest payoff,
   no impact on the action.
2. **Remove the Docker runtime** (`Dockerfile`, `.dockerignore`,
   `testcontracts/docker_runtime_test.go`) — the action installs tools
   directly.
3. **Remove `pkg/mockproc/` and `cmd/a3-testecho/`** along with the
   testecho-specific test paths; drop the `a3-testecho` line from `mise.toml`.
4. **(Optional, more invasive)** Strip the unused CLI surface — `a3 run`,
   `a3 ps`, `a3 kill`, and the `ListRuns`/`SignalRun` readers — keeping
   `writeRunState` and the shared `Run` lifecycle.
5. **(Only if the goal is a claude-only action)** Reduce `provider.go` and the
   provider-arg plumbing to claude. This changes the product's advertised
   surface, so confirm intent before doing it.

## Caveats

- This analysis assumes the goal is *this repo's own* claude-driven action. The
  published `action.yml` is deliberately multi-provider and is reused as a
  general action elsewhere; trimming items in section (b) narrows that public
  contract.
- "Keep" entries in section (c) were derived by tracing imports from the two
  commands the action runs (`ask`, `task run`) through `cmd/a3` and `pkg/a3`,
  and by confirming which packages import the heavy dependencies. Verify with
  `go build ./cmd/a3` and `go mod tidy` after any removal.

Closes #135
