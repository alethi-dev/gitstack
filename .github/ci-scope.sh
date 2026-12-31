#!/usr/bin/env bash
# Decides whether a CI run has to build and test the code, and writes
# code=true or code=false to $GITHUB_OUTPUT. The CI jobs gate their expensive
# steps on it; they still run (and report success) either way, because the land
# gate needs every check present and green, and the deploy workflow
# (deploy.yml) deploys only a commit whose whole run succeeded. It also
# writes changelog=true when a skipped run changed a changelog entry, and
# links=true when it changed marketing/links.txt, so the one test that
# validates each file still runs.
#
# code=false only for a workflow_dispatch (GitStack asking for checks, or a
# run by hand) whose every changed path is on the docs allowlist, compared
# with:
#   - on a branch other than main: its merge-base on origin/main. That is
#     a request's own branch, gitstack/ci/<request id>, which holds the
#     commit it tests: every batch or review target, and a push(p) of main
#     whose commit main had already moved past when GitStack dispatched it.
#     The latter's commit is on main, so its merge-base is itself, the diff
#     is empty and it runs everything.
#   - on main, for main's push(p) request (GITSTACK_TARGET=push, set from
#     the request's target input; GitStack dispatches it on main when
#     GitHub's main is at the landed commit): the newest main commit whose
#     push(p) run succeeded. Not the parent: GitStack cancels an older main
#     commit's request once a newer land asks again, so the parent may
#     never have been tested. Only a run whose every job in full_jobs
#     concluded success counts: push(p) asks for all of them, but a later
#     request for the same commit (auto-revert asking again for the checks
#     that failed) lists fewer, and its run succeeds with the rest skipped.
#     GitStack dispatches only the full request on main, and this check
#     keeps a partial run from ever counting. A counted run either tested
#     its tree, reused a run of the same tree (below), or skipped by this
#     same rule, so everything up to that commit is covered. Runs by hand
#     don't count, since they may list fewer checks, and neither do
#     scheduled runs, which skip the Go jobs.
# Anything else, including any failure below, prints code=true. So do
# schedule runs, a run by hand on main, and every re-run (run attempt 2
# and up): a re-run is asked to test the commit, such as GitStack's
# auto-revert re-running a red main commit, and must never skip the build
# because a later succeeded run moved the base it compares with.
#
# --reuse-tested-tree (build-and-test, integration, lint, git-probes): in
# main's push(p) run, a job that already passed on the exact tree, every
# file byte for byte, is not run again. It prints code=false when a
# succeeded push or workflow_dispatch run of this workflow had the same
# tree and actually ran and passed this job's steps in tested_steps below;
# that is normally the batch run GitStack asked for on the stack's tip
# before the land. The job, the workflow and the tests are then the same
# files as in that run, so a rerun could only differ through a flake. The
# steps are checked, not just the run's result, because a run that skipped
# by the docs rule, or left the job out, passed without testing anything.
# Each job is judged alone, since the batch run before a land runs only the
# pre-land checks: git-probes, which only main asks for, never finds one
# and always runs there. e2e runs the script without the flag: it runs only
# on main, so no review run has tested the tree in it. First attempts only,
# like the rest of this script.
#
# Allowlist (paths nothing in the build, the tests, or the lint reads,
# except by the steps named here):
#   docs/**   design notes, runbooks, API references; nothing embeds them
#   *.md      at the repo root only (README, AGENTS, CONTRIBUTING, ...)
#   changelog/YYYY-MM-DD-*.md
#             release notes. They are embedded in the server binary, but only
#             the changelog package parses them, and its test is the
#             changelog=true step in build-and-test
#   marketing/links.txt
#             short links for social posts. Embedded in the server binary, but
#             only marketing.ShortLink reads it, and its tests are the
#             links=true step in build-and-test
# Three files it would match run everything, since a Go test reads them
# (tested_docs below):
#   docs/operations/storage.md   internal/server/health
#   LICENSING.md, THIRD_PARTY_NOTICES.md   cmd/gs
# Markdown below the root is NOT docs: internal/gs/skill/gitstack.md is
# //go:embed'ed into gs, the rest of marketing/ is embedded into the server
# binary, and ui/ is code. A skipped main push can still be deployed, so an
# entry here must be safe to ship untested beyond its own step.
set -u

# The steps a reused run must have run and passed, as "<job>/<step name>",
# for the job running this script (GITHUB_JOB). One per job is enough to
# show its scope did not skip it, since a job succeeds only when every step
# that ran passed. Renaming a step here without updating this list turns
# reuse off, never on; so does a job missing from it.
tested_steps() {
	case "${GITHUB_JOB:-}" in
	build-and-test) echo '["build-and-test/Go tests"]' ;;
	integration) echo '["integration/Integration tests"]' ;;
	lint) echo '["lint/Magefiles tests", "lint/UI unit tests"]' ;;
	git-probes) echo '["git-probes/Git behavior probes"]' ;;
	esac
}

# tested_docs matches the docs a Go test reads, so a change to one runs
# everything. .gitstack/policy.star keeps the same list (TESTED_DOCS).
tested_docs='^(docs/operations/storage\.md|LICENSING\.md|THIRD_PARTY_NOTICES\.md)$'

# full_jobs are the jobs main's push(p) asks for (.gitstack/policy.star),
# as a JSON list: a run of main counts as the base above only when each
# of them concluded success, never skipped.
full_jobs='["build-and-test", "integration", "lint", "git-probes", "e2e"]'

# full_run succeeds when run $1's latest attempt concluded every job in
# full_jobs with success. Needs GH_TOKEN with actions: read.
full_run() {
	local ok
	ok=$(gh api "repos/${GITHUB_REPOSITORY:-}/actions/runs/$1/jobs?per_page=100" \
		--jq "[.jobs[] | select(.conclusion == \"success\") | .name] as \$passed
			| ${full_jobs} | all(.[]; . as \$j | any(\$passed[]; . == \$j))") || return 1
	[ "$ok" = true ]
}

# tested_base prints the head commit of the newest succeeded push(p) run on
# main that ran every job in full_jobs, or nothing.
tested_base() {
	local runs id sha
	runs=$(gh run list --repo "${GITHUB_REPOSITORY:-}" --workflow ci.yml \
		--branch main --event workflow_dispatch --status success --limit 50 --json databaseId,headSha,displayTitle \
		--jq '.[] | select(.displayTitle | startswith("gitstack ")) | "\(.databaseId) \(.headSha)"') || return 0
	while read -r id sha; do
		[ -n "$id" ] || continue
		if full_run "$id"; then
			echo "$sha"
			return 0
		fi
	done <<<"$runs"
}

# tested_run prints the URL of a succeeded run that tested HEAD's exact tree
# (see --reuse-tested-tree above), or nothing. It looks at the newest 100
# succeeded runs, a few days of lands. Needs GH_TOKEN with actions: read.
tested_run() {
	local tree ids id ok steps
	steps=$(tested_steps)
	[ -n "$steps" ] || return 0
	tree=$(git rev-parse 'HEAD^{tree}') || return 0
	ids=$(gh api "repos/${GITHUB_REPOSITORY:-}/actions/workflows/ci.yml/runs?status=success&per_page=100" \
		--jq ".workflow_runs[] | select(.head_commit.tree_id == \"${tree}\" and (.event == \"push\" or .event == \"workflow_dispatch\")) | .id") || return 0
	for id in $ids; do
		ok=$(gh api "repos/${GITHUB_REPOSITORY:-}/actions/runs/${id}/jobs?per_page=100" \
			--jq "[.jobs[] | .name as \$job | .steps[] | select(.conclusion == \"success\") | \"\(\$job)/\(.name)\"] as \$passed
				| ${steps} | all(.[]; . as \$s | any(\$passed[]; . == \$s))") || continue
		if [ "$ok" = true ]; then
			echo "https://github.com/${GITHUB_REPOSITORY:-}/actions/runs/${id}"
			return 0
		fi
	done
}

reuse=false
if [ "${1:-}" = --reuse-tested-tree ]; then
	reuse=true
fi
code=true
changelog=false
links=false
base=
case "${GITHUB_EVENT_NAME:-}:${GITHUB_REF:-}:${GITSTACK_TARGET:-}" in
workflow_dispatch:refs/heads/main:push)
	# Needs GH_TOKEN with actions: read. A push(p) run's name is
	# "gitstack <request>"; a run by hand keeps the workflow's.
	base=$(tested_base)
	if [ -z "$base" ]; then
		echo "no succeeded full push(p) run on main found; running everything"
		base=
	elif ! git merge-base --is-ancestor "$base" HEAD; then
		echo "last tested commit ${base} is not behind HEAD; running everything"
		base=
	fi
	;;
workflow_dispatch:refs/heads/main:*) ;;
workflow_dispatch:refs/heads/*)
	if ! base=$(git merge-base origin/main HEAD); then
		echo "could not find the merge-base with origin/main; running everything"
		base=
	fi
	;;
esac
if [ "${GITHUB_RUN_ATTEMPT:-1}" -gt 1 ]; then
	echo "re-run (attempt ${GITHUB_RUN_ATTEMPT}); running everything"
	base=
fi
tested=
if [ "$reuse" = true ] && [ "${GITHUB_EVENT_NAME:-}:${GITHUB_REF:-}:${GITSTACK_TARGET:-}" = workflow_dispatch:refs/heads/main:push ] &&
	[ "${GITHUB_RUN_ATTEMPT:-1}" -eq 1 ]; then
	tested=$(tested_run)
fi
if [ -n "$tested" ]; then
	echo "this exact tree already passed in ${tested}; not testing it again"
	code=false
elif [ -n "$base" ]; then
	if ! files=$(git diff --name-only --no-renames "$base" HEAD); then
		echo "could not diff against ${base}; running everything"
	elif [ -z "$files" ]; then
		echo "no changes since ${base}; running everything"
	else
		echo "changed since ${base}:"
		printf '%s\n' "$files" | sed 's/^/  /'
		other=$(printf '%s\n' "$files" | grep -vE '^(docs/.+|[^/]+\.md|changelog/[0-9][^/]*\.md|marketing/links\.txt)$' || true)
		if [ -z "$other" ] && ! printf '%s\n' "$files" | grep -qE "$tested_docs"; then
			code=false
			if printf '%s\n' "$files" | grep -qE '^changelog/'; then
				changelog=true
			fi
			if printf '%s\n' "$files" | grep -qxF marketing/links.txt; then
				links=true
			fi
		fi
	fi
fi
echo "code=${code} changelog=${changelog} links=${links}"
printf 'code=%s\nchangelog=%s\nlinks=%s\n' "$code" "$changelog" "$links" >>"$GITHUB_OUTPUT"
