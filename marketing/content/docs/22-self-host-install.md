---
title: Install on a server
description: Run GitStack on a Linux machine or VM with Docker Compose, with its settings in an .env file, a pinned image, and a check that it came up.
section: self-host
slug: self-host-install
date: 2026-11-15
tags: [self-hosting, install, docker]
draft: true
---

# Install on a server

This page is for putting GitStack on a Linux machine that other people
reach. You end with the server and its Postgres running as two Compose
services, answering on `127.0.0.1:8080`, ready for the HTTPS proxy that
[HTTPS and proxies](/docs/self-host-https) puts in front of it.

## What you need

- A Linux machine or VM on amd64 or arm64, since the image is built for
  both.
- Docker Engine with the Compose plugin, 2.24 or newer
  (`docker compose version` prints its version), which reads the
  `env_file` form the Compose file uses.
- A DNS name for the server, such as `git.example.com`, with an `A` or
  `AAAA` record pointing at the machine. Passkeys are bound to this name and
  a passkey cannot sign in on an IP address, so pick the name you will keep.
- Port 443 open to the people who use it, for the proxy that terminates
  TLS, and port 80 if the proxy gets its certificates over HTTP. Port 8080
  stays closed.

## Get compose.yaml

Each release attaches a `compose.yaml` that runs that release's image,
`ghcr.io/alethi-dev/gitstack:X.Y.Z`. Download the one for the release you
install:

```sh
sudo mkdir -p /opt/gitstack
sudo chown "$USER" /opt/gitstack
cd /opt/gitstack
curl -fsSLO https://github.com/alethi-dev/gitstack-releases/releases/download/v{{release}}/compose.yaml
```

That is the newest release; to install another, put its version in place
of `{{release}}`. The releases are listed at
[github.com/alethi-dev/gitstack-releases](https://github.com/alethi-dev/gitstack-releases/releases),
and `https://github.com/alethi-dev/gitstack-releases/releases/latest/download/compose.yaml`
is always the newest one's file. The release's signed checksums list
`compose.yaml`, so you can check it as
[Verify a release](/docs/self-host-upgrades#verify-a-release) shows.

The file runs the server image and `postgres:17`, with two named volumes:
`postgres-data` for the database and `gitstack-data`, mounted at `/data`,
for the folder of git packs. Postgres has no published port, so only the
server reaches it, over the Compose network.

## Set the variables

Compose reads an `.env` file in the same directory as `compose.yaml`,
fills the file's `${...}` references from it, and passes every line of it
to the server. Keep the server's settings there, readable only by you,
because it holds the secret key:

```sh
cd /opt/gitstack
umask 077
cat > .env <<EOF
GITSTACK_PUBLIC_URL=https://git.example.com
GITSTACK_SECRET_KEY=$(openssl rand -base64 32)
EOF
chmod 600 .env
```

Copy `GITSTACK_SECRET_KEY` somewhere safe now, beside where your backups
will go, since the server never prints it.

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `GITSTACK_PUBLIC_URL` | yes | none | The address people and `gs` reach the server at. |
| `GITSTACK_SECRET_KEY` | yes | none | The key that seals what the server stores. |
| `GITSTACK_IMAGE` | no | the release's, `ghcr.io/alethi-dev/gitstack:{{release}}` | The server image to run. |
| `GITSTACK_BIND` | no | `127.0.0.1:8080` | The host address and port Compose publishes the server on. |
| `GITSTACK_SETUP_TOKEN` | no | empty | A setup token of your choosing, in place of the one the server makes. At least 32 characters: `openssl rand -hex 32`. |

`docker compose up` refuses to start while either required variable is
unset, and names the one that is missing.

### GITSTACK_PUBLIC_URL

The scheme, host and port, if any, that browsers and `gs` use, with no
trailing path. Invite links, the `gs login` handshake, passkeys and the
GitHub App's webhook and callback URLs are all built from it, and passkeys
need it on `https`, so put HTTPS in front of the server before anyone
claims it ([Before you claim it](/docs/self-host-sign-in#before-you-claim-it)).

### GITSTACK_SECRET_KEY

It seals the secrets the server stores, such as a connected GitHub App's
keys and the GitHub tokens of people who link GitHub. Make it once and keep
it, because a server started with another key cannot open them and stays
unavailable until it gets the original back
([The secret key](/docs/self-host-backups#the-secret-key)).

### GITSTACK_IMAGE

The release's `compose.yaml` names that release's image, so the server
stays on it until you replace the file with a newer release's copy
([Upgrades](/docs/self-host-upgrades)). Leave the variable unset unless
you run an image you built ([Build from source](/docs/self-host-from-source))
or pin one by its digest
([Verify a release](/docs/self-host-upgrades#verify-a-release)), since a
value here wins over the file's. Avoid `:latest`, which each release moves
to itself, so a server on it changes version whenever someone runs
`docker compose pull`, whether or not you backed up first.

### GITSTACK_BIND

Compose publishes the container's port 8080 on this host address. The
default, `127.0.0.1:8080`, accepts connections only from the machine
itself, which is where a proxy such as Caddy or Tailscale runs.

Set it to `0.0.0.0:8080` only when the proxy runs on another machine, and
then firewall the port so only the proxy reaches it, since the server
trusts forwarding headers from any private address
([Trusted proxies](/docs/self-host-https#trusted-proxies)). Docker writes
its own firewall rules for published ports, which skip host firewalls like
`ufw`, so test the port from another machine.

## Other settings

Every line of `.env` reaches the server, so any other setting, such as an
email provider or a storage cache budget, goes there too:

```sh
GITSTACK_STORAGE_CACHE_BUDGET=20GiB
```

Run `docker compose up -d` after a change, and Compose recreates the
server with it. [Server configuration](/docs/self-host-configuration)
lists every variable.

Two variables are fixed in `compose.yaml` and win over `.env`:
`GITSTACK_DATABASE_URL` and `GITSTACK_OBJSTORE`, which describe the
Compose file's own Postgres and volume. To change them, or anything else
about the services such as ports and volumes, write a
`compose.override.yaml` next to `compose.yaml`, which Compose merges in
on every command. Your changes then survive replacing `compose.yaml` with
a newer release's copy ([Use your own Postgres](#use-your-own-postgres)
has an example).

To check the settings without starting anything, run the server's
`check-config` in a throwaway container. It reads the environment as the
server would and exits non-zero when the server would not start:

```sh
docker compose run --rm --no-deps --entrypoint gitstack-server gitstack check-config
```

## Use your own Postgres

The Compose file runs Postgres beside the server. To keep the data in a
Postgres you already run, or a managed one, give the server a database of
its own on it:

- **A role that owns the database.** The server migrates its tables at
  every start, so its role creates and changes tables in that database.
  It creates no extensions, so it needs no superuser.
- **About 30 connections.** The server keeps two pools of up to 10
  connections for its app tables, one pool each for review data and for
  branches and tags (up to 4 connections each, or one per CPU on a
  machine with more), and one connection held open for change notices.
  Postgres allows 100 by default.
- **A direct connection, or a pooler in session mode.** The notice
  connection runs `LISTEN`, and each migration holds a session lock, so a
  pooler in transaction mode breaks both.
- **A database close to the server.** Each new connection has 2 seconds to
  open, a statement outside a transaction has 2 seconds, and a
  transaction has 5, so a slow link to the database fails requests.

CI tests the server against Postgres 17, the version the Compose file runs.

`GITSTACK_DATABASE_URL` goes to the Postgres driver as written, and its
`sslmode` decides whether the connection uses TLS. Without one, the driver
tries TLS and falls back to an unencrypted connection. Over a network you
do not control, set `sslmode=verify-full` with `sslrootcert` naming the
provider's CA certificate inside the container, or at least
`sslmode=require`, which encrypts but does not check the server's
certificate.

Put the URL in `.env`:

```sh
GITSTACK_DATABASE_URL=postgres://gitstack:PASSWORD@db.example.com:5432/gitstack?sslmode=require
```

Then, in `compose.override.yaml`, pass it to the server in place of the
bundled one and turn the bundled service off:

```yaml
services:
  gitstack:
    environment:
      GITSTACK_DATABASE_URL: ${GITSTACK_DATABASE_URL}
    depends_on: !reset {}
  postgres:
    profiles: [bundled-postgres]
```

`!reset {}` drops the server's wait for the bundled Postgres, and a
service with a profile starts only when you ask for that profile, so
`docker compose up -d` starts only the server, and
`docker compose config --services` lists `gitstack` alone.

The `pg_dump` and `psql` steps in [Backups and restore](/docs/self-host-backups)
run in the bundled service; with your own Postgres, run them against your
database instead.

## Start it

```sh
docker compose pull
docker compose up -d
```

Compose starts Postgres, waits for it to pass its health check, then starts
the server.

## What the first start does

The container starts as root, gives `/data` to the `gitstack` user (uid
10001), and runs the server as that user. The server migrates the new
database, links the empty objects folder to it
([A folder](/docs/self-host-storage#a-folder)), logs `app database ready`,
and starts listening. If a boot step fails, it listens anyway and answers
every request but the health check with a 503 until the step succeeds.

With no users yet, it prints the setup token you claim it with
([Claim the server and sign in](/docs/self-host-sign-in#claim-the-server)).

## Check that it is up

```sh
docker compose ps
curl -s http://127.0.0.1:8080/api/v1/health
```

The health check needs no sign-in and reports `"ready":true` under `app`
once the server serves.
[Health and readiness](/docs/self-host-operations#health-and-readiness)
lists its fields. If the server does not come up, read its log:

```sh
docker compose logs --tail 100 gitstack
```

## Sizing

The server keeps data on three disks, and each grows differently:

- **The `postgres-data` volume** holds accounts, reviews, settings, and
  every repo's branches and tags.
- **The `gitstack-data` volume** holds the git packs of every repo under
  `/data/objects`. It grows with every push and the server deletes nothing
  from it by default, so give it room for the history you expect to keep.
  Below 512 MiB free the server refuses writes and keeps serving reads.
- **The container's own disk**, where Docker keeps its containers, holds a
  working copy of each repo the server has used, which may take half of
  that disk by default.

[Storage](/docs/self-host-storage) covers each of them, their settings and
how to check them.

## Run it as a service

Both services in the Compose file have `restart: unless-stopped`, so Docker
restarts them after a crash or a reboot. Make sure Docker itself starts at
boot:

```sh
sudo systemctl enable --now docker
```

When told to stop, the server takes no new git requests and lets the
pushes and clones already running finish, and `compose.yaml` gives it the
time to ([gitstack-server serve](/docs/self-host-commands#gitstack-server-serve)).

## Next

Put HTTPS in front of the server ([HTTPS and proxies](/docs/self-host-https)),
then open `/setup` and claim it
([Claim the server and sign in](/docs/self-host-sign-in)).
