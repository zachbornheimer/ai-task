#!/usr/bin/env sh
# Prove host loops claim a live task and invoke the harness binary (stubbed),
# not POSIX /usr/bin/at. The fixture (isolated repo + DB, stub harnesses, one
# claimable task) and the assertions live in smoke-lib.sh; this file declares
# only the scenario: which hosts, and the two predicates.
set -eu
here=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
repo_root=$(CDPATH='' cd -- "$here/../.." && pwd)
. "$here/smoke-lib.sh"

project=claimed-host
fixture_dir=$(fixture_create)
trap 'fixture_destroy "$fixture_dir"' EXIT
seed_isolated_project "$fixture_dir" "$project"
install_stub_harnesses "$fixture_dir"
create_stub_task "$fixture_dir" "$project" "stub task" "stub harness is invoked"

for host_script in grok.sh codex.sh opencode.sh claude-code.sh; do
	output=$(run_host_wrapper "$repo_root" "$fixture_dir" "$project" "$host_script")
	printf '%s\n' "$output"
	assert_contains "$output" "HARNESS_INVOKED" "expected $host_script to invoke the stub harness"
	assert_contains "$output" "== at-" "expected $host_script to claim a task"
done
