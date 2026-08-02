# a3

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/a3-logo-dark.png">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/a3-logo-light.png">
    <img alt="a3 logo" src="docs/assets/a3-logo.png" width="320">
  </picture>
</p>

a3 runs coding agents from GitHub Actions, a local CLI, or a Go API.

## Use Cases

- [GitHub Actions](#install-the-github-action) — run coding agents from your GitHub workflow.
- [CLI](#local-cli) — run and manage coding agents from your terminal.
- [Go API](#go-api) — add coding agents to your Go programs.

The most common setup is issue-driven: add an `AGENT` label to an issue, let the
GitHub Action start a provider such as Claude or Codex, and review the pull
request it opens.

## Install The GitHub Action

This gets a repository from zero to "label an issue and get a PR" with one
workflow file.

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

      - uses: grafana/a3@v1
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
[.github/workflows/agent.yml](.github/workflows/agent.yml) and the reusable
issue-agent prompt in [.a3/prompts/issue-agent.md](.a3/prompts/issue-agent.md).

### 3/4: Add provider credentials

Each provider authenticates through its own CLI environment variables. Pass those
variables into the `grafana/a3@v1` step with `env`.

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

  - uses: grafana/a3@v1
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

A repository that writes `uses: grafana/a3@v1` is pinned to the `v1` ref of the
action, so a labelled issue runs that ref's code until the workflow moves to
another tag, SHA, or branch. Pin a SHA when a run must be reproducible, or
track a branch to pick up new a3 behavior as soon as it lands.

This repository is the exception: it dogfoods itself. Its
[.github/workflows/agent.yml](.github/workflows/agent.yml) refers to the action
with `uses: ./` and passes `source-dir: ${{ github.workspace }}`, so the action
installs `a3` with `go install ./cmd/a3` from the checked-out source instead of
downloading a published module. An `AGENT`-labelled issue in grafana/a3
therefore runs the current default branch code, including changes merged
minutes earlier and never released as a tag.

## Choose A Provider

Set `provider` to the agent you want and match `install-provider-tools` to the
CLI that should be installed for the run.

| Provider | `provider` | `install-provider-tools` | Typical secret | Auth docs |
| --- | --- | --- | --- | --- |
| Claude | `claude` | `claude` | `ANTHROPIC_API_KEY` | [Claude Code setup](https://docs.claude.com/en/docs/claude-code/setup) |
| Codex | `codex` | `codex` | OpenAI CLI credentials or `OPENAI_API_KEY` | [Codex CLI auth](https://github.com/openai/codex) |
| Gemini | `gemini` | `gemini` | Gemini CLI credentials | [Gemini CLI auth](https://github.com/google-gemini/gemini-cli) |
| Qwen | `qwen` | `qwen` | Qwen Code credentials | [Qwen Code auth](https://github.com/QwenLM/qwen-code) |
| opencode | `opencode` | `opencode` | opencode credentials | [opencode auth](https://opencode.ai/docs/providers/) |
| Pi | `pi` | `pi` | Backing-provider credentials | [Pi provider auth](https://pi.dev/docs/latest/providers) |

Use `install-provider-tools: all` when a workflow may choose among multiple
providers. Use comma- or space-separated values such as
`install-provider-tools: claude,codex` when you need a subset.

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
- uses: grafana/a3@v1
  with:
    provider: codex
    prompt-file: .a3/prompts/autodev.md
    provider-args: |
      --model
      gpt-5.5
    install-provider-tools: codex
    output-log-dir: ./.a3-logs
```

```yaml
- uses: grafana/a3@v1
  with:
    task-file: .a3/tasks/autodev.yaml
    install-provider-tools: codex
```

Use `provider-args` for provider-native flags, one argument per line. Use
`output-log-dir` to keep provider stdout and stderr as files after the run.
Do not put secrets in `provider-args`; pass them through `env`. This repository
keeps reusable prompts in [.a3/prompts/](.a3/prompts/), including
[.a3/prompts/autodev.md](.a3/prompts/autodev.md) and
[.a3/prompts/issue-agent.md](.a3/prompts/issue-agent.md).

## Issue And PR Flow

Agent-generated issue and pull request titles use the `by <a3:claude>` suffix
so generated work is easy to scan in GitHub lists. Agent comments begin with
`[<a3:claude>](https://github.com/grafana/a3)` on its own line, linking back to
the a3 repository.

Example issue title:

```text
feat: open an issue during long runs by <a3:claude>
```

Example pull request title:

```text
feat(ci): update agent progress reporting by <a3:claude>
```

Example comment signature:

```markdown
[<a3:claude>](https://github.com/grafana/a3)

Opened PR #123 for this as part of the `agent-workflow-lifecycle` cluster.

## Progress reporting workflow

The workflow marks issue pickup with a reaction, updates a single issue comment
as the run progresses, rebases before pushing, and reports PR checks as they
finish.

## Files to review

- [.github/workflows/agent.yml](https://github.com/grafana/a3/blob/agent/issue-122/.github/workflows/agent.yml):
  updates issue reactions, the issue comment, and PR check babysitting.
- [ci_workflow_test.go](https://github.com/grafana/a3/blob/agent/issue-122/ci_workflow_test.go):
  covers the workflow contract.

Closes #122
```

## Advanced Features

- [Prompt files, task files, and GitHub Actions](docs/task-actions.md): action
  inputs, provider-tool installation, task YAML, and the autodev example.
- [API and lifecycle](docs/api-lifecycle.md): `Client`, `Request`, `Process`,
  `Pool`, streaming events, conversations, cancellation, and
  `Result.OutputLogPaths`.
- [Development and testing](docs/development.md): test-first workflow, local
  commands, generated docs, and release notes for contributors.
- [GitHub Pages documentation](https://fuzzy-carnival-p3vw26j.pages.github.io/):
  the published docs site.

The repository's autodev task asks the agent to run `gh issue list` and
`gh pr list`, cluster related issues, use sub-agents for independent clusters,
open PRs, merge clean PRs when allowed, and babysit checks throughout the run.
See [.a3/tasks/autodev.yaml](.a3/tasks/autodev.yaml) and
[docs/task-actions.md](docs/task-actions.md).

## Local CLI

Install the CLI from this checkout, or directly from the module:

```sh
go install ./cmd/a3
go install github.com/grafana/a3/cmd/a3@latest
```

Run prompts and task files locally:

```sh
a3 ask --provider codex "Summarize this repository."
a3 ask --provider pi --pi-provider anthropic \
  --pi-model claude-sonnet-4-5 "Summarize this repository."
a3 ask --provider codex --log-output "Summarize this repository."
a3 ask --provider codex --output-log-dir /tmp/a3-logs "Capture provider logs."
a3 task run .a3/tasks/autodev.yaml
a3 providers
a3 ps
a3 kill <process-id> --hard
```

Use `supervise` when another program supplies an exact command and needs A3 to
own its process lifecycle while transparently forwarding stdin, stdout, stderr,
signals, and the child exit code:

```sh
a3 supervise --workdir /path/to/repo -- codex app-server --stdio
```

`supervise` does not translate the command through a provider. It preserves
standard-stream bytes exactly and disables result, event-queue, and stream
replay retention for stdout and stderr, so long-running protocol consumers can
process output incrementally without A3 retaining a second copy in memory.
SIGINT and SIGTERM are forwarded to the child process group, with bounded
escalation to a forced stop. Healthy output continues draining during graceful
shutdown; forced escalation cancels blocked output delivery before waiting.
Integrations can require the current protocol by checking that
`a3 supervise --protocol-version` prints `a3-supervise/1`.

a3 communicates with Pi through its JSONL RPC mode for both `ask` and
interactive `run` sessions. The initial prompt and later `Process.Input` writes
use the same Pi process, and the resulting session ID is returned in
`Result.Conversation`. Pi's native `--provider` selects the backing model
provider, so pass it through as `--pi-provider`; credentials come from that
provider. Use `--pi-no-approve` as the explicit unattended default. Add
`--pi-approve` only after reviewing project-local Pi resources; extensions and
packages can execute arbitrary code with the run's permissions.

`--log-output` writes provider stdout and stderr under the default temp
directory. `--output-log-dir` sets the directory explicitly. Pi stdout logs
contain raw RPC JSONL, including messages, tool calls and results, and extension
payloads, so treat them as sensitive transcript data. `a3 providers` lists
supported production provider CLIs found on the local machine.

## Go API

The public package is `github.com/grafana/a3/pkg/a3`.

```go
process, err := client.Start(ctx, a3.Request{
	Provider: a3.ProviderCodex,
	Prompt:   "Summarize this repository.",
})
if err != nil {
	return err
}

streamDone := make(chan struct{})
go func() {
	defer close(streamDone)
	for event := range process.Stream(ctx) {
		fmt.Print(event.Delta)
	}
}()

input := process.Input()
if _, err := io.WriteString(input, "Focus on the public API."); err != nil {
	return err
}
if _, err := io.WriteString(input, "Call out migration risks."); err != nil {
	return err
}
if err := input.Close(); err != nil {
	return err
}

result, err := process.Wait(ctx)
<-streamDone
```

Use `client.Ask` for one-shot prompts, `client.Start` when you need the assistant
stream and lifecycle control, `client.StartCommand` when an integration supplies
an exact command with byte-exact stdio but still needs A3 lifecycle ownership,
`a3.NewPool` for
batches of independent prompts with bounded concurrency, and `Client.StartTask`
to track a process as named background work. Use `a3.DiscoverProviders(ctx)` to
check which production provider CLIs are available before choosing one. See
[docs/api-lifecycle.md](docs/api-lifecycle.md) for the full `Client`,
`Request`, `Process`, `Pool`, and `Result` reference.

For batch work, configure concurrency on the client and enqueue each prompt as
its own independent agent call:

```go
client, cleanup := a3.NewClient(a3.WithMaxConcurrent(4))
defer cleanup()

pool, err := a3.NewPool(client)
if err != nil {
	log.Fatal(err)
}
defer pool.Close()

processes := make([]*a3.PoolProcess, 0, len(files))
for _, path := range files {
	process, err := pool.EnqueuePrompt(ctx, a3.Request{
		Provider: a3.ProviderCodex,
		Workdir:  repoDir,
	}, "Review "+path)
	if err != nil {
		log.Fatal(err)
	}
	processes = append(processes, process)
}

for _, process := range processes {
	result, err := process.Wait(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Print(result.Output)
}
```

The CLI can use the same pool path by repeating `--prompt-file`:

```sh
a3 ask --provider codex --prompt-file prompts/one.md --prompt-file prompts/two.md
```

Repeated prompt files are independent agent calls. The CLI prints each result
when it finishes, so output order is not guaranteed.

When the pool's waiting queue is full, `Enqueue` and `EnqueuePrompt` return
`a3.ErrPoolQueueFull` immediately.

## Development

Development is test-first: write or update the failing contract, make the
smallest change that passes, and keep the suite green.

```sh
go test ./...
```
