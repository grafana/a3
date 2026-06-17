---
title: Task files and GitHub Actions
---

A3 task files are a convention for consuming repositories. Put YAML files under
`.a3/tasks/` in the repository where the agent should work, then run them
locally with the CLI or remotely with the GitHub Action.

## Local task runs

Run a task file explicitly:

```sh
a3 task run .a3/tasks/autodev.yaml
```

The task file selects the provider and prompt:

```yaml
provider: codex
prompt: |
  Use gh issue list and gh pr list to inspect open work.
  Cluster related issues, use sub-agents for independent clusters,
  open PRs, merge clean PRs, and babysit checks throughout.
workdir: .
args:
  - --model
  - gpt-5.5
```

Long prompts can live in a separate file:

```yaml
provider: codex
prompt_file: prompts/autodev.md
workdir: .
```

Supported fields are `provider`, `prompt`, `prompt_file`, `workdir`,
`conversation`, `output_log_dir`, `args`, and `env`. `provider` is required, and
task files must set exactly one of `prompt` or `prompt_file`. Relative
`prompt_file` paths are resolved relative to the task file, so
`.a3/tasks/autodev.yaml` can reference `.a3/tasks/prompts/autodev.md` as
`prompts/autodev.md`.

Prompts are raw text; A3 does not template them. `prompt_file: -` is not
supported in task files because `a3 task run` does not reserve stdin for the
initial prompt. For a one-shot CLI prompt from stdin, use
`a3 ask --prompt-file -` with the usual provider flag, such as
`--provider codex`.

## GitHub Action

In another repository, use this layout:

```text
consuming-repo/
  .github/workflows/autodev.yml
  .a3/tasks/autodev.yaml
```

Example workflow:

```yaml
name: Autodev

on:
  workflow_dispatch:

permissions:
  contents: write
  issues: write
  pull-requests: write

jobs:
  autodev:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v6

      - name: Set up provider and gh auth
        run: |
          echo "install and authenticate codex or claude here"
          gh auth status
        env:
          GH_TOKEN: ${{ github.token }}

      - uses: grafana/a3@v1
        with:
          task-file: .a3/tasks/autodev.yaml
```

The action installs `a3` and runs:

```sh
a3 task run .a3/tasks/autodev.yaml
```

Provider CLIs, `gh` authentication, secrets, and workflow permissions belong to
the consuming repository. A3 does not sandbox the agent; the prompt, provider
CLI, installed tools, and workflow token determine what the run can do.

## Autodev example

The example task in this repository is `.a3/tasks/autodev.yaml`. It asks the
agent to run `gh issue list` and `gh pr list`, cluster related issues, work on
independent clusters in sub-agents, open PRs, merge clean PRs when allowed, and
babysit checks throughout the run.
