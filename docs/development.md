---
title: Development And Testing
---

A3 is test-first. Start by writing or updating the failing test that describes
the intended behavior, then make the smallest change that passes it.

## Local Setup

From the repository root:

```sh
go test ./...
go install ./cmd/a3
go install ./cmd/a3-testecho
```

With mise:

```sh
mise run install
```

## Test Suite

Run all tests:

```sh
go test ./...
```

The suite includes:

- package contract and integration tests at the module root.
- CLI tests under `cmd/a3`.
- pinned Vercel AI SDK client compatibility tests under
  `pkg/a3/ai-ui/testdata`.
- process lifecycle coverage using `cmd/a3-testecho`.

Run the same Vercel client check as CI with:

```sh
(cd pkg/a3/ai-ui/testdata && npm ci && npm test)
```

## Agent Pull Request Checks

Agent-created pull requests publish a required `Go tests` check from the agent
workflow. The agent workflow runs the same `go test ./...` command a contributor
runs locally and reports the result back to the pull request as that check.
Reviewers can treat a green `Go tests` check as the agent having run the
standard suite before requesting review.

## Test Echo Helper

`a3-testecho` gives tests predictable provider behavior without a real agent
CLI. It covers stdin/stdout capture, streaming, non-zero exits, long-running
runs, signal handling, and process cleanup.

Install it for local lifecycle checks outside `go test`:

```sh
go install ./cmd/a3-testecho
a3 ask --provider testecho "hello"
```

## Logo Assets

The A3 Signal Echo mark places a literal orange `A3` in front of two restrained
outline echoes. The layers suggest multiple agents converging on one result
while keeping the name legible at icon sizes. It is drawn in code by
`internal/a3logo` rather than kept as a binary original. The logo and icon PNGs
in `docs/assets` are generated output:

```sh
mise run logo
```

`TestLogoAssetsMatchGeneratedMark` fails when a checked-in PNG drifts from the
renderer, so a logo change is a change to `internal/a3logo` plus regenerated
assets.

## Documentation

GitHub Pages is enabled with source branch `main` and path `/docs`. The
published site is:

```text
https://fuzzy-carnival-p3vw26j.pages.github.io/
```

Source lives in `docs/`. Keep `docs/index.md` useful as the landing page and use
focused subpages for longer material. Keep `README.md` concise and link to the
Pages site instead of duplicating full guides. One page owns each use case:
`docs/github-action.md`, `docs/cli-usage.md`, and `docs/go-api.md`. Add new
detail to the owning page and link it from the README rather than growing the
README again.

The Go API reference under `docs/go/` is generated from package documentation.
Regenerate and verify it before committing public API or doc-comment changes:

```sh
mise run go-docs
./scripts/gen-go-docs.sh --check
```

## Commit Style

Use Conventional Commits:

```text
docs: add github pages documentation
feat(cli): add provider passthrough flag
fix(state): preserve run start time
```

Use a scope when it clarifies the touched area. Keep the subject imperative and
concise.

## Go Style

Prefer line-of-sight readability:

- small focused functions.
- table-driven tests for cases.
- concrete types until an abstraction is needed.
- tiny interfaces near their consumers.
- explicit errors with useful context.

Avoid indirection that makes the happy path hard to scan.
