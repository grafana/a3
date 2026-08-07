#!/usr/bin/env bash

# Classify a newline-delimited list of repository paths for the test workflow.
# Keep this dependency-free so the always-running classifier remains cheap.
set -euo pipefail

run_go=false
run_ai_ui=false
run_go_docs=false

read_args=(-r)
if [[ "${1:-}" == "-z" ]]; then
  read_args+=(-d '')
elif [[ $# -ne 0 ]]; then
  echo "usage: $0 [-z]" >&2
  exit 2
fi

while IFS= read "${read_args[@]}" path; do
  case "$path" in
    *.go|go.mod|go.sum|*/go.mod|*/go.sum|go.work|go.work.sum|action.yml|.github/workflows/test.yml|.github/scripts/classify-test-changes.sh|.github/scripts/classify-test-changes_test.sh|.github/scripts/install-a3-action.sh|.github/scripts/install-a3-action_test.sh)
      run_go=true
      ;;
  esac

  case "$path" in
    pkg/ai-ui/*.go|pkg/ai-ui/testdata/*|types.go|activity.go|conversation.go|conversation_hooks.go|process.go|provider_stream.go|start.go|stream.go|.github/workflows/test.yml|.github/scripts/classify-test-changes.sh|.github/scripts/classify-test-changes_test.sh)
      run_ai_ui=true
      ;;
  esac

  case "$path" in
    *.go|go.mod|go.sum|*/go.mod|*/go.sum|go.work|go.work.sum|docs/go/*|scripts/gen-go-docs.sh|mise.toml|.github/workflows/test.yml|.github/scripts/classify-test-changes.sh|.github/scripts/classify-test-changes_test.sh)
      run_go_docs=true
      ;;
  esac
done

printf 'go=%s\n' "$run_go"
printf 'ai_ui=%s\n' "$run_ai_ui"
printf 'go_docs=%s\n' "$run_go_docs"
