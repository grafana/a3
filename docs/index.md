---
title: A3 Agent Abstraction API
---

A3 is an experimental Go module and CLI for coordinating coding agent CLIs
through one Go interface. It starts provider processes, streams output as
events, accepts input for long-running sessions, waits for results, records run
state, and terminates process groups when a run needs to stop.

The project currently targets Claude, Codex, opencode, and a test-only
`testecho` provider. The public Go package is
`github.com/grafana/a3/pkg/a3`; the command-line entry point is `cmd/a3`.

## Package API

Install the package from the renamed module path:

```sh
go get github.com/grafana/a3/pkg/a3
```

The main API types are `Client`, `Request`, `Run`, `Message`, and `Result`.
Use `Client.Ask` for one-shot prompts and `Client.Start` when a caller needs
streaming events, interactive input, cancellation, or explicit process control.

```go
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
```

For lifecycle details, including events, conversations, shutdown, and process
state, start with [API and lifecycle](api-lifecycle.md).

## Guides

- [API and lifecycle](api-lifecycle.md): `Client`, `Request`, `Run`, events,
  messages, results, conversations, and cancellation behavior.
- [Install](install.md): local and module installation for the CLI and test
  helper.
- [CLI usage](cli.md): `ask`, `run`, `ps`, `kill`, version commands,
  provider-prefixed native flags, workdirs, and conversations.
- [Providers](providers.md): provider binaries, command construction,
  environment overrides, passthrough arguments, and `testecho`.
- [State and process management](state-processes.md): state files, `A3_STATE_DIR`,
  process groups, graceful shutdown, hard kill, and signal handling.
- [Development and testing](development.md): test-first workflow, local commands,
  integration helpers, and documentation conventions.
- [Branch protection](branch-protection.md): current GitHub branch protection
  settings for `main`.

## Current Status

A3 is a greenfield experiment. APIs, CLI flags, and provider behavior are
expected to change while the implementation follows the project plan. The docs
describe the current repository behavior and call out planned behavior where it
is not yet stable.

## Quick Start

Install the CLI from a checkout:

```sh
go install ./cmd/a3
```

Run a one-shot prompt:

```sh
a3 ask --provider codex "Summarize this repository."
```

Start an interactive provider session:

```sh
a3 run --provider claude "Help me refactor this package."
```

Use the Go package:

```go
import "github.com/grafana/a3/pkg/a3"
```

Run the test suite:

```sh
go test ./...
```
