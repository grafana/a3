---
title: GitHub Action
---

The a3 action runs a coding agent from a GitHub workflow. This page gets a
repository from zero to "label an issue and get a PR" with one workflow file,
then covers provider choice, run capture, and the action inputs.

## Install The GitHub Action

### 1/4: Create the AGENT label

Create the label once in the repository that should run the agent:

```sh
gh label create AGENT --description "Ask the agent to do this work." --color 8f2979
```

Use a different label name if your team prefers one. Keep the workflow `if:`
condition in step 2 in sync with the name you choose.

### 2/4: Add the workflow

Create `.github/workflows/agent.yml`:

```yaml
name: a3 agent

on:
  issues:
    types: [labeled]

permissions:
  contents: write
  issues: write
  pull-requests: write
  checks: read
  id-token: write # Vault OIDC login

jobs:
  agent:
    if: github.event.label.name == 'AGENT'
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v6

      - name: Check GitHub token
        run: gh auth status
        env:
          GH_TOKEN: ${{ github.token }}

      - uses: grafana/a3@v0.2.2
        env:
          GH_TOKEN: ${{ github.token }}
          ANTHROPIC_API_KEY: ${{ secrets.ANTHROPIC_API_KEY }}
        with:
          provider: claude
          install-provider-tools: claude
          prompt: |
            Follow .a3/prompts/issue-agent.md.
            Implement GitHub issue #${{ github.event.issue.number }}.
            Inspect the issue body and comments, make the requested change,
            update tests, and open a reviewable pull request.
```

The action installs `a3`, optionally installs the provider CLI, runs the prompt,
and streams provider output into the workflow log. Your prompt decides how much
autonomy the agent has. For a fuller dogfood workflow that commits changes,
opens the PR, comments on progress, and babysits checks, see
[.github/workflows/agent.yml](../.github/workflows/agent.yml) and the reusable
issue-agent prompt in [.a3/prompts/issue-agent.md](../.a3/prompts/issue-agent.md).

### 3/4: Add provider credentials

Each provider authenticates through its own CLI environment variables. Pass those
variables into the `grafana/a3@v0.2.2` step with `env`.

For Grafana repositories, source secrets from Vault rather than GitHub Secrets:

```yaml
permissions:
  id-token: write

steps:
  - uses: actions/checkout@v6

  - id: get-secrets
    uses: grafana/shared-workflows/actions/get-vault-secrets@v2.0.0
    with:
      vault_instance: dev
      repo_secrets: |
        ANTHROPIC_API_KEY=anthropic-api-key:ANTHROPIC_API_KEY

  - uses: grafana/a3@v0.2.2
    env:
      GH_TOKEN: ${{ github.token }}
      ANTHROPIC_API_KEY: ${{ fromJSON(steps.get-secrets.outputs.secrets).ANTHROPIC_API_KEY }}
    with:
      provider: claude
      install-provider-tools: claude
      prompt: Implement issue #${{ github.event.issue.number }}.
```

Store the Anthropic key at the repo Vault path
`/ci/repo/<org>/<repo>/anthropic-api-key` with field `ANTHROPIC_API_KEY`.
The job needs `id-token: write` for Vault OIDC login, and the `repo_secrets`
entry maps `anthropic-api-key:ANTHROPIC_API_KEY` into the action environment.

#### Seed the Vault secret

From the consuming repo root, seed the repo secret with the Grafana
`deployment_tools` Vault wrapper. Assuming `deployment_tools` is checked out next
to the repo:

```sh
VAULT_INSTANCE=dev ../deployment_tools/scripts/vault/vault-put \
  ci/repo/{org}/{repo}/anthropic-api-key \
  ANTHROPIC_API_KEY=@/data/path/to/anthropic-key.txt
```

The wrapper mounts `$PWD` as `/data`, so local files are referenced as
`@/data/<relative-path>` from the repo root. If the secret path already exists,
prefer `../deployment_tools/scripts/vault/vault-patch` with the same arguments:
`vault-put` replaces the whole secret, including any fields not listed.

The workflow entry
`ANTHROPIC_API_KEY=anthropic-api-key:ANTHROPIC_API_KEY` maps to the repo path
`ci/repo/{org}/{repo}/anthropic-api-key`, field `ANTHROPIC_API_KEY`, and exposes
that value to the action as `ANTHROPIC_API_KEY`.

An `i/o timeout` against `vault.grafana-dev.net:443` usually means the host
cannot reach Vault because of network/VPN/corp connectivity. Optional host
check:

```sh
nc -vz vault.grafana-dev.net 443
```

### 4/4: Label an issue

Open or pick an issue, add the `AGENT` label, and watch the Actions run:

```sh
gh issue edit 123 --add-label AGENT
gh run list --workflow "a3 agent"
```

The simple workflow above runs the prompt. A production workflow usually also
commits edits, pushes a branch, opens a PR, links it back with `Closes #123`,
and waits for checks before asking for review.

### Which a3 Code Runs

A repository that writes `uses: grafana/a3@v0.2.2` is pinned to that released
action tag, so a labelled issue runs that ref's code until the workflow moves to
another tag, SHA, or branch. Pin a SHA when a run must be reproducible, or
track a branch to pick up new a3 behavior as soon as it lands.

This repository is the exception: it dogfoods itself. Its
[.github/workflows/agent.yml](../.github/workflows/agent.yml) refers to the
action with `uses: ./` and passes `source-dir: ${{ github.workspace }}`, so the
action installs `a3` with `go install ./cmd/a3` from the checked-out source
instead of downloading a published module. An `AGENT`-labelled issue in
grafana/a3 therefore runs the current default branch code, including changes
merged minutes earlier and never released as a tag.

## Choose A Provider

Set `provider` to the agent you want and match `install-provider-tools` to the
CLI that should be installed for the run.

| Provider | `provider` | `install-provider-tools` | Typical secret | Auth docs |
| --- | --- | --- | --- | --- |
| Claude | `claude` | `claude` | `ANTHROPIC_API_KEY` | [Claude Code setup](https://docs.claude.com/en/docs/claude-code/setup) |
| Codex | `codex` | `codex` | OpenAI CLI credentials or `OPENAI_API_KEY` | [Codex CLI auth](https://github.com/openai/codex) |
| Gemini | `gemini` | `gemini` | Gemini CLI credentials | [Gemini CLI auth](https://github.com/google-gemini/gemini-cli) |
| Cursor | `cursor` | `cursor` | `CURSOR_API_KEY` | [Cursor CLI auth](https://docs.cursor.com/en/cli/reference/authentication) |
| Qwen | `qwen` | `qwen` | Qwen Code credentials | [Qwen Code auth](https://github.com/QwenLM/qwen-code) |
| opencode | `opencode` | `opencode` | opencode credentials | [opencode auth](https://opencode.ai/docs/providers/) |
| Pi | `pi` | `pi` | Backing-provider credentials | [Pi provider auth](https://pi.dev/docs/latest/providers) |

Use `install-provider-tools: all` when a workflow may choose among multiple
providers. Use comma- or space-separated values such as
`install-provider-tools: claude,cursor` when you need a subset.

### Capture Runs With Agent o11y

Add `--o11y` to `a3 ask`/`a3 run`, `o11y: true` to a task file, or
`o11y: true` to the action to run a provider under the
[agento11y](https://github.com/grafana/agento11y) launcher. a3 runs
`agento11y <agent> -- <the usual provider args>`, so it wraps `claude`,
`codex`, `opencode`, and `pi`. The launcher reads `AGENTO11Y_*` credentials from
the environment or `~/.config/agento11y/config.env`; the action installs the
launcher and forwards `--o11y`.

Label runs with repeatable `--o11y-tag key=value` (`o11y_tags` in a task file,
`o11y-tags` on the action), for example
`--o11y-tag issue=123 --o11y-tag cluster=cli`.

## Customize The Run

The action supports direct prompts, prompt files, and structured task files:

```yaml
- uses: grafana/a3@v0.2.2
  with:
    provider: codex
    prompt-file: .a3/prompts/autodev.md
    provider-args: |
      --codex-model
      gpt-5.5
    install-provider-tools: codex
    output-log-dir: ./.a3-logs
```

```yaml
- uses: grafana/a3@v0.2.2
  with:
    task-file: .a3/tasks/autodev.yaml
    install-provider-tools: codex
```

Use `provider-args` for provider-native flags, one argument per line. Use
`output-log-dir` to keep provider stdout and stderr as files after the run.
Do not put secrets in `provider-args`; pass them through `env`. This repository
keeps reusable prompts in [.a3/prompts/](../.a3/prompts/), including
[.a3/prompts/autodev.md](../.a3/prompts/autodev.md) and
[.a3/prompts/issue-agent.md](../.a3/prompts/issue-agent.md).

## Related Documentation

- [Prompt files, task files, and GitHub Actions](task-actions.md): the full
  action input reference, task YAML, and the autodev example.
- [Local CLI](cli-usage.md): run the same prompts and task files from a
  terminal.
- [Repository README](../README.md): the project overview and its other use
  cases.
