---
title: Upgrades
description: Move a GitStack server to a new release, roll it back by restoring a backup, keep gs and the server on versions that work together, and verify the image you run.
section: self-host
slug: self-host-upgrades
date: 2026-11-15
tags: [self-hosting, upgrades, releases]
---

# Upgrades

This page is for moving a running server to a new release. Each GitStack
release has one version, such as `{{release}}`, shared by the server image and
the `gs` CLI. Upgrade by replacing `compose.yaml` with the new release's
copy, which runs the new image, after taking a backup, because the server
migrates its database on start and a migrated database does not go back.

## Versions and image tags

Every release publishes the server image for amd64 and arm64 as
`ghcr.io/alethi-dev/gitstack:X.Y.Z` and moves `:latest` to it. There are
no `X.Y` or `X` tags. The release's binaries, checksums and signatures are
on [github.com/alethi-dev/gitstack-releases](https://github.com/alethi-dev/gitstack-releases/releases),
and what changed is in the [changelog](https://gitstack.sh/changelog).

A release image reports its version in the `version` field of
`/api/v1/health`, in the `X-GS-Server-Version` header of every API
response, and as **build** under Server internals on Admin's overview:

```sh
curl -s https://git.example.com/api/v1/health
```

An image you build yourself without a version reports `dev`
([Build from source](/docs/self-host-from-source)).

The server reads the list of releases from
`alethi-dev/gitstack-releases` once an hour. When a newer release is out,
every admin page says `GitStack X.Y.Z is available. This server runs
A.B.C.` with a link to what is new. To make no calls to GitHub, set
`GITSTACK_UPDATE_CHECK_DISABLE=true`, and `gs` then hears of no newer
release from the server either.

## Upgrade

1. Read the changelog entries between your version and the new one.
2. Take a backup set: the database, `/data`, and the secret key you
   already keep ([Backups and restore](/docs/self-host-backups)). It is
   the only way back once the new release has migrated the database.
3. Fetch the new release's `compose.yaml`, here for release {{release}},
   and compare it with yours. It names the new image, and any change to
   its settings comes with it. Your own settings stay in `.env` and
   `compose.override.yaml`:

   ```sh
   cd /opt/gitstack
   curl -fsSL -o compose.yaml.new https://github.com/alethi-dev/gitstack-releases/releases/download/v{{release}}/compose.yaml
   diff compose.yaml compose.yaml.new
   mv compose.yaml.new compose.yaml
   ```

   [Verify a release](#verify-a-release) checks the file against the
   release's signed checksums.

4. If `.env` sets `GITSTACK_IMAGE`, remove that line, since it wins over
   the image `compose.yaml` names. Keep it only for an image you built or
   pinned by digest, and change it to the new one.

5. Pull the image and recreate the server:

   ```sh
   docker compose pull gitstack
   docker compose up -d
   ```

   Compose waits for the old server's running pushes to finish before it
   starts the new one
   ([gitstack-server serve](/docs/self-host-commands#gitstack-server-serve)).

6. Watch the log, where `app database ready` means the migrations ran
   and the server is serving:

   ```sh
   docker compose logs -f gitstack
   curl -s http://127.0.0.1:8080/api/v1/health
   ```

You can skip releases, because the server applies every migration it has
not run yet, in order, on its first start.

A server from an earlier build may have more on `/data` than the
`objects` folder: `repos/`, `gitstack.db`, `feedback-assets/`,
`storage-shadow/` and `gitstack-server.lock`. The server no longer reads
them, and they can go once you have a backup set. The name the server
holds repo leases under is now kept in the scratch folder, so the first
start after such an upgrade holds them under a new one. A repo whose push
was cut off when the old container stopped waits up to 30 seconds, until
the old lease runs out, before it takes a write.

Then upgrade `gs` on each machine that talks to the server
([gs and the server](#gs-and-the-server)).

## Migrations go forward only

The server migrates its database on every start and never undoes a
migration. The database holds three sets of tables, each with migrations
of its own: the app database (accounts, settings and the rest of the
app), the review data, and the ref store (every repo's branches and tags).
Starting the previous image after an upgrade puts an older server on
schemas newer than it knows, and it refuses each of them with the same
error, naming the set:

```
the ref store's schema is at version <N>, newer than this server's <M>: a newer GitStack ran on it. Run that release or newer, or restore the backup taken before upgrading
```

`<N>` is the database's schema version and `<M>` the newest one the
running image knows. The server migrates nothing in a set it refuses, and
each set's refusal has its own effect:

- **The ref store** stops the server as it starts, with the error after
  `storage core: the ref tables:`.
- **The app database** leaves the server answering its health check, with
  `"ready":false` and `"waiting_on":"database"`, and every other request
  with a 503. It logs `app database not ready; retrying` with the error
  each time it tries again.
- **The review data** is refused on every repo, and the log says
  `review data: refused on every repo` with the error.

Running the newer release again, or restoring the backup from before the
upgrade, gets it serving.

## Roll back

To go back to the previous release, restore the backup set you took
before upgrading, then run the previous image:

1. Put back the previous release's `compose.yaml`, which names its image
   (and `GITSTACK_IMAGE` in `.env`, if you set one).
2. Restore the database and `/data` from the pre-upgrade backup, with the
   same `GITSTACK_SECRET_KEY`
   ([Backups and restore](/docs/self-host-backups)).
3. Start it with `docker compose up -d`.

Everything written after the backup is gone, including pushes, reviews,
comments and accounts.

A repo whose history was
[rewritten](/docs/removing-content-from-history) after the backup stays offline
when only the database goes back, so that the removed content does not return.
`gsadmin rewrite recover <ns>/<name>` applies the rewrite again and brings the
repo back. A release from before 0.25.0 cannot serve a rewritten repo at all.

## gs and the server

The server and `gs` each hold the other to a minimum version, built into
the release:

- **The server's minimum `gs`.** An older `gs` gets HTTP 426 with the
  code `client_upgrade_required`, the minimum in the `min` field, and the
  message `this server needs gs <minimum> or newer; upgrade gs`. The
  person running it upgrades with `gs update`.

- **`gs`'s minimum server.** A `gs` newer than the server supports stops
  before it changes anything, with the code `server_upgrade_required`:

  ```
  the server at https://git.example.com runs GitStack <version>, and this gs (<version>) needs a server running <minimum> or newer. Ask the server's admin to upgrade it
  ```

  `gs` checks the server's version again before it refuses, so it works
  as soon as the server is upgraded.

Each release sets both minimums no higher than the previous minor release,
`X.(Y-1).0` for release `X.Y.Z`, so `gs` X.Y works with a server on X.Y or
X.(Y-1), and a server on X.Y serves `gs` X.(Y-1). Upgrade the server
first, then `gs`, since a server keeps serving the `gs` one minor release
behind it. `gs update` installs the newest release the active
profile's server supports, and says so when a newer one needs a newer
server. Plain git (clone, fetch, push) is never held to a version.

To require a newer `gs` than the release does, set
`GITSTACK_MIN_CLIENT_VERSION` to a version. The server holds `gs` to the
higher of it and its built-in minimum, and ignores a lower value with a
warning in its log.

## Verify a release

The release workflow signs the server image with cosign, keyless, as the
`release` workflow of the `alethi-dev/gitstack` repository running on
`main`. Check a tag before you run it:

```sh
cosign verify ghcr.io/alethi-dev/gitstack:{{release}} \
  --certificate-identity https://github.com/alethi-dev/gitstack/.github/workflows/release.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

Each release also lists its image's digest in
`gitstack_X.Y.Z_compat.json`, beside the minimum server and `gs` versions,
and covers that file and the release's `compose.yaml` with its checksums,
which carry a minisign signature. In an empty folder, download them and
check both files:

```sh
v={{release}}
base=https://github.com/alethi-dev/gitstack-releases/releases/download/v$v
curl -fsSLO "$base/gitstack_${v}_checksums.txt"
curl -fsSLO "$base/gitstack_${v}_checksums.txt.minisig"
curl -fsSLO "$base/gitstack_${v}_compat.json"
curl -fsSLO "$base/compose.yaml"
minisign -V -P RWSWpU2cUXaJ85zkLLOefNq8y6JTDRaOFLr27NowhustDDhBd3fei/VE -m "gitstack_${v}_checksums.txt"
sha256sum --ignore-missing -c "gitstack_${v}_checksums.txt"
cat "gitstack_${v}_compat.json"
```

A `compose.yaml` that passes is the one to put in place. To also pin the
image by the digest you verified, set it in `.env`, with the
`image_digest` value, which starts with `sha256:`:

```sh
GITSTACK_IMAGE=ghcr.io/alethi-dev/gitstack@<image_digest>
```

The key above is the release signing key. If it changes, releases carry a
new `keys.json` listing the new key, signed by the GitStack root key.
`gs update` checks the same signature before it installs a `gs`.
