---
title: a3
---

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

## Quick Start

Install the CLI from a checkout:

```sh
go install ./cmd/a3
```

Install the deterministic test helper for local lifecycle checks without a real
agent CLI:

```sh
go install ./cmd/a3-testecho
```

## Docker Runtime

The Docker runtime image bundles `a3` and every supported coding-agent CLI in
one environment for local or CI use. The composite GitHub Action does not
require it.

```sh
docker build -t a3-agents .
docker run --rm a3-agents a3 --version
docker run --rm a3-agents claude --version
docker run --rm a3-agents codex --version
docker run --rm a3-agents gemini --version
docker run --rm a3-agents qwen --version
docker run --rm a3-agents opencode --version
```

Provider CLIs install as npm packages, including `@openai/codex`, so Codex uses
the same Node path as Claude Code, Gemini CLI, Qwen Code, and opencode. Provide
provider credentials at runtime via environment variables, mounted config
directories, or the provider's login flow; never bake secrets into the image.

## CLI Usage

Run a one-shot prompt:

```sh
a3 ask --provider codex "Summarize this repository."
```

Start an interactive session:

```sh
a3 run --provider claude "Help me refactor this package."
```

Pass provider-native flags with the provider prefix:

```sh
a3 ask --provider codex --codex-model gpt-5.5 "Use the latest project context."
a3 ask --provider gemini --gemini-model gemini-2.5-pro "Use Gemini for this prompt."
a3 ask --provider qwen --qwen-model qwen3-coder-plus "Use Qwen for this prompt."
```

List and stop recorded runs:

```sh
a3 ps
a3 kill <run-id> --hard
```

## Task Files And GitHub Actions

Task files are a convention for consuming repositories. Put YAML under
`.a3/tasks/` and run it locally:

```sh
a3 task run .a3/tasks/autodev.yaml
```

The same file runs from a workflow:

```yaml
- uses: grafana/a3@v1
  with:
    task-file: .a3/tasks/autodev.yaml
```

An autodev task can have the agent run `gh issue list` and `gh pr list`, cluster
related issues, use sub-agents for independent clusters, open and merge PRs when
allowed, and babysit checks throughout the run. See
[Task files and GitHub Actions](task-actions.md).

## Providers And State

Set `A3_STATE_DIR` to share run metadata across shells or test processes. Set
`A3_CLAUDE_BIN`, `A3_CODEX_BIN`, `A3_GEMINI_BIN`, `A3_QWEN_BIN`,
`A3_OPENCODE_BIN`, or `A3_TESTECHO_BIN` when a provider binary is not on the
default path.

## Package API

Install the package:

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

## Current Status

a3 is a greenfield experiment. APIs, CLI flags, and provider behavior will
change as the implementation follows the project plan. The docs describe current
behavior and call out planned behavior that is not yet stable.

Run the test suite with `go test ./...`.
</content>
</invoke>
