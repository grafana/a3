# Trimming a3: genuine cruft only

This plan answers GitHub issue #139, which corrects the over-reaching earlier
draft (#135). That draft proposed deleting the `exp/` tree, the Docker runtime,
`testecho`, `mockproc`, most of the CLI surface, and all non-claude providers,
on the premise that "only the GitHub Action matters."

That premise is wrong. **a3 is a real, working project.** The library, the CLI,
the providers, the examples, the Docker build, and the tests all exist to
support that project and must be kept. So this plan does much less: it keeps the
working project intact and only flags genuine *cruft* — leftover, scratch,
stale, or accidental files that serve no purpose for anyone.

## Corrected premise

The goal is **not** to reduce a3 to a claude-only action. The published
`action.yml` is deliberately multi-provider, the CLI commands are real product
features, and `exp/` is the project's example/experiment surface. Trimming means
removing junk, not removing functionality.

## Genuine cruft candidates

A full survey of the tracked tree (`git ls-files`, 86 files) found the repo to
be in good shape. There are **no** scratch dirs (`tmp/`), no stray empty
directories, no accidental build artifacts, no editor/OS leftovers
(`.DS_Store`, `*.swp`, `*.bak`, `*.orig`), and no abandoned log directories
committed by mistake.

The only items worth flagging are minor and low-stakes:

| Candidate | Rationale | Verification note |
| --- | --- | --- |
| Stale `.codex` reference in this plan's earlier draft | The previous draft asserted "(`.codex` is empty.)" but there is **no** `.codex` directory in the tree at all. The claim was wrong and is now removed by this rewrite. | `find . -maxdepth 1 -name '.codex'` returns nothing; `git ls-files | grep '\.codex'` is empty. No action needed beyond this rewrite. |

Beyond that single stale reference, the survey found nothing that qualifies as
cruft. If genuine junk appears later (a committed `.a3-logs/`, a `tmp/`
directory, an editor swap file, an empty placeholder dir), the rule is simple:
verify it is unreferenced and unimported, then remove it. Nothing currently
meets that bar.

## Explicitly keeping (areas the earlier draft wrongly flagged)

All of the following are part of the working project and stay:

- **`exp/`** (`exp/termview/`, `exp/examples/tui/`, `exp/examples/web/`,
  `exp/README.md`) — the project's example and experiment surface. Keep.
- **The Docker runtime** (`Dockerfile`, `.dockerignore`,
  `testcontracts/docker_runtime_test.go`) — a supported way to run a3 with all
  provider CLIs bundled. Keep.
- **`cmd/a3-testecho/`** — the deterministic test agent used across the test
  suite and for local diagnostics. Keep.
- **`pkg/mockproc/`** — the command-faking test helper used by multiple test
  packages. Keep.
- **The full CLI surface** — `ask`, `task run`, `run`, `ps`, `kill`, and their
  supporting code in `cmd/a3` and `pkg/a3`. These are real product features.
  Keep.
- **All providers** — claude, codex, gemini, qwen, opencode, and testecho
  command builders in `pkg/a3/provider.go`, plus the provider-arg plumbing.
  `action.yml` advertises them as first-class. Keep.
- **All dependencies** — including the `charm.land/bubbletea`, `lipgloss`,
  `creack/pty`, and `hinshun/vt10x` chain used by `exp/`. Since `exp/` stays, so
  do its dependencies. Keep `go.mod` / `go.sum` as-is.
- **Agent guidance and its generator** — `.hatch/` (source of truth) and its
  generated outputs `CLAUDE.md`, `AGENTS.md`, `.rules`, `.cursor/`,
  `.opencode/`, `.claude/`, `.agents/`, `.github/copilot-instructions.md`. These
  drive the coding agents that run inside the action. Keep.
- **`.a3/tasks/autodev.yaml`** — a documented, referenced example task file (see
  `README.md` and `docs/task-actions.md`); it is exercised by the action and the
  tests. Keep.
- **All tests, docs, workflows, and `mise.toml`** — they protect and document
  the working project. Keep.

## Bottom line

The right amount of trimming here is almost none. The repo is clean today; the
earlier draft mistook working features for cruft. Keep the project, fix the one
stale reference, and re-apply the "verify it is junk, then remove it" rule only
if real cruft accumulates later.

Closes #139
