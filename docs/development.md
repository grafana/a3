---
title: Development And Testing
---

# Development And Testing

A3 uses a test-first workflow. Start implementation work by writing or updating
the failing test that describes the intended behavior, then make the smallest
change needed to pass it.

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

- root-level repository contract tests for README, documentation, CI, and
  branch protection expectations.
- CLI tests under `cmd/a3`.
- package contract and integration tests under `pkg/a3`.
- process lifecycle coverage using `cmd/a3-testecho`.

## Test Echo Helper

`a3-testecho` gives tests predictable provider behavior without depending on a
real agent CLI. It is used for stdin/stdout capture, streaming, non-zero exits,
long-running runs, signal handling, and process cleanup.

Install it when running local lifecycle checks outside `go test`:

```sh
go install ./cmd/a3-testecho
a3 ask --provider testecho "hello"
```

## Documentation

GitHub Pages is enabled for the repository with source branch `main` and path
`/docs`. The published site is:

```text
https://fuzzy-carnival-p3vw26j.pages.github.io/
```

Documentation source lives in `docs/`. Keep `docs/index.md` useful as the
landing page, and prefer focused subpages for longer material. Keep `README.md`
concise and link to the Pages site instead of duplicating full guides.

## Commit Style

Use Conventional Commits:

```text
docs: add github pages documentation
feat(cli): add provider passthrough flag
fix(state): preserve run start time
```

Use a scope when it clarifies the touched area. Keep the subject imperative,
concise, and focused on the user-visible or developer-visible change.

## Go Style

Prefer line-of-sight readability:

- small focused functions.
- table-driven tests for cases.
- concrete types until an abstraction is needed.
- tiny interfaces near their consumers.
- explicit errors with useful context.

Avoid indirection that makes the happy path hard to scan.
