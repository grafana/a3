---
name: install-a3
description: Install and configure grafana/a3 in another repository so coding agents can run from GitHub issues, prompts, or task files.
metadata:
  generated: hatch@v1.2.0
  source: .hatch/_skills/install-a3/SKILL.md
---

# install-a3

Use this skill when asked to add grafana/a3 to another repository, set up an
issue-driven coding-agent workflow, or convert a local prompt or task-file
workflow into a GitHub Action.

The goal is a copyable setup that lets maintainers label an issue, start a
provider such as Claude or Codex, and review the pull request the agent opens.

## Choose The Run Shape

Start by deciding how the consuming repository should invoke a3:

- Use an issue-labelled GitHub Action when maintainers want to add a label such
  as `AGENT` to an issue and get a reviewable PR.
- Use a prompt file under `.a3/prompts/` when the team wants reusable agent
  instructions, for example `.a3/prompts/issue-agent.md`.
- Use a task file under `.a3/tasks/` when provider, prompt, arguments,
  environment, output logs, or conversation settings should live in YAML.
- Use the local CLI for one-off checks:

  ```sh
  go install github.com/grafana/a3/cmd/a3@latest
  a3 ask --provider codex "Summarize this repository."
  a3 task run .a3/tasks/autodev.yaml
  ```

## Offer Labels

Before creating labels, offer to help the user create the labels the workflow
expects. The standard trigger label is `AGENT`; the dogfood workflow also uses
an optional `working...` label while an agent is actively working on an issue.

```sh
gh label create AGENT --description "Ask the agent to do this work." --color 8f2979
gh label create "working..." --description "Agent is actively working on this issue." --color d4c5f9
```

Use a different trigger label if the team prefers one, but keep the workflow
condition or `AGENT_ISSUE_LABEL` environment value in sync with the label name.

## Add An Issue Workflow

Create `.github/workflows/agent.yml` in the consuming repository. This minimal
workflow runs when the `AGENT` label is applied:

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
  id-token: write # Vault OIDC login, if the repo sources secrets from Vault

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

      - uses: grafana/a3@v0.3.0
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
and streams provider output to the workflow log. The prompt controls the
agent's autonomy; a production workflow can add steps that commit edits, push a
branch, open a PR, comment on progress, and babysit checks.

## Configure Providers And Secrets

Set `provider` to the agent CLI to run and keep `install-provider-tools` aligned
with it:

| Provider | `provider` | `install-provider-tools` | Typical secret |
| --- | --- | --- | --- |
| Claude | `claude` | `claude` | `ANTHROPIC_API_KEY` |
| Codex | `codex` | `codex` | OpenAI CLI credentials or `OPENAI_API_KEY` |
| Gemini | `gemini` | `gemini` | Gemini CLI credentials |
| Qwen | `qwen` | `qwen` | Qwen Code credentials |
| opencode | `opencode` | `opencode` | opencode credentials |
| Pi | `pi` | `pi` | Credentials for Pi's backing model provider |

a3 uses Pi's JSONL RPC mode for both direct prompts and interactive runs. Pi
selects its backing model provider through native flags. Prefix them with `pi`
when passing them through a3, and explicitly choose whether to trust
project-local Pi resources:

```yaml
provider: pi
install-provider-tools: pi
provider-args: |
  --pi-provider
  anthropic
  --pi-model
  claude-sonnet-4-5
  --pi-no-approve
```

`--pi-no-approve` is the safer default for unattended runs: it ignores
project-local Pi settings, extensions, packages, and resources. Use
`--pi-approve` only after reviewing those resources; Pi extensions and packages
execute arbitrary code with the workflow process's permissions.

Use `install-provider-tools: all` when the workflow may choose from multiple
providers, or a comma-separated subset such as
`install-provider-tools: claude,codex`.

Pass provider authentication through `env`; do not put secrets in
`provider-args`. For Grafana repositories, source secrets from Vault rather than
GitHub Secrets:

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

  - uses: grafana/a3@v0.3.0
    env:
      GH_TOKEN: ${{ github.token }}
      ANTHROPIC_API_KEY: ${{ fromJSON(steps.get-secrets.outputs.secrets).ANTHROPIC_API_KEY }}
    with:
      provider: claude
      install-provider-tools: claude
      prompt: Implement issue #${{ github.event.issue.number }}.
```

Store the Anthropic key at `/ci/repo/<org>/<repo>/anthropic-api-key` with field
`ANTHROPIC_API_KEY`. The job needs `id-token: write` for Vault OIDC login.

## Use Prompt Files Or Task Files

For reusable prompts, commit the prompt and point the action at it:

```yaml
- uses: grafana/a3@v0.3.0
  with:
    provider: codex
    prompt-file: .a3/prompts/autodev.md
    install-provider-tools: codex
    output-log-dir: ./.a3-logs
```

For structured runs, commit a task file:

```yaml
# .a3/tasks/autodev.yaml
provider: codex
prompt_file: ../prompts/autodev.md
args:
  - --model
  - gpt-5.5
```

Then run it from the action:

```yaml
- uses: grafana/a3@v0.3.0
  with:
    task-file: .a3/tasks/autodev.yaml
    install-provider-tools: codex
```

Do not combine `task-file` with `provider`, `prompt`, `prompt-file`, or
`provider-args`. Direct prompt mode requires `provider` and exactly one of
`prompt` or `prompt-file`.

## Validate The Install

After editing the consuming repository:

1. Confirm the labels exist with `gh label list`.
2. Confirm the workflow is visible with `gh workflow list`.
3. Trigger a test issue with `gh issue edit <issue-number> --add-label AGENT`.
4. Watch the run with `gh run list --workflow "a3 agent"` and `gh run watch`.
5. Check that provider logs do not expose secrets and, if configured, that
   `.a3-logs/` contains the expected output files.
