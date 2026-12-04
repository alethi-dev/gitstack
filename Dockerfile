# syntax=docker/dockerfile:1

# Production's git, pinned to one exact Debian bookworm package. The
# reference-transaction hook is the cloud storage commit point, and what the
# hook sees changes between git releases. internal/gitbehavior pins this
# release's behavior, CI runs those probes in the runtime-base stage below
# (.github/git-probes.sh), and TestProductionGitIsPinned fails if the probes
# and this line disagree. To upgrade, follow docs/operations/git-upgrade.md.
ARG GIT_VERSION=1:2.39.5-0+deb12u3

# The stages up to and including build run on the build machine's platform
# ($BUILDPLATFORM) whatever platform the image is for. Only the Go binaries
# leave them, cross-compiled for the target; the UI's JS and CSS are
# embedded in them and are the same on every platform. A multi-platform
# build (the release workflow's image job) so runs bun and the UI build
# once and the Go build once per platform, all natively, and only the
# runtime stages' RUN steps run under QEMU for the foreign platform. A
# build for the builder's own platform (Railway, a plain docker build)
# runs every stage on that platform, as before.
FROM --platform=$BUILDPLATFORM oven/bun:1.3.6-debian AS ui-deps

WORKDIR /src/ui

COPY ui/package.json ui/bun.lock ./
RUN bun install --frozen-lockfile

# The golang image sets GOTOOLCHAIN=local, so go.mod's toolchain line does not
# apply here: this tag IS the production Go version. Keep it equal to go.mod's
# toolchain directive.
FROM --platform=$BUILDPLATFORM golang:1.27.4-bookworm AS build

WORKDIR /src

RUN apt-get update \
	&& apt-get install -y --no-install-recommends jq make ca-certificates \
	&& rm -rf /var/lib/apt/lists/*

COPY --from=ui-deps /usr/local/bin/bun /usr/local/bin/bun

COPY go.mod go.sum ./
RUN go mod download

COPY . .
COPY --from=ui-deps /src/ui/node_modules ./ui/node_modules

# Before GOOS/GOARCH are set below: go tool builds templ for the build
# machine, where it has to run.
RUN go tool templ generate
RUN cd ui && bun run build
RUN touch ui/static/dist/.gitkeep
RUN ./ui/scripts/check-bundle-budgets.sh

# Railway passes a service variable as a build arg only when the Dockerfile
# declares it. With the commit known, the binaries are stamped with build
# metadata, YYYY.MM.DD.<sha7> (UTC build date plus short commit), so they
# report buildinfo.Release plus it, such as 0.10.1+2026.11.01.a1b2c3d: the
# X-GS-Server-Version header, the admin header, the help menu and PostHog
# all name the exact build. Without it (local docker build) the binaries
# keep buildinfo's "dev" defaults rather than a made-up ID. The image's gs
# gets the same stamp; released gs binaries are stamped by goreleaser.
ARG RAILWAY_GIT_COMMIT_SHA=""
# A release image (the release workflow's image job) is stamped with the
# release's version and commit instead: it reports the plain X.Y.Z.
ARG GITSTACK_VERSION=""
ARG GITSTACK_COMMIT=""
# The platform the binaries are for, set by BuildKit. Declared here, after
# the UI build, so every step above is the same for all platforms and a
# multi-platform build runs it once. They default to the build stage's own
# platform when unset. The binaries are CGO_ENABLED=0, so cross-compiling
# them gives the same binaries as building them on the target.
ARG TARGETOS
ARG TARGETARCH
RUN set -eu; \
	export GOOS="${TARGETOS:-$(go env GOOS)}" GOARCH="${TARGETARCH:-$(go env GOARCH)}"; \
	ldflags="-s -w"; \
	bi=github.com/alethi-dev/gitstack/internal/buildinfo; \
	if [ -n "$GITSTACK_VERSION" ]; then \
		ldflags="$ldflags -X $bi.Version=$GITSTACK_VERSION -X $bi.Commit=$GITSTACK_COMMIT -X $bi.Date=$(date -u +%Y-%m-%dT%H:%M:%SZ) -X $bi.BuiltBy=release"; \
	elif [ -n "$RAILWAY_GIT_COMMIT_SHA" ]; then \
		build="$(date -u +%Y.%m.%d).$(printf '%s' "$RAILWAY_GIT_COMMIT_SHA" | cut -c1-7)"; \
		ldflags="$ldflags -X $bi.Build=$build -X $bi.Commit=$RAILWAY_GIT_COMMIT_SHA -X $bi.Date=$(date -u +%Y-%m-%dT%H:%M:%SZ) -X $bi.BuiltBy=docker"; \
	fi; \
	CGO_ENABLED=0 go build -trimpath -ldflags="$ldflags" -o /out/gitstack-server ./cmd/gitstack-server; \
	CGO_ENABLED=0 go build -trimpath -ldflags="$ldflags" -o /out/gs ./cmd/gs

# The runtime image's OS and packages, production's git among them. A stage
# of its own so the git behavior probes run in exactly this image
# (docker build --target runtime-base, .github/git-probes.sh).
FROM debian:bookworm-slim AS runtime-base

ARG GIT_VERSION
RUN apt-get update \
	&& apt-get install -y --no-install-recommends ca-certificates curl "git=${GIT_VERSION}" openssh-client tini \
	&& rm -rf /var/lib/apt/lists/*

FROM runtime-base AS runtime

COPY --from=build /out/gitstack-server /usr/local/bin/gitstack-server
COPY --from=build /out/gs /usr/local/bin/gs
# The licenses: the server's (AGPL), gs's (Apache), which code is under
# which, and the third-party licenses both binaries and the UI carry.
COPY LICENSE LICENSE-APACHE LICENSING.md THIRD_PARTY_NOTICES.md /usr/share/doc/gitstack/

ENV HOME=/var/lib/gitstack
ENV GIT_TERMINAL_PROMPT=0

# The server runs as a dedicated unprivileged user (fixed UID/GID 10001) so a
# compromise of git parsing, hook handling, or the server itself never holds
# container root. The container INITIALIZES as root: volumes mounted at /data
# (the shipped compose file's object folder, host binds, data written by
# pre-non-root deploys) arrive root-owned and shadow the build-time chown
# below, so the entrypoint repairs ownership and then drops to gitstack via
# setpriv before exec'ing the server. Runtimes that start the container
# non-root themselves (k8s runAsUser + fsGroup) skip the repair and exec
# straight through.
#
# Writable surfaces at runtime:
#   /var/lib/gitstack ($HOME)  git/ssh client state
#   /data                      a folder store when GITSTACK_OBJSTORE names
#                              one there (compose.yaml: file:///data/objects);
#                              the server keeps nothing else on it
#   /tmp (sticky 1777)         the storage core's scratch folder
#                              (GITSTACK_STORAGE_SCRATCH default
#                              /tmp/gitstack-storage: repo caches, the lease
#                              holder id, the instance lock), the hook socket
#                              (GITSTACK_SOCKET default /tmp/gitstack.sock)
#                              and materialized signing keys
#                              (gitstack-signing-*.key)
RUN groupadd --gid 10001 gitstack \
	&& useradd --uid 10001 --gid gitstack \
		--home-dir /var/lib/gitstack --shell /usr/sbin/nologin gitstack \
	&& mkdir -p /var/lib/gitstack /data \
	&& chown gitstack:gitstack /var/lib/gitstack /data \
	&& chmod 700 /var/lib/gitstack /data

COPY --chmod=0755 docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh

EXPOSE 8080

# -s: on hosts that run their own PID 1 (Railway), tini registers as a
# subreaper so orphaned git subprocesses are reaped here, not left as zombies.
ENTRYPOINT ["tini", "-s", "--", "/usr/local/bin/docker-entrypoint.sh", "serve"]
