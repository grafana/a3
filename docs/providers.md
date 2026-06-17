---
title: Providers
---

# Providers

A3 normalizes provider process startup while preserving each provider's native
command-line surface.

## Supported Providers

| Provider | Default binary | Override |
| --- | --- | --- |
| Claude | `claude` | `A3_CLAUDE_BIN` |
| Codex | `codex` | `A3_CODEX_BIN` |
| opencode | `opencode` | `A3_OPENCODE_BIN` |
| Test echo | `a3-testecho` | `A3_TESTECHO_BIN` |

Use environment overrides when a provider binary has a custom path:

```sh
export A3_CODEX_BIN="$HOME/bin/codex"
a3 ask --provider codex "Summarize this repository."
```

## Command Construction

A3 builds provider commands from `a3.Request` values:

| Provider | Command shape |
| --- | --- |
| Claude | `claude -p <prompt>` |
| Codex | `codex exec <prompt>` |
| opencode | `opencode run <prompt>` |
| Test echo | `a3-testecho <mode>` |

Conversation IDs add provider-native resume flags:

| Provider | Resume flag |
| --- | --- |
| Claude | `--resume <id>` |
| Codex | `--resume <id>` |
| opencode | `--session <id>` |

## Native Arguments

The Go API exposes `Request.ExtraArgs` as the low-level escape hatch for native
provider arguments:

```go
result, err := client.Ask(ctx, a3.Request{
	Provider:  a3.ProviderCodex,
	Prompt:    "Review this package.",
	Workdir:   ".",
	ExtraArgs: []string{"--model", "gpt-5.5"},
})
```

The CLI exposes the same idea with provider-prefixed flags. See
[CLI usage](cli.md#provider-native-flags).

## Environment

`Request.Env` appends environment entries to the process environment for the
provider run:

```go
run, err := client.Start(ctx, a3.Request{
	Provider: a3.ProviderCodex,
	Prompt:   "Inspect the current checkout.",
	Workdir:  ".",
	Env:      []string{"A3_EXAMPLE=1"},
})
```

## Test Echo Provider

`testecho` is a local deterministic provider for tests and diagnostics. It is
not intended to complicate the production provider API.

The default mode is `echo`. The repository tests also use modes that exercise
long-running processes, stderr, non-zero exits, slow streaming, and process
cleanup behavior.

From the CLI:

```sh
a3 ask --provider testecho "hello"
a3 run --provider testecho --testecho-mode hang
```

From Go:

```go
result, err := client.Ask(ctx, a3.Request{
	Provider:     a3.ProviderTestEcho,
	Prompt:       "hello",
	TestEchoMode: "echo",
})
```
