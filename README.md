# A3 Agent Abstraction API

Agent Abstraction API for running agent CLIs through one Go interface.

A3 is an experimental Go module for coordinating coding agents such as Claude,
Codex, and opencode. It wraps provider processes behind one async-first API for
starting runs, sending input, observing output, waiting for results, and
terminating long-running sessions.

The module path is `github.com/grafana/exp-a3`, with public package
`github.com/grafana/exp-a3/pkg/a3`, a `cmd/a3` CLI, and a test-only echo agent
used for integration coverage.

## Status

This repository is a greenfield experiment. APIs, CLI flags, and provider
behavior are expected to change while the implementation follows the plan.

## Install

Install the CLI from this checkout:

```sh
go install ./cmd/a3
```

Install the optional test echo helper for local diagnostics:

```sh
go install ./cmd/a3-testecho
```

You can also install both local binaries with mise:

```sh
mise run install
```

To install the CLI directly from the module:

```sh
go install github.com/grafana/exp-a3/cmd/a3@latest
```

## CLI

The CLI sits on top of the package:

```sh
a3 ask --provider codex "Summarize this repository."
a3 ask --provider codex --codex-model gpt-5.5 "Use the latest project context."
a3 run --provider claude --claude-model sonnet --claude-fast "Help me refactor this package."
a3 run --provider testecho "hello"
a3 --version
a3 version
a3 ps
a3 kill <run-id> --hard
```

Full command forms:

```text
a3 ask --provider claude|codex|opencode|testecho [--conversation <id>] [--workdir <dir>] "<prompt>"
a3 run --provider claude|codex|opencode|testecho [--conversation <id>] [--workdir <dir>] ["prompt"]
a3 ask --provider codex --codex-<native-flag> [value] "<prompt>"
a3 run --provider claude --claude-<native-flag> [value] ["prompt"]
a3 --version
a3 version
a3 ps
a3 kill <run-id> [--hard]
```

`ask` runs non-interactive mode and prints the final output. `run` starts an
interactive PTY-backed provider session. `--version` and `version` print the
installed CLI version without reading provider configuration or run state. `ps`
lists known runs with run ID, provider, workdir, started/updated time, PID,
process group, status, and conversation ID. `kill` terminates by run ID,
gracefully by default and hard with `--hard`.

The default development version is `0.1.0`. Release builds can override it with
Go linker flags:

```sh
go build -ldflags "-X main.version=$VERSION" ./cmd/a3
```

When `--workdir` is omitted, `ask` and `run` use the current directory where
the `a3` command is started.

Provider-prefixed CLI flags pass through to matching provider-native options,
including options A3 does not know about. The provider prefix is stripped before
the native command is started: `--codex-model gpt-5.5` becomes
`--model gpt-5.5`, `--codex-sandbox read-only` becomes
`--sandbox read-only`, `--codex-fast` becomes `--fast`, and
`--codex-model=gpt-5.5` becomes `--model=gpt-5.5`. Passing a prefixed flag with
a different `--provider` is a usage error.

## Plan

Build a greenfield Go module with:

- public package `a3`
- CLI entrypoint `cmd/a3`
- provider adapters for Claude, Codex, opencode, and a test echo agent
- a PTY/process backend that owns process groups and cleans up child processes
- state files for `ps`, `kill`, diagnostics, and cleanup

Development is test-first: write the failing contract and integration tests,
then implement the smallest code needed to pass.

## Public API

The package is centered on independent `Run` values:

```go
run, err := client.Start(ctx, a3.Request{
	Provider: a3.ProviderCodex,
	Prompt:   "Summarize this repository.",
	Workdir:  ".",
})
if err != nil {
	log.Fatal(err)
}

for event := range run.Events() {
	fmt.Println(event.Type, event.Data)
}

result, err := run.Wait(ctx)
if err != nil {
	log.Fatal(err)
}
```

The public lifecycle is:

- Unified `Client` API for starting an agent run or asking a one-shot prompt.
- `Client.Start(ctx, Request) (*Run, error)`
- `Run.Events() <-chan Event`
- `Run.Send(ctx, Message) error`
- `Run.Wait(ctx) (Result, error)`
- `Run.Shutdown(ctx) error`
- `Run.Kill(ctx) error`
- `Client.Ask(ctx, Request) (Result, error)`, layered on `Start`

Multiple same-provider or mixed-provider sub-agents should be manageable
concurrently as independent runs.

## Example

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/grafana/exp-a3/pkg/a3"
)

func main() {
	client := a3.NewClient()

	result, err := client.Ask(context.Background(), a3.Request{
		Provider: a3.ProviderCodex,
		Prompt:   "Summarize this repository.",
		Workdir:  ".",
	})
	if err != nil {
		log.Fatal(err)
	}

	fmt.Print(result.Output)
}
```

## Provider Adapters

A3 plans first-class production adapters for:

- `claude`
- `codex`
- `opencode`

It also includes `testecho` for tests and local diagnostics. `testecho` is not
intended to complicate the production provider API.

Provider binaries default to their command name and can be overridden with
environment variables.

| Provider | Default binary | Override |
| --- | --- | --- |
| Claude | `claude` | `A3_CLAUDE_BIN` |
| Codex | `codex` | `A3_CODEX_BIN` |
| opencode | `opencode` | `A3_OPENCODE_BIN` |
| Test echo | `a3-testecho` | `A3_TESTECHO_BIN` |

Advanced provider-specific flags pass through the CLI with provider-prefixed
flags. In the Go API, `Request.ExtraArgs` remains the low-level escape hatch for
native provider arguments.

## Conversation IDs

Conversation IDs are planned as base64url-encoded URL query strings. A single
ID can carry provider-specific resume or session values, such as:

```text
claude=abc&codex=def&opencode=ghi
```

Unknown provider keys are preserved so future adapters can coexist with current
ones.

## Provider Commands

Provider command construction normalizes common lifecycle behavior while keeping
provider-native resume flags:

- Claude uses `claude -p <prompt>` and resumes with `--resume <id>`.
- Codex uses `codex exec <prompt>` and resumes with `--resume <id>`.
- opencode uses `opencode run <prompt>` and resumes with `--session <id>`.

## Run State

Run metadata is written as JSON files under `A3_STATE_DIR` when set. Otherwise
the package uses `$XDG_STATE_HOME/a3`, `~/.local/state/a3`, or a temporary
directory fallback.

The state layer is intended to support supervisory tools that can list runs and
send soft or hard termination signals by run ID.

## Signals And Cleanup

The process backend is planned around PTY/process-group ownership so child
subprocesses are not orphaned when A3 exits, is interrupted, or kills a run.

Expected CLI signal behavior:

- First `Ctrl+C` / `SIGINT`: gracefully shut down all child runs owned by the
  command, forward interrupt/termination to process groups, wait briefly, then
  exit cleanly if children stop.
- Second `Ctrl+C`: immediately hard-kill all owned process groups.
- Normal CLI exit cleans up owned child process groups unless a future explicit
  detach mode is added.
- Tests must verify parent process death does not leave test echo child
  processes running.

## Test Echo Agent

The test-only echo agent will provide predictable modes for integration tests:

- `echo` for stdin/stdout behavior
- `hang` for lifecycle and signal handling
- `error` for non-zero exits and stderr
- `slow` for streaming output
- `spawn` for process-group cleanup checks

It is used to test stdin/stdout/stderr capture, PTY-backed interactive input,
long-running process lifecycle, non-zero exits, graceful shutdown, hard kill
fallback, and no orphaned child processes after the parent A3 command exits.

## TDD Plan

Package contract tests:

- async lifecycle: start, events, send, wait, graceful shutdown, hard kill
- cancellation behavior
- concurrent independent runs
- `Ask` delegation to async lifecycle

Real process integration tests:

- echo response
- hanging process shutdown
- error exit propagation
- streaming output order
- spawned child cleanup on graceful and hard termination
- first/second interrupt behavior at CLI level

Conversation ID tests:

- encode/decode query string
- base64url without padding
- provider update preserves other keys
- invalid input returns typed errors

Provider command-builder tests:

- Claude ask/resume command args
- Codex exec/resume command args
- provider-prefixed native passthrough args
- opencode run/session command args
- testecho mode command args

CLI tests:

- flag parsing
- provider-prefixed native flag validation
- output and exit codes
- `ps` and `kill`
- cleanup on command exit

## Assumptions

- Module path is `github.com/grafana/exp-a3`.
- Package name is exactly `a3`.
- First-class production providers are Claude, Codex, and opencode.
- A3 normalizes lifecycle, streaming, and conversation identity.
- Advanced provider-specific flags pass through via CLI prefixes and structured
  `ExtraArgs`.
