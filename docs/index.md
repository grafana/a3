---
title: a3
---

a3 is an experimental tool for teams that need to execute agent work across CLI
coding agents through one CLI and Go API. It can run prompts from the local CLI,
execute task files from GitHub Actions, and use a Docker runtime where the
supported provider CLIs are already installed.

The runtime starts provider processes, streams output as events, accepts input
for long-running sessions, waits for results, records run state, and terminates
process groups when a run needs to stop.

The project currently targets Claude, Codex, Gemini, Qwen, opencode, and a
test-only `testecho` provider. The public Go package is
`github.com/grafana/a3/pkg/a3`; the command-line entry point is `cmd/a3`.

## Quick Start

Install the CLI from a checkout:

```sh
go install ./cmd/a3
```

Install the optional deterministic test helper when you want local lifecycle
checks without a real agent CLI:

```sh
go install ./cmd/a3-testecho
```

## Docker Runtime

The Docker runtime image is a convenience image for local or CI use when `a3`
and all supported coding-agent CLIs should be available in one environment. It
is not required by the composite GitHub Action.

```sh
docker build -t a3-agents .
docker run --rm a3-agents a3 --version
docker run --rm a3-agents claude --version
docker run --rm a3-agents codex --version
docker run --rm a3-agents gemini --version
docker run --rm a3-agents qwen --version
docker run --rm a3-agents opencode --version
```

Provider CLIs are installed with npm packages, including `@openai/codex`, so
Codex follows the same Node package-manager path as Claude Code, Gemini CLI,
Qwen Code, and opencode in this image. Provide provider credentials at runtime
with environment variables, mounted config directories, or the provider's
normal login flow; do not bake secrets into the image.

## CLI Usage

Run a one-shot prompt:

```sh
a3 ask --provider codex "Summarize this repository."
```

Start an interactive provider session:

```sh
a3 run --provider claude "Help me refactor this package."
```

Use provider-native flags with the provider prefix:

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

The same task file can run from a workflow:

```yaml
- uses: grafana/a3@v1
  with:
    task-file: .a3/tasks/autodev.yaml
```

An autodev task can tell the agent to run `gh issue list` and `gh pr list`,
cluster related issues, use sub-agents for independent clusters, open and merge
PRs when allowed, and babysit checks throughout the run. See
[Task files and GitHub Actions](task-actions.md).

## Providers And State

Set `A3_STATE_DIR` when multiple shells or test processes should share the
same run metadata. Set `A3_CLAUDE_BIN`, `A3_CODEX_BIN`, `A3_GEMINI_BIN`,
`A3_QWEN_BIN`, `A3_OPENCODE_BIN`, or `A3_TESTECHO_BIN` when a provider binary
is not on the default path.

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
})
if err != nil {
	log.Fatal(err)
}

fmt.Print(result.Output)
```

For lifecycle details, including events, conversations, shutdown, and process
state, start with [API and lifecycle](api-lifecycle.md).

## Focused References

- [API and lifecycle](api-lifecycle.md): `Client`, `Request`, `Run`, events,
  messages, results, conversations, and cancellation behavior.
- [Task files and GitHub Actions](task-actions.md): `.a3/tasks/` files,
  `a3 task run`, action installation, and the autodev example.
- [Development and testing](development.md): test-first workflow, local commands,
  integration helpers, and documentation conventions.

## Current Status

a3 is a greenfield experiment. APIs, CLI flags, and provider behavior are
expected to change while the implementation follows the project plan. The docs
describe the current repository behavior and call out planned behavior where it
is not yet stable.

Run the test suite with `go test ./...`.
