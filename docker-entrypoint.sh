#!/bin/sh
set -eu

# Mounted volumes arrive owned by whoever wrote them — root on plain
# docker/podman binds and platform volumes, and any data created by deploys
# that predate the non-root image — and the mount shadows the image's
# build-time chown. /data is where the shipped compose file mounts its
# object folder. When the container starts as root (the image default),
# repair ownership of the runtime-writable surfaces, then drop privileges
# for good; the server itself never runs as root. When the runtime already
# started us non-root (e.g. k8s runAsUser + fsGroup), ownership is the
# runtime's job — exec straight through.
if [ "$(id -u)" = "0" ]; then
	# chown -h so a symlink planted under /data by a compromised (uid 10001)
	# server can never redirect the repair onto a root-owned file like this
	# entrypoint — that would hand container root back across two restarts.
	find /data /var/lib/gitstack ! -user gitstack -exec chown -h gitstack:gitstack {} +
	exec setpriv --reuid gitstack --regid gitstack --init-groups \
		--bounding-set -all gitstack-server "$@"
fi
exec gitstack-server "$@"
