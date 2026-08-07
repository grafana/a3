#!/usr/bin/env bash

set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readiness_workflow="$script_dir/../workflows/agent-pr-merge.yml"
agent_workflow="$script_dir/../workflows/agent.yml"
action="$script_dir/../../action.yml"

if ! grep -Fq -- '--repo "$GITHUB_REPOSITORY"' "$readiness_workflow"; then
  echo "agent PR readiness comments must identify the repository without relying on a checkout" >&2
  exit 1
fi
if ! grep -Fq -- 'pull-requests: write' "$readiness_workflow"; then
  echo "agent PR readiness comments require pull request write permission" >&2
  exit 1
fi
if ! grep -Fq -- 'permission-autoreply: approve' "$agent_workflow"; then
  echo "agent execution must use A3 permission autoreply" >&2
  exit 1
fi
if grep -Eq -- '--claude-(permission-mode|allowedTools)' "$agent_workflow"; then
  echo "agent execution must not use Claude-specific permission flags" >&2
  exit 1
fi
for contract in \
  'collaborators/${login}/permission' \
  'has_write_permission "$PR_COMMENT_AUTHOR"' \
  'has_write_permission "$GITHUB_ACTOR"' \
  'isCrossRepository' \
  'agent/issue-*'; do
  if ! grep -Fq -- "$contract" "$agent_workflow"; then
    echo "agent workflow is missing trust contract: $contract" >&2
    exit 1
  fi
done
if ! grep -Fq -- 'permission-autoreply:' "$action" ||
  ! grep -Fq -- 'if [ -n "$A3_PERMISSION_AUTOREPLY" ]; then' "$action" ||
  ! grep -Fq -- 'request_flags+=(--permission-autoreply "$A3_PERMISSION_AUTOREPLY")' "$action"; then
  echo "action must omit empty autoreply settings and pass explicit settings" >&2
  exit 1
fi

echo "agent workflow contracts passed"
