---
title: Local CLI
---

The `a3` CLI runs and manages coding agents from a terminal. It uses the same
providers and prompts as the [GitHub Action](github-action.md).

## Install

Install the CLI from a checkout of this repository, or directly from the module:

```sh
go install ./cmd/a3
go install github.com/grafana/a3/cmd/a3@latest
```

## Run Prompts

```sh
a3 ask --provider codex "Summarize this repository."
a3 ask --provider pi --pi-provider anthropic \
  --pi-model claude-sonnet-4-5 "Summarize this repository."
a3 ask --provider codex --prompt-file .a3/prompts/autodev.md
a3 providers
```

## Pi Sessions

a3 communicates with Pi through its JSONL RPC mode for both `ask` and
interactive `run` sessions. The initial prompt and later `Conversation.Input` writes
use the same Pi conversation, and the resulting session reference is returned in
`Result.Continuation`. Pi's native `--provider` selects the backing model
provider, so pass it through as `--pi-provider`; credentials come from that
provider. Use `--pi-no-approve` as the explicit unattended default. Add
`--pi-approve` only after reviewing project-local Pi resources; extensions and
packages can execute arbitrary code with the run's permissions.

## Provider Discovery

`a3 providers` lists supported production provider CLIs found on the local machine.

## Related Documentation

- [GitHub Action](github-action.md): action inputs and prompt-file runs.
- [Go API](go-api.md): the same runs from Go, with streaming and lifecycle
  control.
- [Repository README](../README.md): the project overview and its other use
  cases.
