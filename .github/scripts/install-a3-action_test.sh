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

# The source checkout can have newer dependencies than the published CLI module.
# Installing it must reconcile the temporary module without changing checkout metadata.
cp "$repo_root/cmd/a3/go.mod" "$test_dir/cli.go.mod"
cp "$repo_root/cmd/a3/go.sum" "$test_dir/cli.go.sum"
bash "$installer"
cmp "$repo_root/cmd/a3/go.mod" "$test_dir/cli.go.mod"
cmp "$repo_root/cmd/a3/go.sum" "$test_dir/cli.go.sum"

if [[ ! -x "$GOBIN/a3" ]]; then
  echo "installer did not create $GOBIN/a3" >&2
  exit 1
fi

"$GOBIN/a3" providers >/dev/null

# Exercise the composite action's argument assembly with a recording binary.
# An empty input must remain compatible with older a3 versions that do not know
# the flag; an explicit input must be forwarded and validated by the action.
mkdir -p "$test_dir/mock-bin"
cat > "$test_dir/mock-bin/a3" <<'MOCKA3'
#!/usr/bin/env bash
printf '%s\n' "$@" > "$A3_CAPTURE"
MOCKA3
chmod +x "$test_dir/mock-bin/a3"
ruby -ryaml -e '
  action = YAML.load_file(ARGV.fetch(0))
  step = action.fetch("runs").fetch("steps").find { |candidate| candidate["name"] == "Run grafana/a3 prompt" }
  abort "run step not found" unless step
  print step.fetch("run")
' "$repo_root/action.yml" > "$test_dir/run-action.sh"

run_action() {
  local autoreply="$1"
  PATH="$test_dir/mock-bin:$PATH" \
    A3_CAPTURE="$test_dir/a3-args" \
    A3_PROVIDER=testecho \
    A3_PROMPT=hello \
    A3_PROMPT_FILE= \
    A3_PROVIDER_ARGS= \
    A3_PERMISSION_AUTOREPLY="$autoreply" \
    A3_O11Y_ENDPOINT= \
    A3_O11Y_PROTOCOL= \
    A3_O11Y_AUTH_MODE= \
    A3_O11Y_TENANT_ID= \
    A3_O11Y_TAGS= \
    GITHUB_OUTPUT="$test_dir/action-output" \
    bash "$test_dir/run-action.sh" >/dev/null
}

run_action ""
if grep -Fq -- '--permission-autoreply' "$test_dir/a3-args"; then
  echo "empty permission-autoreply unexpectedly passed a CLI flag" >&2
  exit 1
fi

run_action approve
if ! grep -Fxq -- '--permission-autoreply' "$test_dir/a3-args" ||
  ! grep -Fxq -- 'approve' "$test_dir/a3-args"; then
  echo "explicit permission-autoreply was not passed to a3" >&2
  exit 1
fi

rm -f "$test_dir/a3-args"
if run_action sometimes 2>/dev/null || [[ -e "$test_dir/a3-args" ]]; then
  echo "invalid permission-autoreply did not fail before a3 execution" >&2
  exit 1
fi

echo "action source install passed with an empty module cache and no Git credentials"
