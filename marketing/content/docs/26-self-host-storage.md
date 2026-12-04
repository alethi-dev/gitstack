---
title: Storage
description: Where a self-hosted GitStack keeps its data, how to put repo files in a folder or an S3-compatible bucket, how big the cache disk gets, and how to check that storage is healthy.
section: self-host
slug: self-host-storage
date: 2026-11-15
tags: [self-hosting, storage, operations]
draft: true
---

# Storage

This page is for an operator choosing where repo files go and keeping an
eye on disk. A GitStack server keeps its data in three places, and only two
of them need a backup.

| Where | What it holds | If it is lost |
| --- | --- | --- |
| Postgres (`GITSTACK_DATABASE_URL`) | Accounts, sessions, devices, server settings, reviews and their comments, and every repo's branches and tags | Accounts, reviews, branches and tags are gone |
| The object store (`GITSTACK_OBJSTORE`) | The git files (packs) of every repo | The source code is gone |
| The cache disk | A working copy of each repo the server has opened lately | Nothing, since the server fills it again |

Postgres and the object store are one backup set, together with
`GITSTACK_SECRET_KEY`. [Backups and restore](/docs/self-host-backups) has
the steps.

This layout is the only one the server has.

## The object store

`GITSTACK_OBJSTORE` names the store with a URL in one of two schemes.

| Store | `GITSTACK_OBJSTORE` |
| --- | --- |
| A folder on the server's disk | `file:///data/objects` (any absolute path) |
| An S3-compatible bucket | `s3://<bucket>` or `s3://<bucket>/<prefix>/` |

Any other value stops the server at start with
`GITSTACK_OBJSTORE is not a file:///path or s3://bucket/prefix/ URL`.

### A folder

The compose file uses a folder, `file:///data/objects`, on the
`gitstack-data` volume. The server keeps the files under
`/data/objects/files` and writes each one under `/data/objects/tmp` first,
then links it into place, so a reader never sees half a file. It syncs a file
to disk before Postgres records it, so the file survives a power cut.

A folder needs no setup, since the server links a new, empty folder to its
database at the first start and logs
`storage core: linked the new object folder to this database`.

### An S3-compatible bucket

With a bucket, the git files live off the server's disk, and the machine
keeps only the database and the cache. The Compose file fixes
`GITSTACK_OBJSTORE` to its folder, so set the bucket in
`compose.override.yaml`
([Other settings](/docs/self-host-install#other-settings)):

```yaml
services:
  gitstack:
    environment:
      GITSTACK_OBJSTORE: s3://gitstack-objects/
```

Put its credentials in the standard AWS variables, in `.env`:

```sh
AWS_ACCESS_KEY_ID=<key id>
AWS_SECRET_ACCESS_KEY=<secret>
AWS_REGION=auto
AWS_ENDPOINT_URL_S3=https://<account id>.r2.cloudflarestorage.com
```

| Variable | Meaning |
| --- | --- |
| `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` | The key the server signs requests with. Required. |
| `AWS_SESSION_TOKEN` | A session token, for temporary credentials. Optional. |
| `AWS_REGION` (or `AWS_DEFAULT_REGION`) | The region requests are signed for. Default `us-east-1`. |
| `AWS_ENDPOINT_URL_S3` (or `AWS_ENDPOINT_URL`) | The service's base URL, for a provider other than AWS. Unset is `https://s3.<region>.amazonaws.com`. |

With an endpoint set, the server addresses the bucket path-style
(`<endpoint>/<bucket>/<key>`). Add `?path_style=false` to the URL for a
provider that only takes virtual-hosted addresses
(`<bucket>.<endpoint host>/<key>`), for example
`s3://gitstack-objects/?path_style=false`.

A prefix puts every key the server writes under it, so one bucket can hold
more than one store. It must end in `/`, as in
`s3://gitstack-objects/git/`.

| Provider | `GITSTACK_OBJSTORE` | Endpoint and region |
| --- | --- | --- |
| AWS S3 | `s3://<bucket>/` | No endpoint. `AWS_REGION` is the bucket's region. |
| Cloudflare R2 | `s3://<bucket>/` | `AWS_ENDPOINT_URL_S3=https://<account id>.r2.cloudflarestorage.com`, `AWS_REGION=auto` |
| MinIO or another S3 server you run | `s3://<bucket>/` | `AWS_ENDPOINT_URL_S3=http://<host>:9000`, path-style (the default with an endpoint) |

The server needs four things from a provider, so test one before you put
repos on it:

- **Create-only uploads.** Every upload sends `If-None-Match: *`, and the
  provider must refuse to replace a key that exists. Google Cloud Storage
  and Backblaze B2 do not support this.
- **A checked payload hash.** Requests are signed with AWS Signature
  Version 4 and carry the body's SHA-256, which the provider must check
  against the bytes it receives.
- **ListObjectsV2** with continuation tokens.
- **A single upload as large as your largest pack.** The server sends each
  pack in one request and does not use multipart uploads, so the provider's
  limit on one upload is the largest pack it can store.

Give the server a key scoped to its bucket. It reads, lists and writes, and
it deletes only when you turn deletes on (see
[Growth and deletes](#growth-and-deletes)).

The server does not link a bucket to its database on its own. It starts
unlinked and logs
`repocache: the bucket is not linked to this database; every delete is refused until gsadmin storage bind`.
Link it once, after the first start, beside the running server (or with
`gsadmin storage bind` from your machine):

```sh
docker compose exec -u gitstack gitstack gitstack-server storage bind
```

It prints `linked <id> to database <database>: wrote the marker, made the row`.
The marker is a file named `gitstack-binding` at the root of the store. It
records which database owns the store, and a server on another database
(a copy, a restore) refuses to start on that store until you adopt it
([Restore](/docs/self-host-backups#restore), step 4).

## The cache disk

The server works on a copy of each repo on the container's own disk, in
`/tmp/gitstack-storage/core/cache`. Every push, land and page read runs in
that copy, and every change goes to Postgres and the object store before
the server answers, so deleting the cache loses nothing. When the
container is recreated (`docker compose up -d --force-recreate`, an
upgrade) the cache is empty, and the server fills it again from Postgres
and the store as soon as it is ready, starting with the repos written to last. A request for a
repo not filled yet fills that one on the spot. A plain restart keeps the
container's disk, and with it the cache.

`GITSTACK_STORAGE_CACHE_BUDGET` sets how much room the caches may take
before the server evicts idle ones, starting with the one used longest
ago. It takes a size with a binary unit (`20GiB`, `512M`) or a percentage
of the cache disk from `1%` to `90%`. The default is `50%`, which leaves
the other half for the integrity checks and compaction. Both rebuild or
rewrite a repo's packs on the same disk, and each waits while the disk has
less free than twice that repo's packs plus 256 MiB. The budget is a target for eviction, so a fill
that needs more than the budget allows still goes ahead.

`GITSTACK_STORAGE_SCRATCH` (`/tmp/gitstack-storage` in the compose file)
moves the cache folder to another path, with the checks' scratch space,
the name the server holds repo leases under (`core/holder`) and its
instance lock (`core/gitstack-server.lock`) beside it. Keep it on the
container's own disk: the caches are rebuilt from Postgres and the store
whenever they are gone.

## Free space

The server watches free space on the disk that holds its scratch folder,
where pushes and lands write first. With the compose file that is Docker's
storage on the host, which also holds the `gitstack-data` volume and so
the repo files. Below `GITSTACK_MIN_FREE_BYTES` (default `512MiB`) it
refuses pushes, lands and imports, and keeps serving clones, fetches and
pages. `git push` prints:

```text
gitstack: the server data volume is low on free space, so writes are temporarily disabled.
Clone and fetch still work. Writes resume automatically once the operator frees space.
```

Writes come back on their own once the disk has room again. The admin
overview warns at 80% used and fails at 90%.

## Growth and deletes

The store grows with every push, since each push adds a pack. Compaction
merges a repo's older packs into bigger ones, and the packs it replaced stay
in the store. A deleted repo's files stay too. Unless you turn deletes on,
the server deletes nothing from a folder or a bucket.

`GITSTACK_STORAGE_DELETES=on` lets three jobs delete what is due: uploads
that never committed, packs compaction replaced, and the files of deleted
repos. Each job decides from Postgres rows, never from a listing of the
store, deletes only from a store linked to its database, and deletes a file
only once it has been out of use for 45 days. `GITSTACK_STORAGE_DELETE_AGE`
takes a longer wait as a duration (`1440h`) and refuses a shorter one.
With deletes off, the jobs run dry and log what they would delete.

The wait keeps a restore safe, since a database restored from a backup
younger than 45 days still finds every file it names
([Deletes and the age of a backup](/docs/self-host-backups#deletes-and-the-age-of-a-backup)).
`gsadmin storage pause-deletes` and `resume-deletes` stop and restart the
jobs ([gsadmin storage](/docs/self-host-commands#gsadmin-storage)).

## Checking storage health

The server checks every repo by rebuilding it from Postgres and the store
and walking the rebuild with `git fsck`: every 15 minutes with
`--connectivity-only` for each repo written since its last check, and in
full for every repo once a day.

As a site admin, open `/admin/storage` for every repo's state, the pushes
waiting to be replayed, the leases, and this server's caches against their
budget. Select a repo for its packs, checks and lease.

From your own machine, `gsadmin` gives the same views
([Server commands](/docs/self-host-commands) has setup):

| Command | What it does |
| --- | --- |
| `gsadmin storage doctor` | Checks every storage invariant across all repos and prints each problem with its fix. Exits non-zero unless healthy. |
| `gsadmin storage explain <ns/name>` | One repo: its state, checks, lease and packs, and what to do about each problem. `-v` adds every ref, pack row and file. |
| `gsadmin storage history <ns/name>` | The repo's timeline of ref moves, checks and deletes. Takes `--since 24h` and `--ref main`. |
| `gsadmin storage check --full [ns/name]` | Runs the full check now, on one repo or every repo. |

To measure how fast a bucket serves the server, run this in the server's
container. It only reads, and runs beside a serving server:

```sh
docker compose exec -u gitstack gitstack gitstack-server storage time-reads
```
