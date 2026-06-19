# a3

> **Experimental.** a3 is an early greenfield experiment, not a
> production-ready tool. APIs, CLI flags, and provider behavior will change as
> the implementation evolves. Pin a version and expect breaking changes.

a3 helps teams execute agent work across CLI coding agents through one CLI and
Go API.

Use the local CLI to run prompts, automate task files from GitHub Actions, or
use a Docker runtime with the provider CLIs preinstalled. a3 starts Claude,
Codex, Gemini, Qwen, opencode, and local testecho runs; streams output; records
run state; and gives callers lifecycle controls for waiting, input,
cancellation, and shutdown.

## Quick Examples

Simple but powerful. Start here, then follow the links for the deeper guides.

**Run an agent from a GitHub Actions workflow** with the composite action:

```yaml
- uses: grafana/a3@v1
  with:
    provider: codex
    prompt: |
      Use gh issue list and gh pr list to inspect open work.
      Cluster related issues, use sub-agents for independent clusters,
      open PRs, merge clean PRs, and babysit checks throughout.
    install-provider-tools: codex
```

**Run a prompt locally** from the CLI:

```sh
a3 ask --provider codex "Summarize this repository."
```

**Run a structured task file** locally or from the same action:

```sh
a3 task run .a3/tasks/autodev.yaml
```

**Call it from Go:**

```go
result, err := client.Ask(ctx, a3.Request{
	Provider: a3.ProviderCodex,
	Prompt:   "Summarize this repository.",
})
```

That is enough to get going. The rest of this page is a short overview; the
[docs site](https://fuzzy-carnival-p3vw26j.pages.github.io/) holds the full
guides for [task files and GitHub Actions](docs/task-actions.md), the
[Go API and lifecycle](docs/api-lifecycle.md), and
[development and testing](docs/development.md).

## What It Provides

- One CLI and Go API for running work locally with Claude, Codex, Gemini, Qwen,
  opencode, and the local testecho helper.
- Async run lifecycle APIs with events, final results, graceful termination, and
  `ps` and `kill` process-state commands.
- Background task tracking via `Client.StartTask` for named long-running work.
- Optional stdout/stderr logs via CLI flags or `Request.OutputLogDir`, reported
  back as `Result.OutputLogPaths`.
- A small `pkg/cess` package for starting, streaming, waiting for, and
  terminating child processes from Go.
- A `pkg/mockproc` helper for faking commands such as `gh` with argument and
  flag matchers.
- YAML task files run locally with `a3 task run` or from GitHub Actions with
  `uses: grafana/a3@v1`.
- A Docker runtime for local and CI environments needing `a3` plus the supported
  provider CLIs on one PATH.

The module path is `github.com/grafana/a3`, with public package
`github.com/grafana/a3/pkg/a3`, reusable subprocess support in
`github.com/grafana/a3/pkg/cess`, subprocess test doubles in
`github.com/grafana/a3/pkg/mockproc`, a `cmd/a3` CLI, and a test-only echo agent
for integration coverage.

## Install

Install the CLI from this checkout, or directly from the module:

```sh
go install ./cmd/a3
go install github.com/grafana/a3/cmd/a3@latest
```

With mise (`mise run install`) you also get the `a3-testecho` helper for local
diagnostics.

## CLI Quick Start

```sh
a3 ask --provider codex "Summarize this repository."
a3 ask --provider codex --log-output "Summarize this repository."
a3 ask --provider codex --output-log-dir /tmp/a3-logs "Capture provider logs."
a3 run --provider claude --claude-model sonnet "Help me refactor this package."
a3 task run .a3/tasks/autodev.yaml
a3 run --provider testecho "hello"
a3 ps
a3 kill <run-id> --hard
a3 --version
```

`ask` runs non-interactive and streams provider output by default. `run` starts an
interactive session. `ps` lists known runs, and `kill` terminates a recorded
run. `--log-output` writes provider stdout and stderr under the default temp
directory; `--output-log-dir` sets the directory explicitly.

Set `A3_CLAUDE_BIN`, `A3_CODEX_BIN`, `A3_GEMINI_BIN`, `A3_QWEN_BIN`,
`A3_OPENCODE_BIN`, or `A3_TESTECHO_BIN` when a provider binary is not on the
default path.

## Task Files And GitHub Actions

Put YAML task files under `.a3/tasks/` and run them with the CLI or the GitHub
Action:

```yaml
provider: codex
prompt: |
  Use gh issue list and gh pr list to inspect open work.
  Cluster related issues, use sub-agents for independent clusters,
  open PRs, merge clean PRs, and babysit checks throughout.
workdir: .
```

```sh
a3 task run .a3/tasks/autodev.yaml
```

```yaml
- uses: grafana/a3@v1
  with:
    task-file: .a3/tasks/autodev.yaml
```

See [docs/task-actions.md](docs/task-actions.md) for prompt files, the full
input reference, provider-tool installation, and the autodev example.

## Go API

```go
client.Start(ctx, a3.Request{Provider: a3.ProviderCodex, Prompt: "..."})
```

Use `client.Ask` for one-shot prompts, `client.Start` when you need the event
stream and lifecycle control, and `Client.StartTask` to track a run as named
background work. See [docs/api-lifecycle.md](docs/api-lifecycle.md) for the full
`Client`, `Request`, `Run`, and `Result` reference.

## Docker Runtime

The Docker runtime image bundles `a3` and the supported coding-agent CLIs
(including `@openai/codex`) for local or CI runs:

```sh
docker build -t a3-agents .
docker run --rm a3-agents a3 --version
docker run --rm a3-agents claude --version
docker run --rm a3-agents codex --version
docker run --rm a3-agents gemini --version
docker run --rm a3-agents qwen --version
docker run --rm a3-agents opencode --version
```

Provide provider credentials at runtime via environment variables, mounted
config directories, or the provider's login flow; never bake secrets into the
image. See [docs/development.md](docs/development.md) for more.

## Documentation

Full documentation is published with GitHub Pages at
https://fuzzy-carnival-p3vw26j.pages.github.io/. Source lives in
[docs/](docs/); start at [docs/index.md](docs/index.md).

## Development

Development is test-first: write or update the failing contract, make the
smallest change that passes, and keep the suite green.

```sh
go test ./...
```
