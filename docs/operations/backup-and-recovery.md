# Backup, secrets, and incident recovery

Companion to [production.md](production.md). Covers what to back up and
how, restoring, rotating secrets, data retention, and recovering from
incidents.

## What must be backed up

Git data is on the storage core, the server's only storage: Postgres
holds every repo's refs, and an object store holds its files.

| State | Where | Loss means |
|---|---|---|
| Postgres | the database `GITSTACK_DATABASE_URL` names | every repo's refs (branches, tags, stack manifests and patchset pins, `refs/gitstack/*`), the app tables (users, sessions, devices, the repo registry and grants, orgs, GitHub links and the copy of issues and checks, feedback with its screenshots) and **review history** (see [Review data in Postgres](#review-data-in-postgres)): the only copy of review records, comments, approvals, stack descriptions, CI requests, land journals and the review and push counters |
| The object store | what `GITSTACK_OBJSTORE` names: the `objects` folder on the data volume (`/data/objects`) with the shipped compose file, or a bucket | **all source code**: every repo's packs |
| Secrets | your secret store (never on the data volume) | `GITSTACK_SECRET_KEY`, GitHub App private key + webhook secret, OAuth client secret, signing key |

`GITSTACK_SECRET_KEY` deserves emphasis: it encrypts stored GitHub
credentials in the database. A database backup **without** the key that
encrypted it is a partial backup; store the key in a secret manager with
the same care as the data.

## Taking a backup

- **Postgres first:** `pg_dump` of the database `GITSTACK_DATABASE_URL`
  names, or your provider's point-in-time restore. One dump holds the
  refs, the app tables and review data together, at one moment.
- **Then the object store:** a copy of the folder (with the shipped
  compose file, all of `/data`, which holds only it), or of the bucket. Take it after the
  database's backup point: the server uploads a repo's files before
  Postgres names them, so a copy taken after the dump holds every file
  the dump names. A file no row names is harmless; a row naming a
  missing file breaks its repo. Leave out `objects/tmp`: it holds only
  uploads in progress.

```sh
pg_dump --format=custom "$GITSTACK_DATABASE_URL" > /backup/gitstack-$(date +%F).dump
rsync -a --exclude=/objects/tmp /data/ /backup/data/
```

With deletes off (`GITSTACK_STORAGE_DELETES` unset, the default), the
server never deletes from the store, and the copy can be taken any time
after the dump. With deletes on, the maintenance jobs delete a file 45
days (`GITSTACK_STORAGE_DELETE_AGE`) after the database stopped naming
it, so a dump restores only with a copy of the store taken after it and
within that age.

Test the backup: restoring into a scratch container and hitting
`/api/v1/health` plus one repo page is a five-minute drill. Do it before
you need it.

## Restoring

1. Stop the server.
2. Restore Postgres (`pg_restore` of a dump, or point in time) and the
   object store from the same backup run.
3. Fix ownership if needed: UID/GID 10001. (When the container
   initializes as root, the entrypoint repairs ownership automatically.)
4. Provide the same `GITSTACK_SECRET_KEY` and GitHub App secrets.
5. Link the store to the restored database. The store's marker records
   the database it belongs to, by its cluster and its name, so a dump
   loaded into another cluster or under another name is a new database,
   and the storage core refuses to start on it. In the server's
   container, with its variables (with the shipped compose file,
   `docker compose run --rm --no-deps --entrypoint gitstack-server gitstack storage bind`):

   ```sh
   gitstack-server storage bind                 # refuses and names the store's id
   gitstack-server storage bind --adopt <id>    # this database owns the store
   ```

   A restore into the same database of the same cluster needs no bind.
6. Start, check `/api/v1/health`, load a review page, run a `gs fetch`
   against a repo.

Database and store must come from the **same backup run**. A database
newer than the store names files the store lacks. Restore Postgres to a
moment before the store's copy, and follow
[After a Postgres restore](#after-a-postgres-restore) before serving.

## Secret rotation

| Secret | How to rotate | Blast radius |
|---|---|---|
| `GITSTACK_SECRET_KEY` | Set the new value, restart. | **High, so plan it.** Sessions and CLI tokens survive, since they are stored as plain SHA-256 hashes (`internal/server/identity/auth/token.go`) and the key signs nothing. The secrets it seals do not survive. Settings sealed in `server_settings` (a GitHub App connected in Admin > Server) no longer open, so the server answers 503, with `/api/v1/health` waiting on `settings`, until it gets the old key back; to keep the new key, run `gitstack-server settings forget-github` in the container (it removes the `gh_app_%` rows, audited) and connect GitHub again, which makes a new App. Each user's stored GitHub token no longer decrypts, so users reconnect GitHub. An App set by `GITSTACK_GH_APP_*` is not sealed and keeps working. Rotate on compromise, not on a routine schedule. |
| GitHub App private key | Generate a new key in GitHub App settings, update `GITSTACK_GH_APP_PRIVATE_KEY(_FILE)`, restart, then revoke the old key. | None visible; mirroring continues. |
| GitHub App webhook secret | Update in GitHub App settings and `GITSTACK_GH_APP_WEBHOOK_SECRET` together, restart. | Webhooks delivered between the two updates fail verification and are retried by GitHub. |
| OAuth client secret | Regenerate in GitHub, update `GITSTACK_GH_CLIENT_SECRET`, restart. | In-flight logins fail once. |
| Landed-commit signing key | Replace `GITSTACK_SIGNING_KEY`, restart; register the new public key on the bot's GitHub account before revoking the old one so past commits stay "Verified". | None for existing commits if the old public key remains registered. |

## Data retention and deletion

- There is **no automatic retention or expiry**: repositories, review
  history (Postgres rows), database rows,
  and feedback assets persist until deleted. PostHog data, if enabled,
  follows the retention configured in PostHog itself.
- Repository deletion removes its database rows and marks its files in
  the object store deleted. With deletes on (`GITSTACK_STORAGE_DELETES=on`)
  the files go 45 days later (`GITSTACK_STORAGE_DELETE_AGE`); with deletes
  off, the default, they stay in the store. Git being git, deleted content
  may persist in other clones and in backups; your backup rotation defines
  how long deleted data survives. Document that window in your own privacy
  commitments (the hosted service's are in its privacy policy).
- Account deletion refuses while the account's namespace still holds
  repositories (`409 owns_repos`), so a freed handle can never carry
  orphaned repos forward to a later claimant (#133). To offboard a user
  together with their repositories, pass the explicit cascade:
  `DELETE /api/v1/admin/users/<handle>?repos=delete` removes each repo
  (registry row, with collaborator grants and any projected GitHub
  issues/PRs following via schema cascade, and its stored files, as a
  repo deletion does) before the account; the namespace's plan row is dropped
  with the account, and the deleted repo list is recorded in the admin
  audit log. There is no
  transfer option: move repositories you want to keep before deleting
  the account. Deployments that deleted users before this landed may
  still hold orphaned namespaces: the server refuses to hand such a
  namespace to a GitHub org, and the admin repo list helps find and
  clean the leftovers.
- Account deletion also refuses while the account is the only owner of
  an org that has other members (`409 sole_org_owner`, naming the orgs):
  make someone else an owner first. An org whose only member is the
  account goes with it: its repositories count as the account's (the
  same `?repos=delete` rule applies), and the org's membership rows,
  billing records, and plan row are removed too.

## Review data in Postgres

Review records, comments, approvals, stack descriptions, CI requests,
land journals and the review and push counters live in Postgres, in the
database `GITSTACK_DATABASE_URL` names, for every repo
([the design](../design/2026-10-20-review-data-in-postgres.md)). Code,
branches, manifests and patchset pins stay in git, which the storage core
keeps in Postgres and the object store.

- A server without `GITSTACK_DATABASE_URL`, or with one it cannot use,
  starts but refuses review data on every repo; `check-config` fails on
  it, and the `config_error` alarm holds.
- While Postgres is down, review reads and writes are refused ("review
  storage is unavailable, try again") and so are manifest pushes; plain
  branch pushes, clones and fetches keep working.

### Maintenance mode

The production image runs only `gitstack-server serve`, so the way to stop
it serving is a variable: `GITSTACK_MAINTENANCE=1` makes `serve` answer
`/api/v1/health` (200, `"status": "maintenance"`, so a platform's deploy
goes live and the old container stops) and refuse everything else with a
503. It opens no database and runs no job, and it does not take the
instance lock on the storage core's folder, so `gitstack-server reviews`
can run beside it.
`check-config` reports it, and fails on a value it cannot read (`1` or
`true` turns it on).

Setting it is a restart and an outage of its own: set the variable, check
the new set with `check-config`, then restart the server (`docker compose
up -d` after editing `compose.yaml`). On Railway, change the variables in
one `railway variable set ... --skip-deploys`, then `railway redeploy`.

Commands like `gitstack-server reviews` and `gitstack-server storage`
run in the server's container:
`docker compose exec -u gitstack gitstack gitstack-server ...` while it
serves or is in maintenance mode, or
`docker compose run --rm --no-deps --entrypoint gitstack-server gitstack ...`
while it does not start. Inside a shell in the container
(`railway ssh` on Railway), run them as the server's user by putting
`setpriv --reuid gitstack --regid gitstack --init-groups` in front, so the
files they write (the caches in the scratch folder, a folder store on
`/data`) stay its own (the entrypoint repairs `/data`'s ownership at the
next start anyway). They need the container's storage variables and
`GITSTACK_DATABASE_URL`. `reviews` takes the instance lock, so it refuses
beside a serving server, and reports each repo.

### After a Postgres restore

Under the storage core, every repo's refs, the review counters and the app
tables are all in Postgres, so a restore takes them back to one moment
together. The object store keeps the files written since; the restored
rows name none of them, so they are harmless. Before serving the restored
database:

1. If it is a new database (another cluster, or another name), link the
   store to it with `gitstack-server storage bind --adopt <id>`
   ([Restoring](#restoring), step 5). The storage core refuses to start
   until then.
2. Start the server. If deletes are on (`GITSTACK_STORAGE_DELETES=on`),
   pause them as soon as it serves:
   `gsadmin storage pause-deletes --reason "restored Postgres"`. The pause
   goes through the server's API, so it cannot come earlier; the jobs
   delete only files 45 days old (`GITSTACK_STORAGE_DELETE_AGE`), so for a
   restore point younger than that the minutes in between are safe.
   Resume once `gsadmin storage check --full` passes and you have read the
   list `gsadmin storage resume-deletes` prints.

Comments, approvals, pushes and lands made after the restore point are
lost. Each branch catches up from its manifest at the next push from a
clone that has it: one patchset per review that moved, and a review whose
record the restore lost comes back, untitled, from the manifest.

Expect the rest of the rewind
([the design](../design/2026-10-30-app-tables-to-postgres.md#rollback-and-restore)):
repos created after the restore point are gone, device tokens minted after
it stop working (each `gs` signed in since then runs `gs login` again),
sessions and users created since are gone, and GitHub installations and
links made since are unknown (link them again). On gitstack.sh, Stripe
events since then need resending from the Stripe dashboard.

## Incident recovery

First moves for the common cases:

- **Server won't start, logs show `another gitstack-server ... already
  holds the instance lock`**: another server process is alive on this
  machine with the same scratch folder (`GITSTACK_STORAGE_SCRATCH`; the
  message names its pid, host, and start time). Find and stop it, or give
  the second one a scratch folder of its own. Do **not** delete
  `gitstack-server.lock`: the kernel releases the lock the instant the
  holder exits (crash included), so if the message appears, the holder is
  still running. Details in [production.md](production.md#the-instance-lock).
- **Server won't start, logs show `GITSTACK_SECRET_KEY is required`**:
  the env file/secret didn't reach the process; nothing is corrupted.
- **Server exits before listening after a redeploy on a volume
  platform**: check for volume-ownership errors. Current images repair root-owned
  volumes automatically in the entrypoint; images predating that need the
  volume chowned to 10001 or a rollback to a root-running image.
- **Health green but pushes/lands failing with 503**: check
  `/api/v1/admin/status`: if git-subprocess queues are saturated, you're
  being crawled or abused; tighten the reverse-proxy limits
  ([reverse-proxy.md](reverse-proxy.md)) before touching the app.
- **Every request gets 503 "The database is unavailable"**: the ready
  gate is closed: `/api/v1/health` names the step it waits on
  (`app.waiting_on`) and the log has the step's error. `database` means
  Postgres does not answer or `GITSTACK_DATABASE_URL` is wrong.
- **Bad deploy of the forge that hosts its own source**: restore service
  from the platform (redeploy last-good image) **before** trying to land
  a code fix; `gs push` needs the server up.
- **Data corruption / unrecoverable state**: restore the latest backup
  (above). This is the path of last resort and the reason backups are
  step 1 of every upgrade.

After any incident: capture the timeline and root cause while fresh, and
file an issue for whatever gap let it happen.
