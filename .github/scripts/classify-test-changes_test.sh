#!/usr/bin/env bash

set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
classifier="$script_dir/classify-test-changes.sh"

check() {
  local description="$1"
  local want_go="$2"
  local want_ai_ui="$3"
  shift 3

  local got
  got="$(printf '%s\n' "$@" | "$classifier")"
  local want
  want="$(printf 'go=%s\nai_ui=%s' "$want_go" "$want_ai_ui")"
  if [[ "$got" != "$want" ]]; then
    printf '%s: got:\n%s\nwant:\n%s\n' "$description" "$got" "$want" >&2
    return 1
  fi
}

check "README only" false false README.md
check "documentation image only" false false docs/assets/provider-pi.png
check "Go source" true false internal/providers/codex/codex.go
check "Go module metadata" true false go.mod go.sum
check "AI UI verifier and lockfile" false true \
  pkg/a3/ai-ui/testdata/verify.mjs \
  pkg/a3/ai-ui/testdata/package-lock.json
check "AI UI adapter Go source" true true pkg/a3/ai-ui/pipe.go
check "stream contract Go source" true true types.go stream.go
check "test workflow" true true .github/workflows/test.yml

echo "test change classification passed"
