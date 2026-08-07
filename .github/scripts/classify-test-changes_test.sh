#!/usr/bin/env bash

set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
classifier="$script_dir/classify-test-changes.sh"

check() {
  local description="$1"
  local want_go="$2"
  local want_ai_ui="$3"
  local want_go_docs="$4"
  shift 4

  local got
  got="$(printf '%s\n' "$@" | "$classifier")"
  local want
  want="$(printf 'go=%s\nai_ui=%s\ngo_docs=%s' "$want_go" "$want_ai_ui" "$want_go_docs")"
  if [[ "$got" != "$want" ]]; then
    printf '%s: got:\n%s\nwant:\n%s\n' "$description" "$got" "$want" >&2
    return 1
  fi
}

check "README only" false false false README.md
check "documentation image only" false false false docs/assets/provider-pi.png
check "generated Go reference" false false true docs/go/index.html
check "Go docs generator" false false true scripts/gen-go-docs.sh
check "Go source" true false true internal/providers/codex/codex.go
check "Go module metadata" true false true go.mod go.sum
check "nested Go module metadata" true false true cmd/a3/go.mod instrumentation/agento11y/go.sum
check "action source installer" true false false \
  .github/scripts/install-a3-action.sh \
  .github/scripts/install-a3-action_test.sh
check "AI UI verifier and lockfile" false true false \
  pkg/ai-ui/testdata/verify.mjs \
  pkg/ai-ui/testdata/package-lock.json
check "AI UI adapter Go source" true true true pkg/ai-ui/pipe.go
check "stream contract Go source" true true true types.go stream.go
check "test workflow" true true true .github/workflows/test.yml

echo "test change classification passed"
