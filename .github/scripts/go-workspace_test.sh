#!/usr/bin/env bash

set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
workflow="$repo_root/.github/workflows/test.yml"

workspace_version="$(awk '$1 == "go" { print $2; exit }' "$repo_root/go.work")"
for module in "$repo_root/go.mod" "$repo_root/cmd/a3/go.mod" "$repo_root/instrumentation/agento11y/go.mod"; do
  module_version="$(awk '$1 == "go" { print $2; exit }' "$module")"
  if [[ "$(printf '%s\n%s\n' "$workspace_version" "$module_version" | sort -V | tail -n 1)" != "$workspace_version" ]]; then
    echo "go.work version $workspace_version is lower than $module version $module_version" >&2
    exit 1
  fi
done

if [[ "$(grep -c 'go-version-file: go.work' "$workflow")" -ne 5 ]]; then
  echo "all Go CI jobs must select the workspace toolchain" >&2
  exit 1
fi

echo "Go workspace toolchain contracts passed"
