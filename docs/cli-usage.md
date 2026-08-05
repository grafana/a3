---
title: Local CLI
---

The `a3` CLI runs and manages coding agents from a terminal. It uses the same
providers, prompts, and task files as the [GitHub Action](github-action.md).

## Install

Install the CLI from a checkout of this repository, or directly from the module:

```sh
go install ./cmd/a3
go install github.com/grafana/a3/cmd/a3@latest
```

## Run Prompts And Task Files

```sh
a3 ask --provider codex "Summarize this repository."
a3 ask --provider pi --pi-provider anthropic \
  --pi-model claude-sonnet-4-5 "Summarize this repository."
a3 ask --provider codex --log-output "Summarize this repository."
a3 ask --provider codex --output-log-dir /tmp/a3-logs "Capture provider logs."
a3 task run .a3/tasks/autodev.yaml
a3 providers
a3 conversations
a3 stop <conversation-id> --force
```

## Pi Sessions

a3 communicates with Pi through its JSONL RPC mode for both `ask` and
interactive `run` sessions. The initial prompt and later `Conversation.Input` writes
use the same Pi conversation, and the resulting session reference is returned in
`Result.ConversationRefs`. Pi's native `--provider` selects the backing model
provider, so pass it through as `--pi-provider`; credentials come from that
provider. Use `--pi-no-approve` as the explicit unattended default. Add
`--pi-approve` only after reviewing project-local Pi resources; extensions and
packages can execute arbitrary code with the run's permissions.

## Logs And Provider Discovery

`--log-output` writes provider stdout and stderr under the default temp
directory. `--output-log-dir` sets the directory explicitly. Pi stdout logs
contain raw RPC JSONL, including messages, tool calls and results, and extension
payloads, so treat them as sensitive transcript data. `a3 providers` lists
supported production provider CLIs found on the local machine.

Add `--o11y` and repeatable `--o11y-tag key=value` to record a run through the
agento11y launcher; see
[Capture runs with agent o11y](github-action.md#capture-runs-with-agent-o11y).

## Related Documentation

- [Prompt files, task files, and GitHub Actions](task-actions.md): `.a3/tasks/`
  files, `a3 task run`, and action inputs.
- [Go API](go-api.md): the same runs from Go, with streaming and lifecycle
  control.
- [Repository README](../README.md): the project overview and its other use
  cases.
