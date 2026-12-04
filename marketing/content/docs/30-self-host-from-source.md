---
title: Build from source
description: Build gitstack-server, gsadmin and gs from the source, build the server image yourself, and run the server binary against your own Postgres without Docker.
section: self-host
slug: self-host-from-source
date: 2026-11-15
tags: [self-hosting, build]
draft: true
---

# Build from source

This page is for building the binaries and the image yourself, or running
the server on a Linux machine without Docker. The release image and the
`gs` downloads are built from the public repository. To send a change
upstream instead, follow
[CONTRIBUTING.md](https://github.com/alethi-dev/gitstack/blob/main/CONTRIBUTING.md).

## Get the source

```sh
git clone https://github.com/alethi-dev/gitstack.git
cd gitstack
git checkout v{{release}}
```

Every release is tagged `v<version>`. Check out the tag of the release you
want to run, since `main` moves between releases.

To build, you need:

- Go, at the version on the `toolchain` line of `go.mod`. A Go of 1.21 or
  later downloads that version by itself when it is older.
- [Bun](https://bun.sh), which builds the web console's scripts and styles.
  The image builds with Bun 1.3.6.
- git.

## Build the binaries

```sh
go tool templ generate
(cd ui && bun install --frozen-lockfile && bun run build)
CGO_ENABLED=0 go build -trimpath -o bin/ ./cmd/gitstack-server ./cmd/gsadmin ./cmd/gs
```

That leaves three binaries in `bin/`:

| Binary | What it is |
| --- | --- |
| `gitstack-server` | The server. `gitstack-server serve` runs it. |
| `gsadmin` | The operator CLI, for reading a server's state as an admin. |
| `gs` | The CLI people push and review with. |

The UI build writes the console's JavaScript and CSS under `ui/static`, and
`go build` embeds them in `gitstack-server`, so run it first and again after
every change to `ui/`. `templ generate` writes the Go code for the page
templates. The repository carries that code already, and running it keeps
it in step with the templates you build.

The binaries need no C toolchain (`CGO_ENABLED=0`), so you can build for
another machine by setting `GOOS` and `GOARCH`, such as
`GOOS=linux GOARCH=arm64`.

A binary built this way reports its version as `dev`. The server and `gs`
let a `dev` build past their version checks, and a `dev` gs leaves the
installed agent skill alone. To stamp a release version, as the release
build does, add it to the link flags. A stamped `gs` acts as that release
does, so it also refreshes an installed skill older than its own on its
next run:

```sh
CGO_ENABLED=0 go build -trimpath \
  -ldflags "-s -w -X github.com/alethi-dev/gitstack/internal/buildinfo.Version={{release}}" \
  -o bin/ ./cmd/gitstack-server ./cmd/gsadmin ./cmd/gs
```

## Build the image

The `Dockerfile` at the root of the repository builds the same image the
release publishes, including the UI build, so you need only Docker:

```sh
docker build -t gitstack:local .
```

To stamp the release version and commit into the binaries, pass them as
build arguments:

```sh
docker build -t gitstack:local \
  --build-arg GITSTACK_VERSION={{release}} \
  --build-arg GITSTACK_COMMIT="$(git rev-parse HEAD)" .
```

The compose file reads its image from `GITSTACK_IMAGE`, so to run your
build, add this line to the `.env` beside `compose.yaml` and run
`docker compose up -d`:

```sh
GITSTACK_IMAGE=gitstack:local
```

The image installs one exact git package (`ARG GIT_VERSION` at the top of the
`Dockerfile`), since the storage layer depends on what git's
`reference-transaction` hook reports, and that changes between git
releases. Keep that line as it is unless you mean to change git.

## Run the server without Docker

The server binary runs on a Linux machine beside a Postgres you manage. On
macOS, run the image instead. The server needs:

- git on its `PATH` (the image runs git 2.39.5, so run a 2.39 release where
  your distribution offers one, for the reason above),
- a Postgres database it owns,
- a user to run as, with a home directory for git's own state,
- a folder for the object store, and a scratch folder for its repo caches,
  its lock file and the name it holds repo leases under
  (`GITSTACK_STORAGE_SCRATCH`, `/tmp/gitstack-storage` when unset).

Create the database and its owner with Postgres's own tools:

```sh
sudo -u postgres createuser --pwprompt gitstack
sudo -u postgres createdb --owner gitstack gitstack
```

Then create the user, its folders and the binary:

```sh
sudo useradd --system --home-dir /var/lib/gitstack --create-home --shell /usr/sbin/nologin gitstack
sudo install -d -o gitstack -g gitstack -m 700 /var/lib/gitstack/objects
sudo install -m 755 bin/gitstack-server /usr/local/bin/gitstack-server
```

Write the settings to an env file. The server reads the file named by
`GITSTACK_ENV_FILE`, or `.env` in the folder it starts in, and a variable
already set in its environment wins over the file:

```sh
sudo install -d -m 750 -g gitstack /etc/gitstack
sudo tee /etc/gitstack/gitstack.env >/dev/null <<EOF
GITSTACK_DATABASE_URL=postgres://gitstack:PASSWORD@localhost:5432/gitstack?sslmode=disable
GITSTACK_PUBLIC_URL=https://git.example.com
GITSTACK_SECRET_KEY=$(openssl rand -base64 32)
GITSTACK_LISTEN=127.0.0.1:8080
GITSTACK_TRUSTED_PROXIES=private
GITSTACK_OBJSTORE=file:///var/lib/gitstack/objects
EOF
sudo chown root:gitstack /etc/gitstack/gitstack.env
sudo chmod 640 /etc/gitstack/gitstack.env
```

Put the password you gave `createuser` in place of `PASSWORD`, with any
`@`, `:` or `/` in it percent-encoded, since it sits inside a URL.

| Variable | Why it is set |
| --- | --- |
| `GITSTACK_DATABASE_URL` | The Postgres the server keeps its tables, branches and tags in. |
| `GITSTACK_PUBLIC_URL` | The address people and `gs` reach the server at. Passkeys are bound to it. |
| `GITSTACK_SECRET_KEY` | Seals the secrets the server stores. The server refuses to start without it. Keep it with your backups. |
| `GITSTACK_LISTEN` | The address the server listens on. Unset, it is `0.0.0.0:8080`. Here it takes connections from a proxy on the same machine only. |
| `GITSTACK_TRUSTED_PROXIES` | Whose forwarding headers the server believes. `private` covers a proxy on the same machine or network. |
| `GITSTACK_OBJSTORE` | Where repo files go: a `file:///` folder (an absolute path) or an `s3://` bucket. |

[HTTPS and proxies](/docs/self-host-https) covers the proxy in front, and
[Server configuration](/docs/self-host-configuration) lists every other
variable.

Check the settings before the first start. `check-config` reads them as
`serve` does and exits 0 when the server would start:

```sh
sudo -u gitstack GITSTACK_ENV_FILE=/etc/gitstack/gitstack.env gitstack-server check-config
```

It prints `ok: the server would start with these settings` and one line per
area it checked. `check-config` does not create folders, so a scratch
folder the server cannot write still passes it and stops `serve` with
`mkdir the storage core's folder: ...`.

### Run it as a service

This systemd unit starts the server at boot and restarts it if it exits:

```ini
# /etc/systemd/system/gitstack.service
[Unit]
Description=GitStack server
After=network-online.target postgresql.service
Wants=network-online.target

[Service]
User=gitstack
Group=gitstack
Environment=GITSTACK_ENV_FILE=/etc/gitstack/gitstack.env
ExecStart=/usr/local/bin/gitstack-server serve
Restart=on-failure

[Install]
WantedBy=multi-user.target
```

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now gitstack
journalctl -u gitstack | grep "setup token"
```

The server logs one JSON object per line, and the last command finds the
setup token you claim the server with
([Claim the server and sign in](/docs/self-host-sign-in)). systemd stops the
server with `SIGTERM`, which it answers by shutting down cleanly.

The server keeps its repo caches under the system's temporary folder, in
`/tmp/gitstack-storage`, and fills them again from Postgres and the object
store when they are gone, so after a reboot clears `/tmp` the server
refills each repo's cache the next time it reads the repo. Where `/tmp` is a RAM disk (`tmpfs`), set
`GITSTACK_STORAGE_SCRATCH` to a folder on a disk the `gitstack` user can
write, because the cache budget is half of the disk the caches are on
([Storage](/docs/self-host-storage)).

The database, the object store folder and `GITSTACK_SECRET_KEY` make one
backup set here as they do under compose, and
[Backups and restore](/docs/self-host-backups) covers taking and restoring
it.
