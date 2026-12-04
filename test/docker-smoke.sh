#!/usr/bin/env bash
#
# Container smoke test: build the production image, boot it with the
# shipped compose.yaml (the server and its Postgres, git data on the storage
# core over a folder on the gitstack-data volume), and assert
#   1. the server comes up healthy and ready (its app tables migrated in the
#      Postgres container beside it, HTTP serving),
#   2. the gitstack-server process runs as a non-root UID,
#   3. the server runs the storage core, and its first start linked the new
#      object folder to the database (the log, and the admin storage status),
#   4. a push, a review, a land and a clone work end to end,
#   5. the repo's files are in the object folder, written by the server's
#      unprivileged user, the server keeps nothing else on /data, and its
#      lease holder id and instance lock are in the scratch folder,
#   6. a recreated container (its caches on the container's own disk gone)
#      serves the same repo from Postgres and the object folder alone, and
#      takes another push,
#   7. a backup taken as the self-hosting guide says (pg_dump, then a copy
#      of /data) restores into new volumes: the restored database is linked
#      to the folder with `storage bind --adopt`, and serves the same repo,
#   8. SIGTERM shuts the container down gracefully (exit code 0),
#   9. a root-owned volume mounted at /data (host binds, data written by
#      pre-non-root deploys), holding what older builds kept there (their
#      repo root, SQLite file, holder id and lock), is repaired by the
#      entrypoint, and the server still runs unprivileged, on the storage
#      core, under a holder id of its own.
#
# The full product workflows are covered by the Go integration suite
# (./test/integration/); this script proves the packaged container and the
# shipped compose file work.
#
# The compose project runs the server and its Postgres as a self-host would
# (test/compose.smoke.yaml adds dev login). The git steps run gs inside the
# server's container, as an account minted with dev login. The root-owned
# volume check runs one more server on the project's network, with a
# database of its own.
#
# Requires Docker. Run from anywhere inside the repo:
#   ./test/docker-smoke.sh
# Reuse a prebuilt image with: GITSTACK_SMOKE_IMAGE=<image> ./test/docker-smoke.sh --no-build

set -euo pipefail

REPO_DIR=$(git rev-parse --show-toplevel)
IMAGE=${GITSTACK_SMOKE_IMAGE:-gitstack-smoke:local}
PROJECT="gitstack-smoke-$$"
VOL_NAME="gitstack-smoke-vol-$$"
VOLUME="gitstack-smoke-data-$$"
WORK=$(mktemp -d)
OUT="$WORK/out"
compose() {
	GITSTACK_IMAGE="$IMAGE" GITSTACK_BIND="127.0.0.1:" GITSTACK_PUBLIC_URL="http://localhost:8080" \
		GITSTACK_SECRET_KEY=docker-smoke-secret \
		docker compose -p "$PROJECT" -f "$REPO_DIR/compose.yaml" -f "$REPO_DIR/test/compose.smoke.yaml" "$@"
}

if [[ "${1:-}" != "--no-build" ]]; then
	docker build -t "$IMAGE" "$REPO_DIR"
fi

cleanup() {
	rm -rf "$WORK"
	docker rm -f "$VOL_NAME" >/dev/null 2>&1 || true
	docker volume rm -f "$VOLUME" >/dev/null 2>&1 || true
	compose down -v >/dev/null 2>&1 || true
}
trap cleanup EXIT

fail() {
	local name=$1 msg=$2
	echo "FAIL: $msg" >&2
	[[ -s "$OUT" ]] && { echo "--- output ---" >&2; cat "$OUT" >&2; }
	echo "--- container logs ($name) ---" >&2
	docker logs "$name" >&2 || true
	exit 1
}

running() {
	[[ "$(docker inspect -f '{{.State.Running}}' "$1" 2>/dev/null)" == "true" ]]
}

# logged reports whether the container's log has a line with text. The log
# is read whole first: grep -q stopping early would fail the pipe.
logged() {
	local logs
	logs=$(docker logs "$1" 2>&1)
	grep -qF "$2" <<<"$logs"
}

# Health polling: proves the HTTP server is up and its ready gate opened
# (the app tables answered and migrated, the boot work ran). The health
# check answers 200 while the gate is closed, so it reads "ready".
wait_healthy() {
	local name=$1
	local healthy=""
	for i in $(seq 1 60); do
		running "$name" || fail "$name" "container exited during startup"
		if docker exec "$name" curl -fsS http://localhost:8080/api/v1/health 2>/dev/null | grep -q '"ready":true'; then
			healthy=1
			break
		fi
		sleep 1
	done
	[[ "$healthy" == "1" ]] || fail "$name" "server never became healthy and ready on /api/v1/health"
}

# The server process must not run as root. Walk /proc for the gitstack-server
# process (tini is PID 1; the server is its child) and read the real UID from
# its status file.
assert_nonroot() {
	local name=$1
	local server_uid
	server_uid=$(docker exec "$name" sh -c '
		for p in /proc/[0-9]*; do
			if [ "$(cat "$p/comm" 2>/dev/null)" = "gitstack-server" ]; then
				grep "^Uid:" "$p/status" | cut -f2
				exit 0
			fi
		done
		exit 1
	') || fail "$name" "no gitstack-server process found in container"
	if [[ "$server_uid" == "0" ]]; then
		fail "$name" "gitstack-server is running as root (uid 0)"
	fi
	echo "OK: gitstack-server runs as uid $server_uid (non-root)"
}

# The admin storage status: the storage core, its folder linked.
assert_core_linked() {
	local status
	status=$(docker exec "$NAME" curl -fsS -H "Authorization: Bearer $TOKEN" http://localhost:8080/api/v1/admin/storage) ||
		fail "$NAME" "the admin storage status did not answer"
	grep -q '"mode": *"core"' <<<"$status" || fail "$NAME" "the admin storage status is not mode core: $status"
	grep -q '"linked": *true' <<<"$status" || fail "$NAME" "the object folder is not linked: $status"
}

# A shell as the server's user inside its container, gs signed in as the
# smoke account. Its output goes to $OUT.
in_container() {
	docker exec -u gitstack -w /var/lib/gitstack -e GS_TOKEN="$TOKEN" -e GS_SERVER=http://localhost:8080 \
		-e GIT_AUTHOR_NAME=smoke -e GIT_AUTHOR_EMAIL=smoke@example.com \
		-e GIT_COMMITTER_NAME=smoke -e GIT_COMMITTER_EMAIL=smoke@example.com \
		"$NAME" sh -euc "$1" >"$OUT" 2>&1
}

# expect_line fails unless $OUT has the line.
expect_line() {
	grep -qxF "$1" "$OUT" || fail "$NAME" "$2"
}

# A fresh clone of the landed repo: main where the land left it, with its
# file.
assert_landed_repo() {
	local dir=$1
	in_container "
		gs clone smoke/app $dir >/dev/null
		cat $dir/README.md
		git -C $dir rev-parse refs/remotes/origin/main
	" || fail "$NAME" "the clone into $dir failed"
	expect_line "kept across restarts" "the clone into $dir lacks the landed file"
	expect_line "$LANDED" "main in $dir is not the landed commit $LANDED"
}

# The server and its Postgres, from the shipped compose file. --wait holds
# until Postgres answers its health check and the server's container runs.
compose up -d --wait postgres >/dev/null
compose up -d gitstack >/dev/null
NAME=$(compose ps -q gitstack)

# 1. Health.
wait_healthy "$NAME"
echo "OK: /api/v1/health is healthy and the server ready"

# 2. Unprivileged server process.
assert_nonroot "$NAME"

# An admin account for the git steps and the admin API (dev login only).
TOKEN=$(docker exec -u gitstack "$NAME" gitstack-server dev mint-device-token --handle smoke --name smoke --admin) || true
[[ -n "$TOKEN" ]] || fail "$NAME" "minting a device token printed nothing"

# 3. The storage core, its folder linked at the first start.
logged "$NAME" "storage core on" || fail "$NAME" "no 'storage core on' line in the log"
logged "$NAME" "linked the new object folder to this database" ||
	fail "$NAME" "the first start did not link the new object folder"
assert_core_linked
echo "OK: the server runs the storage core, its object folder linked to the database"

# 4. Push, review, land, clone.
in_container '
	gs repo create app --seed --clone >/dev/null
	cd app
	gs switch -c add-readme >/dev/null
	echo "kept across restarts" > README.md
	gs add README.md >/dev/null
	gs commit -m "add a readme" --review -t "smoke: add a readme" >/dev/null
	gs submit --stack >/dev/null
	gs clone smoke/app ../first-clone >/dev/null
	git -C ../first-clone rev-parse refs/remotes/origin/main
' || fail "$NAME" "push, review, land or clone failed"
LANDED=$(tail -1 "$OUT")
assert_landed_repo landed
echo "OK: push, review, land and clone (main at $LANDED)"

# 5. The repo is in the object folder (/data/objects/files/repos/<id>/),
# written by the unprivileged server, and /data holds nothing else: the
# repo root's name space, the holder id and the instance lock are in the
# scratch folder.
docker exec "$NAME" sh -c '
	n=0
	for f in $(find /data/objects/files/repos -type f); do
		[ "$(stat -c %u "$f")" = 0 ] && { echo "root-owned: $f"; exit 1; }
		n=$((n + 1))
	done
	[ "$n" -gt 0 ]
' >"$OUT" 2>&1 || fail "$NAME" "no files of the server's user under /data/objects/files/repos"
[[ "$(docker exec "$NAME" ls -A /data)" == "objects" ]] ||
	fail "$NAME" "/data holds more than the object folder: $(docker exec "$NAME" ls -A /data | tr '\n' ' ')"
docker exec "$NAME" test -s /tmp/gitstack-storage/core/holder ||
	fail "$NAME" "no lease holder id in the scratch folder"
docker exec "$NAME" test -f /tmp/gitstack-storage/core/gitstack-server.lock ||
	fail "$NAME" "no instance lock in the scratch folder"
if docker exec "$NAME" sh -c 'ls -d /tmp/gitstack-storage/core/repos/@id/*/*.git' >/dev/null 2>&1; then
	fail "$NAME" "a repo folder under the repo root: a repo was written outside the storage core's caches"
fi
echo "OK: the repo is stored in the object folder by the unprivileged server"

# 6. Recreate the server's container: its caches under /tmp go with it, so
# every read refills from Postgres and the object folder.
compose up -d --force-recreate --no-deps gitstack >/dev/null
NAME=$(compose ps -q gitstack)
wait_healthy "$NAME"
assert_core_linked
assert_landed_repo after-recreate
in_container '
	cd after-recreate
	gs switch -c after-recreate >/dev/null
	echo again >> README.md
	gs add README.md >/dev/null
	gs commit -m "a push after the restart" >/dev/null
	gs push >/dev/null
	gs repo cat smoke/app after-recreate:README.md
' || fail "$NAME" "the push after the restart failed"
expect_line "again" "the push after the restart is not on the server"
echo "OK: a recreated container serves the landed repo from the truth and takes a push"

# 7. Back up as the guide says, lose both volumes, restore as it says.
compose exec -T postgres pg_dump -U gitstack gitstack >"$WORK/gitstack.sql"
compose exec -T gitstack tar -C /data --exclude=./objects/tmp -cf - . >"$WORK/gitstack-data.tar"
compose down -v >/dev/null 2>&1
compose up -d --wait postgres >/dev/null
compose exec -T postgres psql -q -v ON_ERROR_STOP=1 -U gitstack gitstack <"$WORK/gitstack.sql" >"$OUT" 2>&1 ||
	fail "$(compose ps -q postgres)" "loading the dump failed"
compose run --rm -T --no-deps --entrypoint tar gitstack -C /data -xf - <"$WORK/gitstack-data.tar" >"$OUT" 2>&1 ||
	fail "$(compose ps -q postgres)" "putting /data back failed"
if compose run --rm --no-deps --entrypoint gitstack-server gitstack storage bind >"$OUT" 2>&1; then
	fail "$(compose ps -q postgres)" "storage bind linked the restored database without an adopt"
fi
ADOPT=$(grep -o -- '--adopt [0-9a-f]*' "$OUT" | head -1 | cut -d' ' -f2) || true
[[ -n "$ADOPT" ]] || fail "$(compose ps -q postgres)" "storage bind's refusal names no id to adopt"
compose run --rm --no-deps --entrypoint gitstack-server gitstack storage bind --adopt "$ADOPT" >"$OUT" 2>&1 ||
	fail "$(compose ps -q postgres)" "storage bind --adopt failed"
compose up -d gitstack >/dev/null
NAME=$(compose ps -q gitstack)
wait_healthy "$NAME"
assert_core_linked
assert_landed_repo after-restore
in_container 'cd after-restore && gs review list --all' || fail "$NAME" "the review list after the restore failed"
grep -qF "smoke: add a readme" "$OUT" || fail "$NAME" "the landed review is not in the restored database"
echo "OK: the backup restores into new volumes, the folder adopted by the restored database"

# 8. Graceful shutdown: SIGTERM (via tini) must produce exit code 0.
docker stop -t 20 "$NAME" >/dev/null
exit_code=$(docker inspect -f '{{.State.ExitCode}}' "$NAME")
[[ "$exit_code" == "0" ]] || fail "$NAME" "container exited $exit_code on SIGTERM (expected 0)"
echo "OK: graceful shutdown (exit 0)"

# 9. Root-owned volume self-heal: simulate a persistent volume whose contents
# were written by root (host binds, deploys that predate the non-root image),
# with what older builds kept on /data: the repo root, the SQLite file, the
# holder id and the instance lock. The entrypoint must repair ownership, and
# the server must come up healthy, still unprivileged, on the storage core,
# under a holder id of its own (the old file is no longer read).
NET=$(docker inspect -f '{{range $k, $v := .NetworkSettings.Networks}}{{$k}}{{end}}' "$(compose ps -q postgres)")
compose exec -T postgres psql -U gitstack -d gitstack -qc "CREATE DATABASE smoke_vol" >/dev/null
docker volume create "$VOLUME" >/dev/null
docker run --rm --user 0 --entrypoint /bin/sh -v "$VOLUME:/data" "$IMAGE" -c \
	'chown root:root /data && chmod 755 /data && mkdir -p /data/repos /data/objects/files /data/storage-shadow &&
	 echo old-host-0123456789abcdef >/data/storage-shadow/holder && : >/data/gitstack-server.lock && : >/data/gitstack.db &&
	 chown -R root:root /data' \
	>/dev/null
docker run -d --name "$VOL_NAME" --network "$NET" \
	-e GITSTACK_SECRET_KEY=docker-smoke-secret \
	-e GITSTACK_DEV_AUTH=true \
	-e GITSTACK_LISTEN=127.0.0.1:8080 \
	-e GITSTACK_DATABASE_URL="postgres://gitstack:gitstack@postgres:5432/smoke_vol?sslmode=disable" \
	-e GITSTACK_OBJSTORE=file:///data/objects \
	-v "$VOLUME:/data" \
	"$IMAGE" >/dev/null
wait_healthy "$VOL_NAME"
logged "$VOL_NAME" "storage core on" || fail "$VOL_NAME" "no 'storage core on' line in the log"
if logged "$VOL_NAME" "old-host-0123456789abcdef"; then
	fail "$VOL_NAME" "the server took the old /data/storage-shadow/holder as its holder id"
fi
echo "OK: root-owned /data volume repaired; server healthy on the storage core"
assert_nonroot "$VOL_NAME"

echo "=== OK: docker smoke test passed ==="
