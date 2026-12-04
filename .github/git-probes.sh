#!/usr/bin/env bash
# Runs the git behavior probes (internal/gitbehavior) on exactly production's
# git: the Dockerfile's runtime-base stage, which installs the pinned git
# package (ARG GIT_VERSION) and is what the runtime image builds on. The
# probes are compiled here, on the host, and run in that image with
# GITSTACK_GITBEHAVIOR_REQUIRED=1, so a probe fails instead of skipping if
# the git there is not the pinned one. CI's git-probes job runs this; so can
# anyone with Docker and Go, from any directory:
#
#   .github/git-probes.sh           run the probes
#   .github/git-probes.sh --newer   fail if Debian has a newer git than the
#                                   pin, or no longer has the pinned one
#
# --newer is the daily scheduled check (docs/operations/git-upgrade.md).
#
# The binary and the Dockerfile (TestProductionGitIsPinned reads it) go into
# the container over stdin rather than a bind mount, so this works with any
# Docker daemon, local or remote.
set -euo pipefail

mode=probes
case "${1:-}" in
"") ;;
--newer) mode=newer ;;
*)
	echo "usage: $0 [--newer]" >&2
	exit 2
	;;
esac

cd "$(dirname "$0")/.."

arch=$(docker version --format '{{.Server.Arch}}')
image="gitstack-git-probes:$$"
work=$(mktemp -d)
trap 'rm -rf "$work"; docker image rm "$image" >/dev/null 2>&1 || true' EXIT

# --load: on a remote builder (some hosted CI runners use one) the
# image stays in the builder's cache unless it is loaded into the local
# image store, where docker run looks for it.
docker build --load --progress=plain --platform "linux/$arch" --target runtime-base -t "$image" .

if [ "$mode" = newer ]; then
	docker run --rm --platform "linux/$arch" -e DEBIAN_FRONTEND=noninteractive "$image" sh -euc '
		pinned=$(dpkg-query -W -f="\${Version}" git)
		apt-get update -qq
		candidate=$(apt-cache policy git | sed -n "s/^ *Candidate: //p")
		echo "pinned git ${pinned}; Debian candidate ${candidate}"
		if ! apt-cache madison git | grep -qF "| ${pinned} |"; then
			echo "Debian no longer has git ${pinned}: image builds fail until the pin moves (docs/operations/git-upgrade.md)" >&2
			exit 1
		fi
		if dpkg --compare-versions "$candidate" gt "$pinned"; then
			echo "Debian has a newer git, ${candidate}: upgrade the pin (docs/operations/git-upgrade.md)" >&2
			exit 1
		fi
	'
	exit 0
fi

mkdir -p "$work/internal/gitbehavior"
cp Dockerfile "$work/Dockerfile"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
	go test -c -o "$work/internal/gitbehavior/gitbehavior.test" ./internal/gitbehavior

echo "running the probes in the runtime-base stage (linux/${arch})"
tar -C "$work" -cf - Dockerfile internal/gitbehavior/gitbehavior.test |
	docker run --rm -i --platform "linux/$arch" \
		-e DEBIAN_FRONTEND=noninteractive \
		-e GITSTACK_GITBEHAVIOR_REQUIRED=1 \
		"$image" sh -euc '
			mkdir /src && tar -C /src -xf -
			git version
			dpkg-query -W git
			cd /src/internal/gitbehavior
			./gitbehavior.test -test.v -test.count=1
		'
