#!/usr/bin/env sh
# Prove host loops call atask (not POSIX /usr/bin/at) and exit 0 on an empty
# plan, under a deadline. The fixture, deadline wrapper, and isolation live in
# smoke-lib.sh; this file declares only the scenario: which hosts, and that an
# empty plan must exit 0.
set -eu
here=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
repo_root=$(CDPATH='' cd -- "$here/../.." && pwd)
. "$here/smoke-lib.sh"

project=empty-host
fixture_dir=$(fixture_create)
trap 'fixture_destroy "$fixture_dir"' EXIT
seed_isolated_project "$fixture_dir" "$project"
# No task is added: the plan is empty by construction.

for host_script in codex.sh opencode.sh claude-code.sh; do
	with_timeout 10 sh -c '
		unset ATASK_SESSION
		export ATASK_DB="$1/db" ATASK_PROJECT="$2"
		cd "$3"
		sh "examples/hosts/$4"
	' sh "$fixture_dir" "$project" "$repo_root" "$host_script"
done
# custom.sh and executor.sh need an agent command that reads stdin; a no-op
# reader satisfies them without an agent.
with_timeout 10 sh -c '
	unset ATASK_SESSION
	export ATASK_DB="$1/db" ATASK_PROJECT="$2" AGENT_CMD="cat >/dev/null"
	cd "$3"
	sh "examples/hosts/custom.sh"
	sh "examples/executor.sh"
' sh "$fixture_dir" "$project" "$repo_root"
