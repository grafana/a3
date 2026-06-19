---
title: a3
---

> **Experimental.** a3 is an early greenfield experiment, not production-ready.
> APIs, CLI flags, and provider behavior will change as the implementation
> evolves.

a3 is an experimental tool for teams that need to execute agent work across CLI
coding agents through one CLI and Go API. Use the local CLI to run prompts,
execute task files from GitHub Actions, or use a Docker runtime with the
provider CLIs preinstalled.

The runtime starts provider processes, streams output as events, accepts input
for long sessions, waits for results, records run state, and terminates process
groups on stop.

Supported providers: Claude, Codex, Gemini, Qwen, opencode, and a test-only
`testecho` provider. The public Go package is `github.com/grafana/a3/pkg/a3`;
the CLI entry point is `cmd/a3`.

## Quick Examples

Simple but powerful. Each links to the deeper guide.

Run an agent from a GitHub Actions workflow:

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

Run a prompt locally, or a structured task file locally or from the action:

```sh
a3 ask --provider codex "Summarize this repository."
a3 task run .a3/tasks/autodev.yaml
```

See [Task files and GitHub Actions](task-actions.md) for prompt files, the input
reference, and the autodev example.

## Install

```sh
go install ./cmd/a3
go install ./cmd/a3-testecho
```

`a3-testecho` is a deterministic test helper for local lifecycle checks without
a real agent CLI.

## CLI Usage

```sh
a3 ask --provider codex "Summarize this repository."
a3 run --provider claude "Help me refactor this package."
a3 ask --provider codex --codex-model gpt-5.5 "Use the latest project context."
a3 ask --provider gemini --gemini-model gemini-2.5-pro "Use Gemini for this prompt."
a3 ask --provider qwen --qwen-model qwen3-coder-plus "Use Qwen for this prompt."
a3 ps
a3 kill <run-id> --hard
```

`ask` runs non-interactive and streams provider output; `run` starts an
interactive session; `ps` lists recorded runs and `kill` stops one.

## Providers And State

Set `A3_STATE_DIR` to share run metadata across shells or test processes. Set
`A3_CLAUDE_BIN`, `A3_CODEX_BIN`, `A3_GEMINI_BIN`, `A3_QWEN_BIN`,
`A3_OPENCODE_BIN`, or `A3_TESTECHO_BIN` when a provider binary is not on the
default path.

## Docker Runtime

The Docker runtime image bundles `a3` and every supported coding-agent CLI
(installed as npm packages, including `@openai/codex`) in one environment for
local or CI use:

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
image. See [Development and testing](development.md) for more.

## Package API

```sh
go get github.com/grafana/a3/pkg/a3
```

The main types are `Client`, `Request`, `Run`, `Message`, and `Result`. Use
`Client.Ask` for one-shot prompts and `Client.Start` for streaming events,
interactive input, cancellation, or explicit process control.

```go
client, cleanup := a3.NewClient()
defer cleanup()

result, err := client.Ask(context.Background(), a3.Request{
	Provider: a3.ProviderCodex,
	Prompt:   "Summarize this repository.",
})
if err != nil {
	log.Fatal(err)
}

fmt.Print(result.Output)
```

For events, conversations, shutdown, and process state, see
[API and lifecycle](api-lifecycle.md).

## Focused References

- [API and lifecycle](api-lifecycle.md): `Client`, `Request`, `Run`, events,
  messages, results, conversations, and cancellation.
- [Task files and GitHub Actions](task-actions.md): `.a3/tasks/` files,
  `a3 task run`, action installation, and the autodev example.
- [Development and testing](development.md): test-first workflow, local commands,
  integration helpers, and doc conventions.

Run the test suite with `go test ./...`.
