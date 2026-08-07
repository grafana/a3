#!/usr/bin/env bash

set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readiness_workflow="$script_dir/../workflows/agent-pr-merge.yml"

if ! grep -Fq -- '--repo "$GITHUB_REPOSITORY"' "$readiness_workflow"; then
  echo "agent PR readiness comments must identify the repository without relying on a checkout" >&2
  exit 1
fi

echo "agent workflow contracts passed"
