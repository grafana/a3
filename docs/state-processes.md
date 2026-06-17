---
title: State And Process Management
---

# State And Process Management

A3 records process metadata for each run and owns provider process groups so
long-running or nested provider work can be listed and stopped.

## State Directory

Run metadata is written as JSON files under:

1. `A3_STATE_DIR`, when set.
2. `$XDG_STATE_HOME/a3`, when `XDG_STATE_HOME` is set.
3. `~/.local/state/a3`, when the home directory is available.
4. A temporary `a3` directory fallback.

Set an explicit directory when using multiple shells or test processes:

```sh
export A3_STATE_DIR="$(mktemp -d)"
```

## Run Metadata

Each state file stores:

| Field | Purpose |
| --- | --- |
| `id` | A3 run ID. |
| `provider` | Provider name. |
| `workdir` | Process working directory. |
| `started_at` | First recorded start time. |
| `updated_at` | Last state update time. |
| `pid` | Provider process ID. |
| `pgid` | Provider process group ID. |
| `status` | Current recorded status, such as `running` or `exited`. |
| `conversation` | Associated A3 conversation ID. |

The state layer supports supervisory tools and the built-in `ps` and `kill`
commands.

## Listing Runs

CLI:

```sh
a3 ps
```

Go:

```go
runs, err := a3.ListRuns(stateDir)
```

`ListRuns` returns an empty slice when the state directory does not exist.

## Signaling Runs

CLI:

```sh
a3 kill <run-id>
a3 kill <run-id> --hard
```

Go:

```go
err := a3.SignalRun(stateDir, runID, false)
err = a3.SignalRun(stateDir, runID, true)
```

Graceful signaling sends `SIGTERM` to the recorded process group. Hard signaling
sends `SIGKILL`.

## Process Groups

Provider processes start in their own process group. A3 signals the process
group rather than only the immediate process so child processes are not left
behind when a run shuts down.

This behavior matters for agent CLIs because they can spawn shells, tools,
language servers, package managers, or nested helper processes.

## Interactive Signal Handling

For `a3 run`, interrupt handling is staged:

- First `Ctrl+C` starts graceful shutdown, cancels stdin forwarding, sends
  termination to the provider process group, and waits briefly.
- Second `Ctrl+C` hard-kills the provider process group.
- If graceful shutdown exceeds the timeout, A3 falls back to hard kill.

`a3 ask` runs under a signal-aware context. If the command context is canceled,
the process runner is expected to stop the provider process.

## Cleanup Expectations

The test suite covers no-orphan behavior with the `testecho` helper. When adding
new lifecycle behavior, prefer tests that prove process groups are stopped and
state remains usable by `ps` and `kill`.
