#!/usr/bin/env bash

set -euo pipefail

install_dir="${A3_SOURCE_DIR:-}"
if [[ -z "$install_dir" && -d "${GITHUB_ACTION_PATH:-}/cmd/a3" ]]; then
  install_dir="$GITHUB_ACTION_PATH"
fi

if [[ -z "$install_dir" ]]; then
  go install "github.com/grafana/a3/cmd/a3@${A3_VERSION:-latest}"
  exit 0
fi

install_dir="$(cd "$install_dir" && pwd)"
cli_dir="$install_dir/cmd/a3"
adapter_dir="$install_dir/instrumentation/agento11y"

if [[ ! -f "$cli_dir/go.mod" || ! -f "$cli_dir/go.sum" ]]; then
  echo "a3 source directory does not contain cmd/a3 module metadata: $install_dir" >&2
  exit 1
fi
if [[ ! -f "$adapter_dir/go.mod" ]]; then
  echo "a3 source directory does not contain the Agent Observability adapter module: $install_dir" >&2
  exit 1
fi

module_dir="$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/a3-action-module.XXXXXX")"
trap 'rm -rf "$module_dir"' EXIT

modfile="$module_dir/a3-action.mod"
cp "$cli_dir/go.mod" "$modfile"
cp "$cli_dir/go.sum" "${modfile%.mod}.sum"

# The CLI module depends on versioned releases of the private root and adapter
# modules. Replace them with this checkout so a source install never needs Git
# credentials or a warm module cache.
go mod edit -modfile="$modfile" \
  "-replace=github.com/grafana/a3=$install_dir" \
  "-replace=github.com/grafana/a3/instrumentation/agento11y=$adapter_dir"

(
  cd "$cli_dir"
  GOWORK=off go mod tidy -modfile="$modfile"
  GOWORK=off go install -mod=readonly -modfile="$modfile" .
)
