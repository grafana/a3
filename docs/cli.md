---
title: CLI Usage
---

The `a3` command exposes one-shot prompts, interactive runs, run listing,
process termination, and version reporting.

## Commands

```text
a3 ask --provider claude|codex|opencode|testecho [--conversation id] [--workdir dir] [--log-output|--output-log-dir dir] "prompt"
a3 run --provider claude|codex|opencode|testecho [--conversation id] [--workdir dir] [--log-output|--output-log-dir dir] ["prompt"]
a3 ask --provider codex --codex-<native-flag> [value] "prompt"
a3 run --provider claude --claude-<native-flag> [value] ["prompt"]
a3 ps
a3 kill <run-id> [--hard]
a3 version
a3 --version
```

## One-Shot Prompts

`ask` starts a provider, waits for completion, and prints final stdout:

```sh
a3 ask --provider codex "Summarize this repository."
```

For non-zero provider exits, A3 prints captured stderr and returns the provider
exit code when it is available.

## Interactive Runs

`run` starts a provider session and forwards stdin lines to the running process:

```sh
a3 run --provider claude "Help me refactor this package."
```

Provider stdout and stderr are streamed as events and printed by the CLI. The
command exits with the provider exit code.

## Workdirs

When `--workdir` is omitted, A3 uses the current directory where the `a3`
command starts:

```sh
a3 ask --provider opencode --workdir /path/to/repo "Inspect this checkout."
```

The workdir is passed to the provider process and recorded in run state.

## Output Logs

Use `--log-output` to write provider stdout and stderr streams to timestamped
log files under the system temp directory:

```sh
a3 ask --provider codex --log-output "Summarize this repository."
```

Use `--output-log-dir` to choose a specific directory:

```sh
a3 run --provider claude --output-log-dir /tmp/a3-logs "Help me refactor this package."
```

The provider streams are still printed by the CLI while A3 writes the log files.

## Conversations

`--conversation` accepts an A3 conversation ID. Conversation IDs are base64url
encoded query strings that can store provider-specific session identifiers.

Example logical values:

```text
claude=abc&codex=def&opencode=ghi
```

A3 preserves unknown provider keys so future adapters can coexist with current
ones.

## Provider-Native Flags

Provider-prefixed CLI flags pass through to matching provider-native options.
The provider prefix is stripped before the native command starts:

```sh
a3 ask --provider codex --codex-model gpt-5.5 "Use the latest project context."
a3 ask --provider codex --codex-sandbox read-only "Review this repo."
a3 run --provider claude --claude-model sonnet --claude-fast
```

Examples:

| A3 flag | Native flag |
| --- | --- |
| `--codex-model gpt-5.5` | `--model gpt-5.5` |
| `--codex-sandbox read-only` | `--sandbox read-only` |
| `--codex-fast` | `--fast` |
| `--codex-model=gpt-5.5` | `--model=gpt-5.5` |

Passing a prefixed flag with a different `--provider` is a usage error. For
example, `--codex-model` requires `--provider codex`.

## Run State Commands

List known runs:

```sh
a3 ps
```

The output includes run ID, provider, workdir, timestamps, PID, process group,
status, and conversation ID.

Terminate a run gracefully:

```sh
a3 kill <run-id>
```

Hard-kill a run's process group:

```sh
a3 kill <run-id> --hard
```

`a3 kill` reads the same state directory used by running A3 processes. Set
`A3_STATE_DIR` consistently across shells when using `ps` and `kill`.
