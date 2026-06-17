# a3

a3 helps teams execute agent work across CLI coding agents through one CLI and
Go API.

Use the local CLI to run prompts, automate task files from GitHub Actions, and
use a Docker runtime where the supported provider CLIs are already installed.
It starts Claude, Codex, Gemini, Qwen, opencode, and local testecho runs;
streams output; records run state; and gives callers lifecycle controls for
waiting, input, cancellation, and shutdown.

The module path is `github.com/grafana/a3`, with public package
`github.com/grafana/a3/pkg/a3`, reusable subprocess support in
`github.com/grafana/a3/pkg/cess`, subprocess test doubles in
`github.com/grafana/a3/pkg/mockproc`, a `cmd/a3` CLI, and a test-only echo
agent used for integration coverage.

## What It Provides

- One CLI and Go API for executing work locally with Claude, Codex, Gemini,
  Qwen, opencode, and the local testecho helper.
- Async run lifecycle APIs with events, final results, graceful termination, and
  process-state commands for `ps` and `kill`.
- Background task tracking through `Client.StartTask` for named long-running
  agent work.
- Optional stdout/stderr output logs through CLI flags or `Request.OutputLogDir`,
  reported back as `Result.OutputLogPaths`.
- A small `pkg/cess` subprocess package for starting, streaming, waiting for,
  and terminating child processes from Go code.
- A `pkg/mockproc` test helper for creating fake commands such as `gh` with
  argument and flag matchers.
- YAML task files that can be run locally with `a3 task run` or from GitHub
  Actions with `uses: grafana/a3@v1`.
- A Docker runtime for local and CI environments that need `a3` plus supported
  provider CLIs on the same PATH.

## Documentation

The full project documentation is published with GitHub Pages at
https://fuzzy-carnival-p3vw26j.pages.github.io/.

The source lives in [docs/](docs/). Start at [docs/index.md](docs/index.md)
for the compact project guide, then use the API lifecycle and development pages
for deeper reference material.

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
go install github.com/grafana/a3/cmd/a3@latest
```

## Docker Runtime

The Docker runtime image is a convenience environment for local or CI runs
where `a3` and the supported coding-agent CLIs should already be installed. It
does not change the composite GitHub Action contract.

```sh
docker build -t a3-agents .
docker run --rm a3-agents a3 --version
docker run --rm a3-agents claude --version
docker run --rm a3-agents codex --version
docker run --rm a3-agents gemini --version
docker run --rm a3-agents qwen --version
docker run --rm a3-agents opencode --version
```

The image installs Claude Code, Codex, Gemini CLI, Qwen Code, and opencode with
npm packages, including `@openai/codex`, so the runtime uses one Node package
manager path for provider CLIs. Provide provider credentials at runtime with
environment variables, mounted config directories, or the provider's normal
login flow; do not bake secrets into the image.

## CLI Quick Start

```sh
a3 ask --provider codex "Summarize this repository."
a3 ask --provider codex --log-output "Summarize this repository."
a3 ask --provider codex --output-log-dir /tmp/a3-logs "Capture provider logs."
a3 ask --provider codex --codex-model gpt-5.5 "Use the latest project context."
a3 ask --provider gemini --gemini-model gemini-2.5-pro "Use Gemini for this prompt."
a3 ask --provider qwen --qwen-model qwen3-coder-plus "Use Qwen for this prompt."
a3 run --provider claude --claude-model sonnet --claude-fast "Help me refactor this package."
a3 task run .a3/tasks/autodev.yaml
a3 run --provider testecho "hello"
a3 ps
a3 kill <run-id> --hard
a3 --version
```

`ask` runs non-interactive mode and prints the final output. `run` starts an
interactive provider session. `ps` lists known runs from the a3 state directory,
and `kill` sends a graceful or hard termination signal to a recorded run.
`--log-output` writes provider stdout and stderr under the default temp
directory; `--output-log-dir` chooses the directory explicitly.

Set `A3_CLAUDE_BIN`, `A3_CODEX_BIN`, `A3_GEMINI_BIN`, `A3_QWEN_BIN`,
`A3_OPENCODE_BIN`, or `A3_TESTECHO_BIN` when a provider binary is not on the
default path.

## Task Files And GitHub Actions

Consuming repositories can put task files under `.a3/tasks/` and run them with
the CLI or the GitHub Action:

```yaml
provider: codex
prompt: |
  Use gh issue list and gh pr list to inspect open work.
  Cluster related issues, use sub-agents for independent clusters,
  open PRs, merge clean PRs, and babysit checks throughout.
workdir: .
```

Local run:

```sh
a3 task run .a3/tasks/autodev.yaml
```

Workflow step:

```yaml
- uses: grafana/a3@v1
  with:
    task-file: .a3/tasks/autodev.yaml
```

Provider CLIs, `gh` authentication, secrets, and workflow permissions are owned
by the consuming repository. See [docs/task-actions.md](docs/task-actions.md)
for the full autodev example.

## Go API Quick Start

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/grafana/a3/pkg/a3"
)

func main() {
	ctx := context.Background()
	client := a3.NewClient()

	run, err := client.Start(ctx, a3.Request{
		Provider:     a3.ProviderCodex,
		Prompt:       "Summarize this repository.",
		OutputLogDir: "/tmp/a3-logs",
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
	fmt.Println(result.OutputLogPaths)
}
```

Use `client.Ask` for one-shot prompts, `client.Start` when you need the event
stream and lifecycle control, and `Client.StartTask` when the run should be
tracked as named background work.

## Development

Development is test-first. Write or update the failing contract, make the
smallest implementation change that passes, and keep the relevant suite green.

```sh
go test ./...
```
