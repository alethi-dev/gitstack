---
title: Backups and restore
description: What a GitStack backup must hold, the order to take it in, how to restore it with storage bind --adopt, how to back up a bucket, and how to test a restore before you need one.
section: self-host
slug: self-host-backups
date: 2026-11-15
tags: [self-hosting, backups, operations]
draft: true
---

# Backups and restore

This page is for whoever keeps a server's data safe. You end with a backup
set and a tested way to restore it. Three things make one backup set:

1. the Postgres database,
2. the object store, which is the `gitstack-data` volume mounted at `/data`
   with the compose file, or the bucket `GITSTACK_OBJSTORE` names,
3. `GITSTACK_SECRET_KEY`.

The cache disk is not part of it, because the server fills it again from
the other two ([Storage](/docs/self-host-storage) has the layout).

## Take a backup

Take the `pg_dump` first and copy `/data` after it. The server
writes a repo's files before the database names them, so a copy taken after
the dump holds every file the dump refers to. A file no row names is
harmless, while a row that names a missing file breaks its repo. Both
commands run while the server serves:

```sh
docker compose exec -T postgres pg_dump -U gitstack gitstack > gitstack.sql
docker compose exec -T gitstack tar -C /data --exclude=./objects/tmp -cf - . > gitstack-data.tar
```

`objects/tmp` holds only uploads in progress, so the copy leaves it out.

Keep the secret key apart from the two files, in a password manager or a
secret store, and with the same care. A backup set without its key restores
a server that cannot open its stored GitHub App credentials (see
[The secret key](#the-secret-key)).

## Restore

Restore the dump and the copy of `/data` from one backup set, on a new
machine or after `docker compose down -v`:

1. Set `GITSTACK_PUBLIC_URL` and the same `GITSTACK_SECRET_KEY` as before.
2. Start Postgres alone and load the dump:

   ```sh
   docker compose up -d --wait postgres
   docker compose exec -T postgres psql -q -v ON_ERROR_STOP=1 -U gitstack gitstack < gitstack.sql
   ```

3. Put `/data` back:

   ```sh
   docker compose run --rm -T --no-deps --entrypoint tar gitstack -C /data -xf - < gitstack-data.tar
   ```

4. Link the objects folder to the restored database. The server starts only
   once they are linked, because a loaded dump is a new database, and the
   folder records the database it belongs to.

   ```sh
   docker compose run --rm --no-deps --entrypoint gitstack-server gitstack storage bind
   ```

   It refuses and ends with
   `if this database is meant to own the store (a restore of its backup), run again with --adopt <id>`.
   Run it again with that id:

   ```sh
   docker compose run --rm --no-deps --entrypoint gitstack-server gitstack storage bind --adopt <id>
   ```

5. Start the server:

   ```sh
   docker compose up -d
   ```

Then check that `/api/v1/health` reports `"ready":true`, open a review, and
run `gs fetch` in a clone.

Anything written after the dump is gone from the restored server: reviews,
comments, approvals, pushes and lands, repos and accounts created since,
and `gs` logins made since (run `gs login` again on those machines). Each
branch catches up at the next push from a clone that has the newer
commits.

GitHub App installations and repo links made after the dump are unknown to
the restored server, so link them again.

## Backups with a bucket

With a bucket as the object store, the backup set is the database, a copy
of the bucket, and the key. Take the `pg_dump` first and copy the bucket
after it, for the same reason as with a folder. The server then keeps
nothing on `/data`, which needs no copy.

Any S3 tool copies a bucket. With the AWS CLI:

```sh
docker compose exec -T postgres pg_dump -U gitstack gitstack > gitstack.sql
aws s3 sync s3://gitstack-objects/ ./gitstack-objects/ --endpoint-url "$AWS_ENDPOINT_URL_S3"
```

Copy the bucket, or the prefix the server uses, from its root, so the
`gitstack-binding` marker there comes with the repo files.

Turn on the provider's versioning (or soft delete) for the bucket if it has
it. The server never replaces a repo file it stored, so versioning adds
little for normal writes, and it lets you bring back a file that a script, a
person or a wrong setting deleted.

To restore, put the copy into a bucket (the same one, or a new one named in
`GITSTACK_OBJSTORE`), load the dump as in [Restore](#restore), step 2, and
link the two with `storage bind` and `storage bind --adopt <id>` as in
step 4. With the server's original bucket still intact, a restore can skip
the bucket copy and point at that bucket, since the files written after
the dump are ones the restored rows never name.

## Deletes and the age of a backup

With deletes off (the default), the server deletes nothing from the store,
so any copy taken after the dump restores with it.

With `GITSTACK_STORAGE_DELETES=on`, the server deletes a file 45 days after
the database stopped naming it. A dump older than that can name files the
store no longer has, so restore only from a backup set younger than 45
days, and pause the deletes as soon as the restored server answers:

```sh
gsadmin storage pause-deletes --reason "restored Postgres"
```

Resume them once `gsadmin storage check --full` passes and you have read
the list `gsadmin storage resume-deletes` prints.

## The secret key

`GITSTACK_SECRET_KEY` seals the secrets the server keeps in Postgres: the
GitHub App's private key, client secret and webhook secret that Connect
GitHub stored, and each person's GitHub sign-in tokens. Sessions and `gs`
logins do not depend on it.

A server started with a different key than the one the database was sealed
under stays unavailable. Every request but the health check gets a 503,
`/api/v1/health` reports `"waiting_on":"settings"`, and the log names the
fix:

```text
stored server settings do not open with this GITSTACK_SECRET_KEY (gh_app_client_secret, gh_app_private_key, gh_app_webhook_secret): start the server with the key from the same backup as its database, or, if that key is lost, remove the stored GitHub App with `gitstack-server settings forget-github`
```

Restart it with the key from the same backup set and it serves again.

If the key is lost, those settings cannot be opened again. The way back is
to remove the stored GitHub App and connect GitHub again, which makes a new
App. The command needs only the database, so it runs while the server
waits on the key:

```sh
docker compose run --rm --no-deps --entrypoint gitstack-server gitstack settings forget-github
```

It lists the App's stored settings, marking the sealed ones, and asks
before it removes them
([gitstack-server settings forget-github](/docs/self-host-commands#gitstack-server-settings-forget-github)).
The waiting server starts serving within a few seconds. Then delete the
old App from its owner's settings on GitHub, open Admin, Server, connect
GitHub, and install the new App where the old one was installed. Each
person who linked GitHub authorizes the new App the next
time GitStack needs their GitHub access. A server that never connected
GitHub stores no sealed settings and starts with a new key.

## Test a restore

Restore into a second compose project on the same machine, so the test
copy gets its own volumes and port and the live server is untouched. Use
a new shell, since the variables below would otherwise reach your live
server's next `docker compose` command. From the folder that holds
`compose.yaml`, with the backup files beside it:

```sh
export GITSTACK_BIND=127.0.0.1:8081 GITSTACK_PUBLIC_URL=http://localhost:8081
export GITSTACK_SECRET_KEY=<the key from the backup set>
docker compose -p gitstack-restore-test up -d --wait postgres
docker compose -p gitstack-restore-test exec -T postgres psql -q -v ON_ERROR_STOP=1 -U gitstack gitstack < gitstack.sql
docker compose -p gitstack-restore-test run --rm -T --no-deps --entrypoint tar gitstack -C /data -xf - < gitstack-data.tar
docker compose -p gitstack-restore-test run --rm --no-deps --entrypoint gitstack-server gitstack storage bind
docker compose -p gitstack-restore-test run --rm --no-deps --entrypoint gitstack-server gitstack storage bind --adopt <id>
docker compose -p gitstack-restore-test up -d
curl -fsS http://127.0.0.1:8081/api/v1/health
```

The health check answers `"ready":true` once the copy serves. Your
passkeys belong to your live server's address, so sign in to the copy with
a recovery link and add a passkey for `localhost` when it asks:

```sh
docker compose -p gitstack-restore-test exec -u gitstack gitstack gitstack-server admin login-link alice
```

Open a repo and a review, then remove the copy and its volumes:

```sh
docker compose -p gitstack-restore-test down -v
```

The copy holds the same GitHub App credentials as the live server, so keep
the test to reading and push nothing to it.

With a bucket, point the test copy's `GITSTACK_OBJSTORE` at a copy of the
bucket, never the live one.
`storage bind --adopt` makes the test database the owner of the store it
runs on, and from then on the live server refuses every delete and, at its
next start, refuses to start on that store.
