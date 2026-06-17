# A3 Agent Abstraction API

Agent Abstraction API for running agent CLIs through one Go interface.

A3 is an experimental Go module for coordinating coding agents such as Claude,
Codex, and opencode. It wraps provider processes behind one async-first API for
starting runs, sending input, observing output, waiting for results, and
terminating long-running sessions.

The module path is `github.com/grafana/exp-a3`, with public package
`github.com/grafana/exp-a3/pkg/a3`, a `cmd/a3` CLI, and a test-only echo agent
used for integration coverage.

## Documentation

The full project documentation is published with GitHub Pages at
https://fuzzy-carnival-p3vw26j.pages.github.io/.

The source lives in [docs/](docs/), including guides for install, CLI usage,
providers, the Go API lifecycle, state and process management, and development.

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

Install both local binaries with mise:

```sh
mise run install
```

Install the CLI directly from the module:

```sh
go install github.com/grafana/exp-a3/cmd/a3@latest
```

## CLI Quick Start

```sh
a3 ask --provider codex "Summarize this repository."
a3 ask --provider codex --codex-model gpt-5.5 "Use the latest project context."
a3 run --provider claude --claude-model sonnet --claude-fast "Help me refactor this package."
a3 run --provider testecho "hello"
a3 ps
a3 kill <run-id> --hard
a3 --version
```

`ask` runs non-interactive mode and prints the final output. `run` starts an
interactive provider session. `ps` lists known runs from the A3 state directory,
and `kill` sends a graceful or hard termination signal to a recorded run.

## Go API Quick Start

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/grafana/exp-a3/pkg/a3"
)

func main() {
	ctx := context.Background()
	client := a3.NewClient()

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

	fmt.Print(result.Output)
}
```

## Development

Development is test-first. Write or update the failing contract, make the
smallest implementation change that passes, and keep the relevant suite green.

```sh
go test ./...
```
