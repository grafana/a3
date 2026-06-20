---
title: Development And Testing
---

A3 is test-first. Start by writing or updating the failing test that describes
the intended behavior, then make the smallest change that passes it.

Agent smoke test ran successfully.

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

## Docker Runtime

The Docker runtime image bundles `a3`, `a3-testecho`, and the supported
coding-agent CLIs for local and CI experiments. Build it from the repository
root:

```sh
docker build -t a3-agents .
docker run --rm a3-agents a3 --version
docker run --rm a3-agents claude --version
docker run --rm a3-agents codex --version
docker run --rm a3-agents gemini --version
docker run --rm a3-agents qwen --version
docker run --rm a3-agents opencode --version
```

Provider CLIs install as npm packages, including `@openai/codex`, to keep one
package-manager path for the Node-based CLIs. Provide provider credentials at
runtime via environment variables, mounted config directories, or each
provider's login flow; never bake secrets into the image.

## Test Suite

Run all tests:

```sh
go test ./...
```

The suite includes:

- root-level repository contract tests for README, docs, CI, and branch
  protection.
- CLI tests under `cmd/a3`.
- package contract and integration tests under `pkg/a3`.
- process lifecycle coverage using `cmd/a3-testecho`.

## Test Echo Helper

`a3-testecho` gives tests predictable provider behavior without a real agent
CLI. It covers stdin/stdout capture, streaming, non-zero exits, long-running
runs, signal handling, and process cleanup.

Install it for local lifecycle checks outside `go test`:

```sh
go install ./cmd/a3-testecho
a3 ask --provider testecho "hello"
```

## Documentation

GitHub Pages is enabled with source branch `main` and path `/docs`. The
published site is:

```text
https://fuzzy-carnival-p3vw26j.pages.github.io/
```

Source lives in `docs/`. Keep `docs/index.md` useful as the landing page and use
focused subpages for longer material. Keep `README.md` concise and link to the
Pages site instead of duplicating full guides.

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
</content>
