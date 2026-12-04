# Upgrading git

Production's git is pinned to one Debian bookworm package: `ARG
GIT_VERSION` at the top of the `Dockerfile` (today `1:2.39.5-0+deb12u3`,
git 2.39.5). Only the `runtime-base` stage installs git, and the runtime
image builds on that stage.

It is pinned because the cloud storage commit point is git's
`reference-transaction` hook (see the
[Rules](../design/2026-10-17-cloud-storage.md#rules) and
[The commit step](../design/2026-10-17-cloud-storage.md#the-commit-step)
in the design), and what the hook sees changes between git releases.
Newer gits call it in a `preparing` state and send symref updates through
it, for example. The probes in `internal/gitbehavior` pin what the hook
sees from production's git, and the `git-probes` CI job runs them in the
`runtime-base` stage. There a probe fails instead of skipping when the
git differs. On a laptop they run on any 2.39 git and skip on others.

## When to upgrade

- **Debian ships a new bookworm git**, usually a security fix. The daily
  scheduled `git-probes` run fails its "Debian has no newer git" step
  within a day (`.github/git-probes.sh --newer`). Deploys ignore
  scheduled runs, so nothing is blocked; it is the notice to upgrade.
- **The runtime image moves off bookworm.** That brings a new git release
  line and a full pass through the steps below.

To see the package Debian has now:

```sh
docker run --rm debian:bookworm-slim sh -c 'apt-get update -qq && apt-cache policy git'
```

## When the pinned package can disappear

Bookworm is oldstable. Its last point release (12.15, 2026-07-11) froze
`bookworm/main`, and today's pin, `deb12u3`, lives there, so it stays
downloadable until bookworm is archived.

That changes with the first bump to a revision that exists only in
`bookworm-security`. The security archive keeps only the newest
revision, so the next Debian LTS advisory for git removes the pinned
one. From then on every image build fails with `E: Version '...' for
'git' was not found`, and every Railway build is a deploy, so nothing
can deploy until the pin moves.

So, before or with the first bump to a security-only revision, add a
fixed-date snapshot.debian.org source next to the live ones in the
`runtime-base` stage, so the pinned revision stays downloadable:

```dockerfile
RUN printf '%s\n' \
	'deb [check-valid-until=no] http://snapshot.debian.org/archive/debian/20261019T000000Z bookworm main' \
	'deb [check-valid-until=no] http://snapshot.debian.org/archive/debian-security/20261019T000000Z bookworm-security main' \
	> /etc/apt/sources.list.d/snapshot.list
```

Use a date on or after the pinned revision's release, and plain http:
the slim image has no CA certificates before this step, and apt checks
the archive's signatures either way. Move the date with each bump. (This
snippet resolved both pockets when checked on 2026-10-19.)

**Break glass.** Railway passes a service variable to the build as a
build arg when the Dockerfile declares an ARG of that name, so a Railway
variable `GIT_VERSION` overrides the pin without a code change. This is
untested. It is also how production's git could silently differ from the
one CI tested: if `GIT_VERSION` is ever set on the Railway service,
remove it once the pin is fixed.

## Steps

1. Set `ARG GIT_VERSION` in the `Dockerfile` to the new package version.
   For a new base image, change the `runtime-base` stage's `FROM` too,
   and the image `TestProductionGitIsPinned` expects
   (`internal/gitbehavior/pinned_test.go`).
2. Set `pinnedGit` in `internal/gitbehavior/probe_test.go` to the new
   upstream version: the part between the epoch (`1:`) and the Debian
   revision (`-0+deb12u3`). `go test ./internal/gitbehavior/` fails until
   the two agree.
3. Run the probes on the new git with Docker and Go installed:

   ```sh
   .github/git-probes.sh
   ```

   It is the same run as the CI job: the `runtime-base` stage, built from
   the Dockerfile, and `GITSTACK_GITBEHAVIOR_REQUIRED=1`.
4. Read each failing probe as a change to how the commit point behaves,
   not as a test to update. The probe's comment names what the design
   relies on. Work out what the new behavior means for the hook handler
   (`internal/storage/refstore`, `internal/storage/repocache`,
   `internal/gitcmd`) and fix the handler first. Then change the probe to
   pin the new behavior.

   One failure is a saving, not a fix: `TestReceivePackHiddenRefs/dangling`
   fails once receive-pack's connectivity check leaves hidden refs out.
   The patchset pins are hidden from pushes, so a dangling pin can then no
   longer refuse a push, and the push advertise's repo-wide look for one
   (`advertiseReceivePackUnderCore`, most of a push advertise's time) can
   go. Pre-receive's repair of the pushed branch's reviews and the
   reconcile poll stay.
5. If a design rule no longer holds as written, update it in
   [the design](../design/2026-10-17-cloud-storage.md). Rule 7 and the
   commit step quote git 2.39's hook traffic directly.
6. Find the code and comments that name the old release
   (`git grep -n '2\.39'`), such as `gitIs239` in
   `internal/storage/repocache`, and update them.
7. Land the change and deploy it like any other.

A patch release in the same line (2.39.5 to 2.39.6) rarely changes a
probe. Run them anyway: step 3 is the check, not the release notes.
