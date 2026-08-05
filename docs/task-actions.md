---
title: Prompt files, task files, and GitHub Actions
---

grafana/a3 prompts and task files are conventions for consuming repositories.
Use prompt files under `.a3/prompts/` when the workflow only needs agent
instructions, or YAML task files under `.a3/tasks/` when it needs structured
provider configuration.

Learn more in the [grafana/a3 docs](https://fuzzy-carnival-p3vw26j.pages.github.io/) and the
[grafana/a3 repository](https://github.com/grafana/a3).

## Local prompt runs

Run a prompt file directly:

```sh
a3 ask --provider codex --prompt-file .a3/prompts/autodev.md
```

Or pass a short prompt inline:

```sh
a3 ask --provider codex "Use gh issue list and gh pr list to inspect open work."
```

Prompts are raw text; grafana/a3 does not template them. To read a one-shot
prompt from stdin, use `a3 ask --prompt-file -` with the provider flag, such as
`--provider codex`.

## Structured task runs

Task YAML is the structured option when the consuming repository wants to commit
provider settings, arguments, environment, or conversation references next to the
prompt. Run a task file:

```sh
a3 task run .a3/tasks/autodev.yaml
```

The task file selects the provider and prompt:

```yaml
provider: codex
model: gpt-5.5
sandbox: workspace-write
prompt_file: ../prompts/autodev.md
workdir: .
```

Long prompts can live in a separate file:

```yaml
provider: codex
prompt_file: ../prompts/autodev.md
workdir: .
```

Supported fields:

* `provider` (string) - the agent provider to run. Required.
* `model` (string) - the provider model. Empty uses the provider default.
* `sandbox` (string) - the Codex sandbox policy: `read-only`,
  `workspace-write`, or `danger-full-access`.
* `prompt` or `prompt_file` (string) - the prompt text inline, or a path to a
  file containing it. Set exactly one. Relative `prompt_file` paths resolve
  relative to the task file, so `.a3/tasks/autodev.yaml` can reference
  `.a3/prompts/autodev.md` as `../prompts/autodev.md`.
* `workdir` (string) - the working directory the provider runs in.
* `conversation_refs` (string) - encoded per-provider references used to continue existing sessions.
* `output_log_dir` (string) - the directory to write provider output logs to.
* `args` (list of strings) - extra native arguments not represented by a
  managed task field.
* `env` (map) - environment variables set for the provider process.
* `o11y` (bool) - wrap the provider CLI with the agent o11y launcher. See
  [Agent o11y capture](#agent-o11y-capture).
* `o11y_backend` (string) - optional o11y backend. The default is
  `grafana_agent`.
* `o11y_tags` (list of strings) - `key=value` tags forwarded to the launcher so
  captured runs can be filtered. Requires `o11y: true`.

`prompt_file: -` is not supported in task files because `a3 task run` does not
reserve stdin for the initial prompt. Pi output logs contain raw RPC JSONL,
including messages, tool calls and results, and extension payloads; handle them
as sensitive transcript data.

## Agent o11y capture

The `grafana_agent` o11y backend uses
[grafana/agento11y](https://github.com/grafana/agento11y). Its `agento11y`
launcher runs an existing agent (Claude, Codex, opencode, Pi) and records the
session to Grafana Cloud.

a3 can run a provider under the launcher instead of invoking it directly. Set
`--o11y` on `a3 ask`/`a3 run`, `o11y: true` in a task file, or `o11y: true` on
the action. a3 then runs `agento11y <agent> -- <the usual provider args>`, so
wrapping only works for providers the launcher knows: `claude`, `codex`,
`opencode`, and `pi`.

```sh
a3 ask --provider claude --o11y "Summarize this repository."
```

Add repeatable `--o11y-tag` values (`o11y_tags` list in a task file, or
`o11y-tags` on the action) to label a run. a3 forwards each as a launcher-side
`--tag`:

```sh
a3 ask --provider claude --o11y --o11y-tag issue=123 --o11y-tag cluster=cli "Fix the bug."
```

The launcher reads its `AGENTO11Y_*` credentials from the inherited process
environment, falling back to `~/.config/agento11y/config.env`. In a workflow,
set those values in the job `env` block; the action installs the launcher
(pinned with `o11y-version`) and forwards `--o11y` to `a3 ask`. Set
`A3_O11Y_BIN` when the `agento11y` binary is not on the default path.

## GitHub Action

In another repository, a prompt-first layout looks like this:

```text
consuming-repo/
  .github/workflows/autodev.yml
  .a3/prompts/autodev.md
```

Example workflow with a prompt file:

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

      - name: Check gh auth
        run: |
          gh auth status
        env:
          GH_TOKEN: ${{ github.token }}

      - uses: grafana/a3@v0.9.0
        with:
          provider: codex
          prompt-file: .a3/prompts/autodev.md
          install-provider-tools: codex
```

The issue-agent prompt in `.a3/prompts/issue-agent.md` is a second reusable
prompt shape: it tells an agent that is already assigned to one issue to inspect
comments and related PRs, make the change with tests, and write a contextual
`.a3-logs/pr-body.md` for the surrounding workflow to use.

Example workflow with an inline prompt:

```yaml
- uses: grafana/a3@v0.9.0
  with:
    provider: codex
    prompt: |
      Use gh issue list and gh pr list to inspect open work.
      Cluster related issues, use sub-agents for independent clusters,
      open PRs, merge clean PRs, and babysit checks throughout.
    install-provider-tools: codex
```

Provider-native CLI arguments can be passed in direct prompt mode with
`provider-args`, one argument per line. Use a3 provider-prefixed flags such as
`--claude-permission-mode`; do not pass secrets this way.

```yaml
- uses: grafana/a3@v0.9.0
  with:
    provider: claude
    prompt-file: .a3/prompts/autodev.md
    install-provider-tools: claude
    provider-args: |
      --claude-permission-mode
      acceptEdits
      --claude-allowedTools
      Bash(gh issue view *),Bash(gh issue list *),Bash(gh pr view *),Bash(gh pr list *),Bash(go test *),Bash(git status *),Bash(git diff *),Bash(head *),Bash(tail *),Read,Edit,Write,Glob,Grep
```

The action is named `grafana/a3 agent`. In prompt-file mode
it installs `a3` and runs:

```sh
a3 ask --provider codex --prompt-file .a3/prompts/autodev.md
```

For inline prompts, the action passes `prompt` as the positional prompt to
`a3 ask`.

### Bundled action install

By default the action installs `a3` from the bundled action source rather than
downloading `github.com/grafana/a3`. It uses `GITHUB_ACTION_PATH` to locate the
checked-out action and runs `go install ./cmd/a3` from there, so private-repo
consumers do not need module download access to the grafana/a3 module. Set
`source-dir` to override the install directory, or leave it empty to use the
bundled source.

Which a3 code that install produces depends on how the action is referenced. A
consuming repository writes `uses: grafana/a3@v0.9.0`, so the bundled source is
that released tag and stays there until the workflow moves to another tag, SHA, or
branch. The grafana/a3 repository dogfoods instead: its
[agent workflow](https://github.com/grafana/a3/blob/main/.github/workflows/agent.yml)
uses `uses: ./` with `source-dir: ${{ github.workspace }}`, so an
`AGENT`-labelled issue there runs the default branch code that the job just
checked out rather than any released version.

Task YAML stays supported for compatibility and structured runs:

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

      - name: Check gh auth
        run: |
          gh auth status
        env:
          GH_TOKEN: ${{ github.token }}

      - uses: grafana/a3@v0.9.0
        with:
          task-file: .a3/tasks/autodev.yaml
          install-provider-tools: codex
```

In task-file mode the action runs:

```sh
a3 task run .a3/tasks/autodev.yaml
```

Do not combine `task-file` with `provider`, `prompt`, `prompt-file`, or
`provider-args`. Direct prompt mode requires `provider` and exactly one of
`prompt` or `prompt-file`.

By default, grafana/a3 does not install provider CLIs. Set
`install-provider-tools` to a comma- or space-separated list to install them
before the prompt or task runs:

```yaml
- uses: grafana/a3@v0.9.0
  with:
    provider: codex
    prompt-file: .a3/prompts/autodev.md
    install-provider-tools: claude,codex
```

Use `install-provider-tools: all` to install every supported provider CLI. The
supported values are:

| Value | CLI | Install command | Docs |
| --- | --- | --- | --- |
| `claude` | Claude Code | `npm install --global @anthropic-ai/claude-code` | [Claude Code docs](https://docs.anthropic.com/en/docs/claude-code) |
| `codex` | Codex CLI | `npm install --global @openai/codex` | [Codex CLI docs](https://developers.openai.com/codex/cli) |
| `gemini` | Gemini CLI | `npm install --global @google/gemini-cli` | [Gemini CLI docs](https://developers.google.com/gemini-code-assist/docs/gemini-cli) |
| `qwen` | Qwen Code | `npm install --global @qwen-code/qwen-code` | [Qwen Code docs](https://github.com/QwenLM/qwen-code) |
| `opencode` | opencode | `npm install --global opencode-ai` | [opencode docs](https://opencode.ai/docs) |
| `pi` | Pi | `npm install --global --ignore-scripts @earendil-works/pi-coding-agent` | [Pi provider docs](https://pi.dev/docs/latest/providers) |

grafana/a3 installs the optional Codex CLI with npm because the provider tool
step already sets up Node/npm for the other CLIs. The upstream Codex CLI docs
also document a standalone installer, which is a good option when installing
Codex outside this action. Pi's upstream install command uses
`--ignore-scripts`; Pi does not require dependency lifecycle scripts for normal
npm installs.

a3 runs Pi through its JSONL RPC mode. Pi selects its backing model provider
through native flags; prefix those flags with `pi` when passing them through a3,
for example
`--pi-provider anthropic` and `--pi-model claude-sonnet-4-5`. Use
`--pi-no-approve` as the explicit unattended default. Set `--pi-approve` only
after reviewing project-local Pi resources; extensions and packages can execute
arbitrary code with the workflow's permissions. Authentication comes from the
selected backing provider, such as `ANTHROPIC_API_KEY` or `OPENAI_API_KEY`.

## Screenshot evidence

When an agent changes rendered UI it often needs to capture a screenshot, and
headless Chromium is fiddly on CI: without `--no-sandbox` it aborts with a core
dump, `/dev/shm` is too small so the renderer crashes, and the D-Bus session
errors read like failures. Set `install-browser` to install a headless browser
and put the `a3-screenshot` helper on `PATH`:

```yaml
- uses: grafana/a3@v0.9.0
  with:
    provider: claude
    prompt-file: .a3/prompts/issue-agent.md
    install-provider-tools: claude
    install-browser: chromium
```

The agent then captures a shot in one call instead of rediscovering flags:

```sh
a3-screenshot --url http://localhost:8099/technology/ai-sdk \
  --out "$SCREENSHOT_DIR/desktop.png" --width 1280 --height 800
a3-screenshot --url http://localhost:8099/technology/ai-sdk \
  --out "$SCREENSHOT_DIR/mobile.png" --width 390 --height 844
```

The helper discovers `chromium`, `chromium-browser`, `google-chrome`, or the
binary in `A3_BROWSER`, applies the CI-safe flags, and captures the top of the
page at the requested window size. Pass `--print-command` to preview the exact
Chromium invocation without running it. Supported `install-browser` values are
`true` and `chromium`.

Provider authentication, API keys, secrets, and workflow permissions belong to
the consuming repository. The action adds no isolation of its own; a Codex task
may set `sandbox` to request a Codex runtime policy, while credentials, installed
tools, and workflow-token permissions still determine what the run can do. The
action prints a grouped request summary and streams provider-neutral assistant
text and activity updates into the GitHub Actions log. `--raw` instead emits raw
provider stdout. `output-log-dir` retains raw stdout and stderr for post-run
inspection. While the provider is running, the action also emits a periodic
heartbeat so a silent provider process is visible in the job log.

Use the `o11y`, `o11y-version`, and `o11y-tags` action inputs when the provider
run should be captured through `agento11y`. Pass `AGENTO11Y_*` credentials
through workflow `env` or secrets, not action inputs.

## Autodev example

The example task in this repository is `.a3/tasks/autodev.yaml`. It asks the
agent to run `gh issue list` and `gh pr list`, cluster related issues, work on
independent clusters in sub-agents, open PRs, merge clean PRs when allowed, and
babysit checks throughout the run.

```yaml
provider: codex
prompt_file: ../prompts/autodev.md
workdir: .
```

The prompt text lives in `.a3/prompts/autodev.md` so the same instructions can
be reused by the local CLI, the GitHub Action, and docs examples without copying
the long queue-management prompt into every task file.
