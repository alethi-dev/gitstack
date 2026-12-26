#!/bin/sh
# Installed by gitstack-server; do not edit. It hands receive-pack's
# @KIND@ lines to the server on its unix socket (GITSTACK_HOOK_SOCKET)
# and prints the answer, which the pushing client sees as remote: lines.
# When the server says it takes the curl call (GITSTACK_HOOK_CURL) and
# curl is on PATH, that is one curl call: the lines go as the raw body,
# the git dir and the environment as headers, so no JSON is built here (a
# ref name can hold a quote). Otherwise the server binary sends the same
# request as JSON. Both fail closed: no socket, no answer in time or an
# answer that is not the server's yes exits non-zero, which refuses a
# pre-receive's push. For curl that is any status but 2xx: a redirect is
# an error too (-L with --max-redirs 0), not a yes.
if [ -n "${GITSTACK_HOOK_CURL:-}" ] && [ -n "${GITSTACK_HOOK_SOCKET:-}" ] &&
	command -v curl >/dev/null 2>&1; then
	case ${GIT_DIR:-.} in
	/*) dir=$GIT_DIR ;;
	*) dir=$PWD/${GIT_DIR:-.} ;;
	esac
	# The socket by its name from its folder, as the server binds it: a
	# path past 103 bytes does not fit a unix socket address on macOS.
	case $GITSTACK_HOOK_SOCKET in
	*/*) sockdir=${GITSTACK_HOOK_SOCKET%/*} sock=./${GITSTACK_HOOK_SOCKET##*/} ;;
	*) sockdir=. sock=./$GITSTACK_HOOK_SOCKET ;;
	esac
	(cd "${sockdir:-/}" && exec curl -q -s --fail-with-body -L --max-redirs 0 --noproxy '*' --unix-socket "$sock" --max-time @TIMEOUT@ \
		-H 'Expect:' \
		-H "X-Gitstack-Git-Dir: $dir" \
		-H "X-Gitstack-Env-GIT_QUARANTINE_PATH: ${GIT_QUARANTINE_PATH:-}" \
		-H "X-Gitstack-Env-GIT_OBJECT_DIRECTORY: ${GIT_OBJECT_DIRECTORY:-}" \
		-H "X-Gitstack-Env-GIT_ALTERNATE_OBJECT_DIRECTORIES: ${GIT_ALTERNATE_OBJECT_DIRECTORIES:-}" \
		-H "X-Gitstack-Env-GIT_PUSH_OPTION_COUNT: ${GIT_PUSH_OPTION_COUNT:-}" \
		-H "X-Gitstack-Env-GITSTACK_PUSHER_ULID: ${GITSTACK_PUSHER_ULID:-}" \
		-H "X-Gitstack-Env-GITSTACK_PUSHER_AGENT: ${GITSTACK_PUSHER_AGENT:-}" \
		-H "X-Gitstack-Env-GITSTACK_PUSHER_TOKEN: ${GITSTACK_PUSHER_TOKEN:-}" \
		-H "X-Gitstack-Env-GITSTACK_PUSH_TOKEN: ${GITSTACK_PUSH_TOKEN:-}" \
		-H "X-Gitstack-Env-GITSTACK_REPO_ID: ${GITSTACK_REPO_ID:-}" \
		-H "X-Gitstack-Env-GITSTACK_REPO_NAME: ${GITSTACK_REPO_NAME:-}" \
		-H "X-Gitstack-Env-GITSTACK_TRACEPARENT: ${GITSTACK_TRACEPARENT:-}" \
		-H "X-Gitstack-Env-GITSTACK_LEASE_TOKEN: ${GITSTACK_LEASE_TOKEN:-}" \
		--data-binary @- @URL@) >&2
	rc=$?
	# 22 is an answer that is not 2xx: curl printed its body, the reason.
	case $rc in
	0) exit 0 ;;
	22) exit 1 ;;
	esac
	case $rc in
	7) why="cannot reach the server on its socket" ;;
	28) why="no answer from the server within @TIMEOUT@ seconds" ;;
	*) why="no answer from the server" ;;
	esac
	echo "gitstack: @KIND@: $why (curl exit $rc); "@FAILED@ >&2
	exit 1
fi
if [ -x @GITSTACK_SERVER_BIN@ ]; then
	exec @GITSTACK_SERVER_BIN@ hook @KIND@
fi
exec gitstack-server hook @KIND@
