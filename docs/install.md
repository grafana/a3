---
title: Install
---

# Install

A3 is a Go module. The CLI lives at `cmd/a3`, the public package lives at
`pkg/a3`, and `cmd/a3-testecho` provides a deterministic local agent used by
tests and diagnostics.

## Prerequisites

- Go with module support.
- Provider CLIs for the production providers you intend to run:
  `claude`, `codex`, or `opencode`.
- Optional: `mise`, if you want to use the repository install task.

Provider binaries are not vendored by A3. Install and authenticate them using
their own upstream instructions before running A3 with those providers.

## Install From A Checkout

Install the main CLI:

```sh
go install ./cmd/a3
```

Install the test echo helper:

```sh
go install ./cmd/a3-testecho
```

The helper is useful for checking A3 lifecycle behavior without invoking a real
agent CLI:

```sh
a3 ask --provider testecho "hello"
```

## Install With Mise

The repository includes a mise task that installs both local binaries:

```sh
mise run install
```

## Install From The Module

Install the latest published module version:

```sh
go install github.com/grafana/exp-a3/cmd/a3@latest
```

## Version

Check the installed CLI version:

```sh
a3 --version
a3 version
```

The development default is `0.1.0`. Release builds can override the version
with Go linker flags:

```sh
go build -ldflags "-X main.version=$VERSION" ./cmd/a3
```

## Runtime State Directory

A3 records run metadata so `a3 ps` and `a3 kill` can find processes. Set
`A3_STATE_DIR` when you want an explicit state location:

```sh
export A3_STATE_DIR="$HOME/.local/state/a3"
```

When `A3_STATE_DIR` is not set, A3 uses `$XDG_STATE_HOME/a3`,
`~/.local/state/a3`, or a temporary directory fallback.
