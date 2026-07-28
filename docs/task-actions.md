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
provider settings, arguments, environment, or a conversation id next to the
prompt. Run a task file:

```sh
a3 task run .a3/tasks/autodev.yaml
```

The task file selects the provider and prompt:

```yaml
provider: codex
prompt_file: ../prompts/autodev.md
workdir: .
args:
  - --model
  - gpt-5.5
```

Long prompts can live in a separate file:

```yaml
provider: codex
prompt_file: ../prompts/autodev.md
workdir: .
```

Supported fields:

* `provider` (string) - the agent provider to run. Required.
* `prompt` or `prompt_file` (string) - the prompt text inline, or a path to a
  file containing it. Set exactly one. Relative `prompt_file` paths resolve
  relative to the task file, so `.a3/tasks/autodev.yaml` can reference
  `.a3/prompts/autodev.md` as `../prompts/autodev.md`.
* `workdir` (string) - the working directory the provider runs in.
* `conversation` (string) - a conversation id to continue an existing session.
* `output_log_dir` (string) - the directory to write provider output logs to.
* `args` (list of strings) - extra arguments passed through to the provider.
* `env` (map) - environment variables set for the provider process.
* `sigil` (bool) - wrap the provider CLI with the sigil launcher for Grafana AI
  Observability capture. See [Sigil capture](#sigil-capture).
* `sigil_tags` (list of strings) - `key=value` tags forwarded to the sigil
  launcher so captured runs can be filtered. Requires `sigil: true`.

`prompt_file: -` is not supported in task files because `a3 task run` does not
reserve stdin for the initial prompt. Pi output logs contain raw RPC JSONL,
including messages, tool calls and results, and extension payloads; handle them
as sensitive transcript data.

## Sigil capture

[Sigil](https://github.com/grafana/sigil-sdk) is Grafana AI Observability. Its
`sigil` launcher runs an existing agent (Claude, Codex, opencode, Pi) and records
the session — conversations, tool calls, and costs — to Grafana Cloud.

a3 can run a provider under the launcher instead of invoking it directly. Set
`--sigil` on `a3 ask`/`a3 run`, `sigil: true` in a task file, or `sigil-wrap:
true` on the action. a3 then runs `sigil <agent> -- <the usual provider args>`,
so wrapping only works for providers the launcher knows: `claude`, `codex`,
`opencode`, and `pi`.

```sh
a3 ask --provider claude --sigil "Summarize this repository."
```

Add `--sigil-tags` (comma-separated `key=value`, `sigil_tags` list in a task
file, or `sigil-tags` on the action) to label a run. a3 forwards each as a
sigil-side `--tag`, so the tags land on every captured generation and you can
filter by them in Grafana AI Observability:

```sh
a3 ask --provider claude --sigil --sigil-tags "issue=123,cluster=cli" "Fix the bug."
```

The launcher reads its `SIGIL_*` credentials (`SIGIL_ENDPOINT`,
`SIGIL_AUTH_TENANT_ID`, `SIGIL_AUTH_TOKEN`, `SIGIL_OTEL_EXPORTER_OTLP_ENDPOINT`,
...) from the inherited process environment, falling back to
`~/.config/sigil/config.env`. In a workflow, set those `SIGIL_*` values in the
job `env` block; the action installs the launcher (pinned with `sigil-version`)
and forwards `--sigil` to `a3 ask`. Set `A3_SIGIL_BIN` when the `sigil` binary is
not on the default path.

`sigil-wrap` is independent of the `sigil-enabled` telemetry export: the former
runs the provider through the launcher, the latter builds a3 with the optional
Sigil SDK to export a3's own run lifecycle.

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

      - uses: grafana/a3@v1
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
- uses: grafana/a3@v1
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
- uses: grafana/a3@v1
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

      - uses: grafana/a3@v1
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
- uses: grafana/a3@v1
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
- uses: grafana/a3@v1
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
the consuming repository. grafana/a3 does not sandbox the agent; the prompt,
provider CLI, installed tools, and workflow token determine what the run can do.
The action prints a grouped request summary and streams provider stdout/stderr
into the GitHub Actions log while still writing the same streams to
`output-log-dir` for post-run inspection. While the provider is running, the
action also emits a periodic heartbeat so a silent provider process is visible
in the job log. For Claude Code, `a3 ask --stream-output` requests
`stream-json` output with verbose partial messages by default so long-running
Claude runs expose turn and token events as they happen.

Optional Sigil export is off by default. Set `sigil-enabled: "true"` to install
`a3` with the `a3sigil` build tag and enable the Sigil lifecycle handler. A
local CLI build needs the same tag:

```sh
go install -tags a3sigil ./cmd/a3
```

Use action inputs only for non-secret export settings such as `sigil-endpoint`,
`sigil-protocol`, `sigil-insecure`, `sigil-auth-mode`, `sigil-tenant-id`,
`sigil-basic-user`, or `sigil-capture-prompt-input`. Keep Sigil bearer tokens
and basic passwords in workflow env/secrets as `A3_SIGIL_BEARER_TOKEN` or
`A3_SIGIL_BASIC_PASSWORD`; they are not action inputs.

Prompt capture can record sensitive prompt content and is off by default. Set
`sigil-capture-prompt-input: "true"` in the action, or
`A3_SIGIL_CAPTURE_PROMPT_INPUT=true` for the CLI, only when the workflow should
export prompt text to Sigil. Even without prompt capture, Sigil export may
include model, timing, exit-code, stderr-summary, result, and output-log-path
metadata. a3 exports command path and argument count metadata without exposing
the full provider argument list or environment values.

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
