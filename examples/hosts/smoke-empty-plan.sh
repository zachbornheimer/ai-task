#!/usr/bin/env sh
# Prove host loops call atask (not POSIX /usr/bin/at) and exit 0 on an
# empty plan. Uses a throwaway git repo + ATASK_DB so a live in-progress
# task in another project cannot block claim --wait.
set -eu
root=$(CDPATH='' cd -- "$(dirname "$0")/../.." && pwd)
d=$(mktemp -d "${TMPDIR:-/tmp}/atask-empty-host.XXXXXX")
cleanup() { rm -rf "$d"; }
trap cleanup EXIT
git -C "$d" init -q
ATASK_DB="$d/db" atask init --path "$d" --name empty-host --db "$d/db" >/dev/null
git -C "$d" add -A && git -C "$d" -c user.name=atask -c user.email=atask@localhost commit -qm "chore: seed throwaway repo for the empty-plan smoke test"
ATASK_DB="$d/db" atask project --db "$d/db" --project empty-host >/dev/null
unset ATASK_SESSION
export ATASK_DB="$d/db" ATASK_PROJECT=empty-host
# GNU timeout --foreground keeps the host loop in the terminal's process
# group so it still reads EOF; BSD timeout has no such flag.
if timeout --foreground 1 true >/dev/null 2>&1; then
	run() { timeout --foreground 10 "$@"; }
else
	run() { timeout 10 "$@"; }
fi
cd "$root"
run sh examples/hosts/codex.sh
run sh examples/hosts/opencode.sh
run sh examples/hosts/claude-code.sh
AGENT_CMD='cat >/dev/null' run sh examples/hosts/custom.sh
AGENT_CMD='cat >/dev/null' run sh examples/executor.sh
