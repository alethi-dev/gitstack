# Releasing gs

Releases are cut explicitly from GitHub Actions with a chosen version, in
three steps:

1. Land a review that sets `Release` in `internal/buildinfo/release.go` to
   the new version (a one-line change, titled like `release: 0.10.2`).
   Hosted builds of main report that release plus build metadata, such as
   `0.10.2+2026.11.02.a1b2c3d`, so the source has to name it. A new minor
   usually moves the floors in the same file too: `MinClient` (the oldest
   `gs` the server serves) and `MinServer` (the oldest server `gs` talks
   to), each at most `X.(Y-1).0` and never lower than the last release's.
2. Deploy main's tip to gitstack.sh with `mage deploy`. The release
   refuses a commit hosted does not run yet; it never deploys. One
   exception saves the deploy: when gitstack.sh already runs the commit
   right before the bump, and the bump changes nothing but the
   `Release = "X.Y.Z"` line, the release passes as it is. So the usual
   order is: deploy the feature, land the bump alone, wait for main's `ci`
   on it, dispatch. A bump that moves a floor, or any other commit landed
   after the deployed one, still needs `mage deploy` first.
3. Dispatch the workflow on main:

```sh
gh workflow run release -f version=0.10.2
```

The `release` workflow (`.github/workflows/release.yml`) runs eight jobs,
each with only the permissions and secrets it needs:

1. `hosted` validates the input (plain semver, no `v` prefix, dispatched
   from `main`) and runs `go run ./cmd/releasetool hosted`: the build
   gitstack.sh reports must name the commit being released or one after it,
   or its parent when the commit changes only the `Release` line of
   `internal/buildinfo/release.go` (one commit, one line, no floor).
2. `test` runs `releasetool check`, which refuses a version that differs
   from `Release` at main's tip or is not newer than every release on
   `gitstack-releases`, and floors above `X.(Y-1).0` (for `X.0`, the
   previous major's last minor) or below the newest release's (read from
   its `compat.json` asset, once releases carry one). Then `releasetool
   pubkey`, which refuses while `internal/buildinfo/minisign.pub` is the
   placeholder (see "Signing key"). Then, unless `ci` already passed on
   this commit on main (a push or manual run, as a deploy requires), it
   builds the UI and runs `go test -tags integration ./...`. After a
   deploy that is always the case, so a release skips the roughly seven
   minutes of tests. A bump released without its own deploy skips them
   too once main's `ci` on it has passed (landing starts it); dispatch
   before then and the release runs them itself. A red build never ships: nothing is tagged before
   this job passes.
3. `tag` refuses an existing tag and tags the commit `vX.Y.Z` on this
   (private) repo with the job's own `GITHUB_TOKEN`, the only job given
   `contents: write` on it.
4. `image` builds the server image for linux/amd64 and linux/arm64,
   stamped with the release's version and commit (the Dockerfile's
   `GITSTACK_VERSION` and `GITSTACK_COMMIT`), pushes it to
   `ghcr.io/alethi-dev/gitstack:X.Y.Z` and `:latest` with the job's own
   `GITHUB_TOKEN` (`packages: write`), and signs it keyless with cosign.
   Its digest goes into `compat.json`, so a self-hoster can pin the image
   a release names. The package must be public on GHCR for self-hosters to
   pull it; that is a one-time setting on the package. The runner is
   amd64, and the Dockerfile's bun, UI and Go stages run on it
   (`FROM --platform=$BUILDPLATFORM`): bun and the UI build once, the Go
   build once per platform, cross-compiling for arm64. Only the arm64
   runtime stages' RUN steps (apt-get, useradd) run under QEMU.
   Railway's single-platform build does the same work as before.
5. `publish` runs `releasetool fresh` (no release of that version on
   `gitstack-releases` yet, not even a draft), writes `compat.json` with
   `releasetool compat` and `compose.yaml` with `releasetool compose`,
   and runs GoReleaser, which publishes:
   - a **draft** GitHub release with the `gs` archives
     (`gitstack_X.Y.Z_<os>_<arch>`, darwin/linux/windows, amd64/arm64),
     the `gsadmin` archives (`gsadmin_X.Y.Z_<os>_<arch>.tar.gz`,
     darwin/linux only, amd64/arm64), `.deb`/`.rpm` (gs only), SBOMs,
     `gitstack_X.Y.Z_compat.json`, `compose.yaml`, and cosign-signed
     checksums on the
     **public mirror repo** `alethi-dev/gitstack-releases` (source stays
     private).
   It also writes the Homebrew formula and the Scoop manifest, but only to
   `dist/`, and hands them to `installers`.
6. `sign` runs on a GitHub-hosted runner and checks out no code. It
   downloads the draft's checksums file, refuses one whose sha256 differs
   from the one `publish` computed from its own `dist/` copy (a job
   output), so a file swapped onto the draft between the jobs is never
   signed, refuses one that does not list `compat.json` and `compose.yaml`,
   signs it with minisign and the environment's
   `MINISIGN_SECRET_KEY`, verifies the signature against the key in
   `internal/buildinfo/minisign.pub`, uploads
   `gitstack_X.Y.Z_checksums.txt.minisig`, and publishes the draft.
7. `installers` writes the formula to `alethi-dev/homebrew-tap`
   (`brew install alethi-dev/tap/gs`) and the manifest to
   `alethi-dev/scoop-bucket`. It runs after `sign`, so they never name a
   draft. If it fails, the release is public and brew and Scoop still
   offer the previous version; rerun the job.
8. `announce` posts the release to the community Discord (see
   "Discord announcements"). If it fails, the release is public and
   complete; rerun the job, or post the rest by hand if some messages
   went out.

Users install via `brew install alethi-dev/tap/gs` or
`curl -fsSL https://gitstack.sh/install.sh | sh` (the script is served by the
marketing site from `marketing/public/install.sh` and downloads from the
public mirror). The script checks the checksums file's minisign signature
against the signing keys it carries (`SIGNING_KEYS`, which
`marketing/install_test.go` keeps equal to `release/keys.json`) when
minisign or OpenSSL 3 is installed, and refuses a release whose signature
is missing or wrong. Without either (stock macOS) it checks only the
SHA-256 checksum and says so; `GITSTACK_INSTALL_REQUIRE_SIGNATURE=1` makes
it refuse instead.

**gsadmin.** The operator CLI ships in the same release as its own
archives: `gsadmin` plus the repo's AGPL `LICENSE` (it is server code,
LICENSING.md), never gs's LICENSE-APACHE. There is no Windows build, since it is
built from server packages that use Unix system calls. One checksums
file, `gitstack_X.Y.Z_checksums.txt`, lists both tools' archives, so the
minisign and cosign signatures cover gsadmin too. Nothing else takes
them: `gs update` and `install.sh` fetch `gitstack_X.Y.Z_<os>_<arch>` by
its exact name, and the nfpm, Homebrew and Scoop sections build from the
`gs` ids only. An operator installs it by hand: download the archive for
the platform and the checksums file, check the archive's line with
`sha256sum -c --ignore-missing gitstack_X.Y.Z_checksums.txt`, extract
`gsadmin` onto the `PATH`, and `gsadmin version` names the release.

**compose.yaml.** Every release attaches the repo's `compose.yaml` with
one change: its default image is the release's own tag,
`ghcr.io/alethi-dev/gitstack:X.Y.Z`, not `:latest` (`GITSTACK_IMAGE`
still overrides it). `releasetool compose` makes the copy and refuses a
`compose.yaml` that does not name
`${GITSTACK_IMAGE:-ghcr.io/alethi-dev/gitstack:latest}` exactly once, so
keep that line as it is. The checksums file lists it, so the minisign and
cosign signatures cover it. It has a plain name, as `keys.json` does, so
the newest release's copy is always at
`https://github.com/alethi-dev/gitstack-releases/releases/latest/download/compose.yaml`
and one release's at `.../releases/download/vX.Y.Z/compose.yaml`. `gs
update` and `install.sh` never take it: they fetch their archive by its
exact name.

## Picking the version

Version bumps are a human choice, made in the release review: commit
titles here are not conventional-commit style and nothing parses them. While we are pre-1.0:
new features → bump minor (`0.2.0`), fixes only → bump patch (`0.1.1`).
Release notes are generated by GoReleaser from the commits since the previous
tag (filter rules in `.goreleaser.yml`).

## Why it works this way (do not "improve" this back)

`main` on GitHub is a **mirror pushed from the forge** — the forge is
authoritative and nothing else may commit to `main`. Release automation that
merges a version-bump commit into `main` (release-please, changelog bots)
diverges the mirror on every release: mirror pushes go stale until someone
re-lands the state through the forge and runs `gs repo resync-github`.
v0.1.0 was shipped that way and needed exactly that cleanup; release-please
was removed right after. Tags are outside the mirrored ref space
(`refs/heads/*`), so tagging from the workflow never contends with the forge.

## Secrets and infrastructure

Every secret lives in the GitHub environment `release`, whose deployment
branch rule is `main`, so a review branch's workflow cannot read them:

| Secret | Used by | What it is |
|---|---|---|
| `RELEASE_MIRROR_TOKEN` | `publish`, `sign` | PAT with write access to `gitstack-releases` |
| `HOMEBREW_TAP_GITHUB_TOKEN` | `installers` | PAT with write access to `homebrew-tap` |
| `SCOOP_BUCKET_GITHUB_TOKEN` | `installers` | PAT with write access to `scoop-bucket` |

The three PATs may be one fine-grained token with Contents: read and write
on those three repos.
| `MINISIGN_SECRET_KEY` | `sign` | the minisign secret key file, without a password |
| `DISCORD_RELEASE_WEBHOOK_URL` | `announce` | the webhook of the community Discord's #announcements channel |

Cosign signing is keyless via the `publish` and `image` jobs' OIDC
tokens. The image is pushed with the `image` job's own `GITHUB_TOKEN`. Package
metadata (license, maintainer, homepage) lives in `.goreleaser.yml`.

## Signing key

`gs update` and the server's update check trust a release only when its
checksums file carries a minisign signature from a key on the release key
list (see [Root key](#root-key)). The `sign` job signs with the key whose
public half is `internal/buildinfo/minisign.pub`
(`docs/design/2026-11-01-releases.md`, "Signing key"), and `releasetool
keys` refuses a key list that does not name it. While that file is a
placeholder, `releasetool pubkey` refuses it, so the `test` job fails
before anything is tagged.

To create the key, on a trusted machine and outside every checkout:

```sh
cd "$(mktemp -d)"
minisign -G -E -p minisign.pub -s minisign.key   # asks for a password
```

`-E` makes an Ed25519 key, the only kind `gs`, the server and the installer
check. minisign 2 makes an SLH-DSA key without it; minisign 0.x makes only
Ed25519 keys and does not know the flag, so leave it out there.

Keep `minisign.key` and its password offline: it is the copy that
outlives the environment. The environment gets a copy without the
password:

```sh
cp minisign.key ci.key
minisign -C -W -s ci.key                      # asks the password, removes it
gh secret set MINISIGN_SECRET_KEY --repo alethi-dev/gitstack --env release < ci.key
rm ci.key
```

Then replace `internal/buildinfo/minisign.pub` with `minisign.pub` in a
review and land it before the next release.

## Root key

The root key signs only the release key list, `release/keys.json`:
`{"version": N, "signing_keys": [...]}`, the minisign public keys whose
signatures `gs` trusts on a release's checksums. Its signature is
`release/keys.json.minisig`, the root public key is `release/root.pub`,
and all three are compiled into `gs` and the server. Every release
attaches `keys.json` and its signature, so a `gs` built before a rotation
reads the newer list from the releases; it never takes a list with a lower
`version` than the one compiled in or the highest it has seen
(`docs/design/2026-11-01-releases.md`, "Root key and the key list").

The root key never goes into GitHub, CI or a disk for longer than one
signing. It lives in the password manager.

Until it exists, the three files are placeholders. They fail closed:
`gs update` and the server's update check trust no release, and
`releasetool keys` refuses, so the `test` job fails before anything is
tagged.

To make the root key and the first list, on a trusted machine, from the
root of a checkout of the review that replaces the placeholders:

```sh
dir=~/.config/gitstack/release-root
mkdir -p "$dir" && chmod 700 "$dir"
minisign -G -E -W -p "$dir/root.pub" -s "$dir/root.key"   # no password; no -E on minisign 0.x
chmod 600 "$dir/root.key"
```

Copy `root.key` into the password manager without printing it (`pbcopy <
"$dir/root.key"`, paste it into a secure note, then copy something else),
along with `root.pub`. Then write and sign list 1, naming the current
signing key:

```sh
key=$(sed -n 2p internal/buildinfo/minisign.pub)
printf '{\n  "version": 1,\n  "signing_keys": [\n    "%s"\n  ]\n}\n' "$key" > release/keys.json
cp "$dir/root.pub" release/root.pub
minisign -S -s "$dir/root.key" -m release/keys.json -x release/keys.json.minisig \
  -t "gitstack release key list 1"
minisign -V -p release/root.pub -m release/keys.json -x release/keys.json.minisig
go run ./cmd/releasetool keys
rm -P "$dir/root.key"
```

`releasetool keys` must print that list 1 verifies and names the signing
key. Commit the three files in one review and land it before the next
release.

**Rotating the signing key**, planned or after a theft: make a new signing
key ([Signing key](#signing-key)); take the root key out of the password
manager; write `keys.json` with `version` one higher, naming only the new
key (or both, for an overlap); sign it as above; delete the root key
again; replace `internal/buildinfo/minisign.pub` and the environment's
`MINISIGN_SECRET_KEY`; set `SIGNING_KEYS` in `marketing/public/install.sh`
to the list's keys (`go test ./marketing` fails until it matches); land the
review, deploy it (the release refuses a commit gitstack.sh does not run,
so the deploy puts the new install script up first) and cut a patch
release. Every `gs` that runs `gs update` reads the new list first and
stops trusting the old key. The install script stops trusting it too: a
copy of `install.sh` saved before the rotation refuses every new release,
and a `GITSTACK_VERSION` pinned to a release only the old key signed no
longer installs. List both keys for an overlap if pinned installs must
keep working.

## Discord announcements

`cmd/announce` posts the changelog to the community Discord's
#announcements channel through a webhook, so people can read each entry
there in full:

- After a release, the `announce` job posts a "gs X.Y.Z is out. Update
  with `gs update`." header, linked to `/changelog#gs-X.Y.Z`, and the
  entries whose `gs_version` is X.Y.Z. A release with no entries posts
  the header alone, linked to its GitHub release.
- After a deploy of gitstack.sh succeeds, the deploy workflow's last step
  posts a "New on gitstack.sh" header and the entries with `surface: web` that are in
  `changelog/` at the deployed commit but not at the one production ran
  before (`cmd/proddeploy` passes both as step outputs). Entries with
  `surface: both` wait for their gs release, so nothing is posted twice.
  A deploy with no new web entry, a rollback included, posts nothing.

Each entry is a card: its title, linked to its /changelog entry, over its
whole body. Highlights come first and quiet entries last. The body's
images show on the card (up to four, as a gallery), a video becomes a
link to the entry, where it plays, and site links are made absolute. A
body longer than Discord's 4096 characters is cut at a paragraph and
links to the rest. The cards are packed in order into as few messages as
Discord takes (10 embeds and 6000 characters each), posted one after
another. No message can mention anyone. `ConvertBody` in
`cmd/announce/body.go` says what it converts; `go test ./cmd/announce`
fails when a changelog body uses markup it does not handle, such as raw
HTML or footnotes.

The webhook URL is the `DISCORD_RELEASE_WEBHOOK_URL` secret of the
`release` and `gitstack / production` environments. Without it the post
fails the job, even when there is nothing to post. A failed post never
undoes the release or the deploy, but it does turn the run red, so
`mage deploy` reports a failure after a deploy that went through: read
which step failed before rolling anything back.

Preview the messages without posting them, from a checkout (a JSON
array, one element per message):

```sh
go run ./cmd/announce release -version 0.20.0 -dry-run
go run ./cmd/announce deploy -from <production's previous commit> -to <deployed commit> -dry-run
```

`release` reads the changelog compiled in, so check out the released
commit; `deploy` reads both commits from git. To see it in Discord, put a
private channel's webhook URL in a variable of your choosing and name it
with `-webhook-env`:

```sh
PREVIEW_WEBHOOK="$(cat ~/.config/gitstack/discord-preview.url)" \
  go run ./cmd/announce release -version 0.20.0 -webhook-env PREVIEW_WEBHOOK
```

The same command without `-webhook-env`, and the real URL in
`DISCORD_RELEASE_WEBHOOK_URL`, posts by hand after a failed job. When a
job fails partway, the log says which messages went out; rerunning the
job posts those again.

## Dry run

A dry run runs every job from any branch without the `release`
environment and publishes nothing. The checks (`hosted`, `check`,
`pubkey`, `keys`, the existing tag) report but do not stop the run, `tag`
only says what it would tag, `image` builds both platforms and pushes and
signs nothing, `publish` builds a GoReleaser snapshot, `sign`
signs that snapshot's checksums with a key it makes for the run, and
`announce` prints the Discord messages instead of posting them. Pass the
source's `Release` as the version, since `compat` and `compose` refuse
any other:

```sh
gh workflow run release --repo alethi-dev/gitstack --ref <branch> \
  -f version=<Release from internal/buildinfo/release.go> -f dry_run=true
gh run watch --repo alethi-dev/gitstack "$(gh run list --repo alethi-dev/gitstack \
  --workflow release --branch <branch> --limit 1 --json databaseId --jq '.[0].databaseId')"
```

The run passes when `publish` uploads the snapshot's checksums and `sign`
verifies its own signature; the steps the dry run lets fail show what a
real release would have refused.

## If a release fails partway

A version is never reused once anything of it is public.

- Before `tag`: nothing happened. Fix the cause and dispatch again.
- `publish` failed: delete the draft on `gitstack-releases` if one exists
  (`releasetool fresh` refuses any release of the version, draft
  included), then re-run the failed jobs from the run's page.
- `sign` failed: the draft is intact. Re-run the failed jobs; if the
  `.minisig` was already uploaded, delete that asset from the draft first.
- To start over after `tag` instead, delete the draft and the tag
  (`gh api -X DELETE repos/alethi-dev/gitstack/git/refs/tags/vX.Y.Z`) and
  dispatch again.
- Once `sign` has published the release: ship the fix as the next patch
  release.

Distribution work still deferred: WinGet, macOS notarization, and Linux
container install tests.
