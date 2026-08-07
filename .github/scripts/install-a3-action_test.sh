#!/usr/bin/env bash

set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo_root="$(cd "$script_dir/../.." && pwd)"
installer="$script_dir/install-a3-action.sh"

test_dir="$(mktemp -d)"
cleanup() {
  chmod -R u+w "$test_dir" 2>/dev/null || true
  rm -rf "$test_dir"
}
trap cleanup EXIT

mkdir -p "$test_dir/home"

export A3_SOURCE_DIR="$repo_root"
export A3_VERSION=latest
export GIT_CONFIG_GLOBAL=/dev/null
export GIT_CONFIG_NOSYSTEM=1
export GIT_TERMINAL_PROMPT=0
export GOCACHE="$test_dir/build-cache"
export GOBIN="$test_dir/bin"
export GOMODCACHE="$test_dir/module-cache"
export GOPRIVATE=github.com/grafana/a3
export HOME="$test_dir/home"

bash "$installer"

if [[ ! -x "$GOBIN/a3" ]]; then
  echo "installer did not create $GOBIN/a3" >&2
  exit 1
fi

"$GOBIN/a3" providers >/dev/null

echo "action source install passed with an empty module cache and no Git credentials"
