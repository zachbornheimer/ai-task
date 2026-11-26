#!/usr/bin/env sh
# Shared smoke-test support for examples/hosts: fixture lifecycle (isolated git
# repo + atask DB), stub-harness installation, stub-task seeding, portable
# deadlines, host-wrapper execution, and assertions. Scenario files source this
# and declare only which hosts they cover and which predicates they expect.
set -eu

# One wall-clock deadline wrapper owns the GNU/BSD `timeout` difference so
# scenario files never probe for it.
with_timeout() {
	seconds=$1
	shift
	if timeout --foreground 1 true >/dev/null 2>&1; then
		timeout --foreground "$seconds" "$@"
	else
		timeout "$seconds" "$@"
	fi
}

fixture_create() {
	mktemp -d "${TMPDIR:-/tmp}/atask-host-smoke.XXXXXX"
}

fixture_destroy() {
	fixture_dir=$1
	rm -rf "$fixture_dir"
}

# An isolated git repo seeded with an atask project, so a live task in another
# project can never steal a claim.
seed_isolated_project() {
	fixture_dir=$1
	name=$2
	git -C "$fixture_dir" init -q
	ATASK_DB="$fixture_dir/db" atask init --path "$fixture_dir" --name "$name" --db "$fixture_dir/db" >/dev/null
	git -C "$fixture_dir" add -A
	git -C "$fixture_dir" -c user.name=atask -c user.email=atask@localhost commit -qm "chore: seed throwaway repo for host smoke test"
	ATASK_DB="$fixture_dir/db" atask project --db "$fixture_dir/db" --project "$name" >/dev/null
}
install_stub_harnesses() {
	fixture_dir=$1
	bin="$fixture_dir/bin"
	mkdir -p "$bin"
	stub_harness="$bin/stub"
	cat >"$stub_harness" <<'EOF'
#!/bin/sh
printf 'HARNESS_INVOKED %s\n' "${0##*/}"
cat >/dev/null || true
exit 0
EOF
	chmod +x "$stub_harness"
	for name in grok codex opencode claude; do
		ln -s stub "$bin/$name"
	done
}

# One claimable task. Its proof checks the stub the harness installs, so it is
# a real (failable) check atask will accept, not a no-op.
create_stub_task() {
	fixture_dir=$1
	project=$2
	title=$3
	outcome=$4
	ATASK_DB="$fixture_dir/db" atask add --db "$fixture_dir/db" --project "$project" "$title" --outcome "$outcome" --proof "run: test -f '$fixture_dir'/bin/stub" --regression "run: test -d '$fixture_dir'" >/dev/null
}

# Run one host wrapper against the fixture, from the repo root, with the
# fixture's environment scoped to a subshell.
run_host_wrapper() {
	repo_root=$1
	fixture_dir=$2
	project=$3
	host_script=$4
	(
		unset ATASK_SESSION
		export ATASK_DB="$fixture_dir/db" ATASK_PROJECT="$project" MAX_AGENT_FAILURES=1
		export PATH="$fixture_dir/bin:$PATH"
		cd "$repo_root"
		sh "$repo_root/examples/hosts/$host_script" 2>&1 || true
	)
}

assert_contains() {
	haystack=$1
	needle=$2
	message=$3
	printf '%s\n' "$haystack" | grep -q -- "$needle" && return 0
	printf '%s\n' "$message" >&2
	return 1
}
