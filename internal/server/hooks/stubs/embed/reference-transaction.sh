#!/bin/sh
# Installed by gitstack-server in the cloud storage core's hooks folder
# (the commit step of docs/design/2026-10-17-cloud-storage.md); do not
# edit. Every git command under a write lease runs it: it hands each ref
# transaction that names a ref the truth stores to the server's commit
# step on the hook socket, and git aborts the transaction unless the
# server says yes. It fails closed: no curl, no socket, no answer in time
# or any answer but 2xx exits non-zero (a redirect too: -L with
# --max-redirs 0 makes it an error).
# The ref lines go as the raw body and everything else as headers, so no
# JSON is built here (a ref name can hold a quote).
#
# The commit step accepts as is, and records nothing for, a transaction
# whose names it does not store (a worktree's HEAD, ORIG_HEAD,
# REBASE_HEAD, refs/worktree/ and the rest: repocache.Stored, whose rule
# is written in below), and ignores every state but prepared, committed
# and aborted. So those are answered here, with the shell's own read and
# no process started: a rebase in a temporary worktree makes dozens.
case $1 in
prepared | committed | aborted) ;;
*)
	while read -r _; do :; done
	exit 0
	;;
esac
# Read up to the first line that names a stored ref, or one that does not
# split into old, new and name (the server refuses it). The lines read so
# far and the rest of stdin then go to the server as git sent them.
nl='
'
head=
send=
while IFS= read -r l || [ -n "$l" ]; do
	head=$head$l$nl
	case $l in
	*' '*' '*)
		name=${l#* }
		name=${name#* }
		;;
	*) name= ;;
	esac
	case $name in
	@UNSTORED@) ;;
	@STORED@ | '')
		send=1
		break
		;;
	esac
done
[ -n "$send" ] || exit 0
case ${GIT_DIR:-.} in
/*) dir=$GIT_DIR ;;
*) dir=$PWD/${GIT_DIR:-.} ;;
esac
if ! command -v curl >/dev/null 2>&1; then
	echo "gitstack: reference-transaction: curl is not installed; the ref change is refused" >&2
	exit 1
fi
cd @SOCKET_DIR@ || exit 1
{
	printf '%s' "$head"
	exec cat
} | curl -q -sS --fail-with-body -L --max-redirs 0 --noproxy '*' --unix-socket @SOCKET_BASE@ --max-time @TIMEOUT@ \
	-H 'Expect:' \
	-H "X-Gitstack-State: $1" -H "X-Gitstack-Git-Dir: $dir" \
	-H "X-Gitstack-Lease-Token: ${GITSTACK_LEASE_TOKEN:-}" \
	-H "X-Gitstack-Command: ${GITSTACK_GIT_COMMAND:-}" \
	-H "X-Gitstack-Receive-Pack: ${GITSTACK_RECEIVE_PACK:-}" \
	-H "X-Gitstack-Env-GITSTACK_PUSHER_ULID: ${GITSTACK_PUSHER_ULID:-}" \
	-H "X-Gitstack-Env-GITSTACK_PUSHER_AGENT: ${GITSTACK_PUSHER_AGENT:-}" \
	-H "X-Gitstack-Env-GITSTACK_PUSHER_TOKEN: ${GITSTACK_PUSHER_TOKEN:-}" \
	-H "X-Gitstack-Env-GITSTACK_PUSH_TOKEN: ${GITSTACK_PUSH_TOKEN:-}" \
	-H "X-Gitstack-Env-GITSTACK_REPO_ID: ${GITSTACK_REPO_ID:-}" \
	-H "X-Gitstack-Env-GITSTACK_REPO_NAME: ${GITSTACK_REPO_NAME:-}" \
	--data-binary @- @URL@ >&2
