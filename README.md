<p align="center">
  <a href="https://gitstack.sh"><img src="docs/assets/readme/banner.svg" alt="GitStack: source control built for agents." width="100%"></a>
</p>

<p align="center">
  <a href="https://gitstack.sh"><b>gitstack.sh</b></a> &nbsp;·&nbsp;
  <a href="https://gitstack.sh/demo?tour=onboarding">Demo</a> &nbsp;·&nbsp;
  <a href="https://gitstack.sh/docs/getting-started">Docs</a> &nbsp;·&nbsp;
  <a href="https://gitstack.sh/changelog">Changelog</a> &nbsp;·&nbsp;
  <a href="https://gitstack.sh/blog/the-rest-of-us">Email updates</a>
</p>

GitStack is source control built for agents. It's an open-source git server with code review, plus a CLI, `gs`, that agents use to build each feature as a stack of small reviews, and the rules you write decide which of those reviews land.

- **Open source, and yours to run.** The server is AGPL-3.0 and `gs` is Apache-2.0, so you can read the code, run your own server with Docker Compose, or use the hosted one at gitstack.sh. Any coding agent that runs shell commands can drive `gs`, and GitStack isn't part of any model vendor's platform.
- **You decide what lands.** The rules live in `.gitstack/policy.star`, a short Starlark script the server runs on every review and land. It says how many approvals each path needs, which paths also need a repo owner's approval, and which CI checks have to pass on the exact commits being landed. A migration or the auth code can wait for an owner to check it by hand, while a docs change lands once its checks pass.
- **Build big with stacks.** A feature is one branch, carved into small reviews that build on each other and land bottom-up, each with its own threads and approvals. The server keeps the stack, so a fix to a review low in it takes one push, since `gs` rebases the reviews above it for the agent. When the bottom review lands, the server restacks the rest.
- **Work without a clone.** `gs repo cat`, `gs repo search` and `gs repo commit` read a repo, search it and commit to it over the API, so an agent can make a small change without cloning the repo first.

When a reviewer asks for a fix in R2, the second of four reviews, the agent runs four commands.

```sh
gs checkout r2                 # move to R2's tip
gs add billing/proration.go
gs amend --no-edit             # gs rebases R3 and R4 onto the fixed R2
gs push                        # R2 revised, R3 and R4 rebased
```

R2's code changed, so it needs a new approval, while R3 and R4 only moved and keep theirs.

## Try it

- [Take the tour](https://gitstack.sh/demo?tour=onboarding) of a demo repo in your browser, without an account.
- [Sign up](https://gitstack.sh/signup) on the hosted server at gitstack.sh, then [install `gs`](#install-gs).
- [Run your own server](#run-your-own-server) on your machine with Docker Compose.
- Get an email when we ship a release or publish a post: sign up at the end of [the launch essay](https://gitstack.sh/blog/the-rest-of-us).

GitStack's own changes are reviewed and landed as stacks at [gitstack.sh/alethi-dev/gitstack](https://gitstack.sh/alethi-dev/gitstack), and [github.com/alethi-dev/gitstack](https://github.com/alethi-dev/gitstack) is a mirror of it. For the reasoning behind the project, read [The AI labs are rebuilding source control. What about the rest of us?](https://gitstack.sh/blog/the-rest-of-us)

## Contents

- [Try it](#try-it): the demo tour, hosted signup, or your own server
- [How it works](#how-it-works): stacks, sticky approvals, landing, GitHub
- [Install gs](#install-gs): install the CLI and land a first stack
- [Run your own server](#run-your-own-server): self-hosting with Docker Compose
- [Architecture](#architecture): what runs where, and inside the server
- [Development](#development): build, test, and change GitStack
- [Contributing](#contributing): lanes, pull requests on the mirror, and the CLA
- [Further reading](#further-reading)
- [Community](#community): the Discord
- [Email updates](#email-updates)
- [License](#license)

## How it works

<p align="center">
  <img src="docs/assets/readme/demo.gif" alt="A terminal session: three commits carved into three reviews, a reviewer comment on R1 fixed with gs amend, a push that revises R1 and rebases R2 and R3, and one submit landing all three." width="100%">
</p>

<p align="center"><sub>Three commits become three reviews. A fix to R1 goes in with <code>gs amend</code>, R2 and R3 keep their approvals, and one submit lands all three.</sub></p>

### One pull request, or a stack

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/pr-vs-stack-dark.svg">
    <img src="docs/assets/readme/pr-vs-stack-light.svg" alt="On the left, one pull request holds four parts of a billing change. The reviewer reads the first part, plan model, closely and skims the other three, including the API part that has a bug in it. On the right, the same change split into a stack of four reviews, R1 to R4, each read by its own reviewer, a person or an agent, at the same time. R1 and R2 have landed, the bug is caught in review on R3, and R4 is still in review." width="100%">
  </picture>
</p>

A coding agent can write a feature's model, service, API and settings page in an afternoon, and one pull request puts all four in front of one reviewer, who tends to read the first file closely and skim the rest. With GitStack you split that branch into a stack of small reviews that build on each other, each with its own threads and approvals. Each review is small enough to read closely, and since the reviews stand on their own, different reviewers (people or agents) can read them at the same time. The bottom of the stack can land while the top is still in review.

### Fix a low review, keep the approvals above it

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/amend-dark.svg">
    <img src="docs/assets/readme/amend-light.svg" alt="A fix to the bottom review, shown two ways. In GitStack, R1 is revised and needs a new LGTM, while R2 and R3 only moved and keep their LGTMs. With a pull request per review, PR 1 gets the fix pushed and needs review, and PR 2 and PR 3 are force-pushed and each get a new head commit." width="100%">
  </picture>
</p>

A reviewer asks for a change in R1. You run `gs checkout r1`, make the fix, and `gs amend`, and `gs` rebases R2 and R3 onto the new R1 for you. When `gs push` sends all three, the server compares each review's own content with its last version. R1's code changed, so it needs a new LGTM, while R2 and R3 only moved and keep theirs.

Tools that build a stack from one pull request per review have to rebase and force-push every branch above the fix, which gives each of those pull requests a new head commit whether its code changed or not. GitStack keeps the stack on one branch, with a manifest recording which commits belong to which review, so it can tell a moved review from a changed one. [GitStack vs GitHub stacked pull requests](https://gitstack.sh/blog/gitstack-vs-github-stacked-pull-requests) walks through the same feature in both.

### Land the bottom while the top is in review

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/land-dark.svg">
    <img src="docs/assets/readme/land-light.svg" alt="A stack of four reviews. R3 and R4 are still in review. gs submit R2 lands R1 and R2: both are approved and checks are green on R2's tip, and each lands on main as one commit, R1 first." width="760">
  </picture>
</p>

`gs submit R2` lands R1 and R2 on `main` as one commit each, in order, while R3 and R4 stay open. The repo's landing policy, `.gitstack/policy.star`, decides what a land needs: how many LGTMs, which paths need which reviewers, and which CI checks must pass. Checks only have to pass on the top review you land, R2 here, so a review in the middle of a stack doesn't need to build on its own. If a required check never ran, the server can start it, and the land waits for it.

### Working alongside GitHub

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/github-sync-dark.svg">
    <img src="docs/assets/readme/github-sync-light.svg" alt="GitStack, the system of record, on the left and GitHub, the mirror, on the right. To GitHub go branches and landed commits on every push and land, and comments, merges and closes, posted as you or as the App. From GitHub, by webhook, come issues and comments, pull requests, which arrive as reviews, CI checks, which can gate a land, and commits made on GitHub directly, such as web edits and bots." width="100%">
  </picture>
</p>

A repo can be linked to a GitHub repo, so people and tools still on GitHub keep working there. GitStack stays the system of record and keeps the mirror current: every branch, every land, and the comments, merges, and closes you make. Issues, pull requests, CI results, and commits made on GitHub directly come back by webhook, and a pull request opened on GitHub shows up as a review. GitStack never opens pull requests of its own on GitHub.

### Words you'll see

| Term | Meaning |
|---|---|
| **Stack** | The ordered list of reviews on a branch, bottom to top. One branch holds one stack; `gs stack` prints it. |
| **Review** | A contiguous slice of commits with a title, threads, and approvals. Ids look like `R12`, numbered per repo. |
| **Patchset** | One version of a review. A push makes a new patchset only for reviews whose slice changed, labeled `revised`, `extended` (commits added), or `rebased` (only the base moved). |
| **Sticky approval** | An LGTM survives a `rebased` patchset and resets on `revised` or `extended`, because only those hold code the reviewer hasn't read. |
| **Manifest** | Each review's tip commit, the source of truth for stack order. The client keeps it in `.gitstack/branch-reviews.json` and the server at `refs/gitstack/branches/<branch>/manifest`; `gs push` moves the branch and the manifest in one atomic push. |
| **Landing policy** | `.gitstack/policy.star` on the default branch, a Starlark script that returns what each review needs to land: LGTMs, an owner's approval for some paths, CI checks. `.gitstack/policy.toml` keeps the settings that aren't rules. See [Writing a landing policy](https://gitstack.sh/docs/writing-a-landing-policy). |
| **Mirror** | An optional link to a GitHub repo, kept current by GitStack. See [Working alongside GitHub](#working-alongside-github). |

## Install gs

Install the CLI from the [releases repo](https://github.com/alethi-dev/gitstack-releases) (Homebrew, Scoop, deb/rpm) or with the install script, then sign in:

```sh
curl -fsSL https://gitstack.sh/install.sh | sh    # or: brew install alethi-dev/tap/gs
gs login
```

If a coding agent writes code in your repos, install the agent skill. It teaches the agent to use `gs` instead of raw git writes, which would bypass the manifest:

```sh
gs skill install ~/.claude/skills/
```

### The daily loop

```sh
gs switch -c add-billing                         # new branch
gs add billing/plan.go && gs commit -m "billing: plan model"
gs add billing/proration.go && gs commit -m "billing: proration"
gs stack --commits                               # numbers the commits c1, c2, ...
gs review create c1 -t "billing: plan model"     # R1 = c1
gs review create -t "billing: proration"         # R2 = the rest; pushes the stack

gs review comments r1 --unresolved               # read feedback
gs checkout r1                                   # move to R1's tip
gs add billing/plan.go && gs amend --no-edit --resolves 01H8
gs push                                          # R1 revised, R2 rebased
gs top                                           # back to the top

gs submit --stack                                # land every review, bottom-up
```

`gs` mirrors git's verbs (`add`, `commit`, `switch`, `push`), and most commands end with a `next:` line naming the step to take, which helps a person back from lunch as much as an agent.

### Commands you'll use most

| Command | What it does |
|---|---|
| `gs status` | Working tree, where HEAD sits in the stack, and any recovery banner. |
| `gs stack` | The stack top to bottom: each review's state, patchset, LGTMs, and open threads. |
| `gs commit` / `gs amend` | Add or replace a commit. Run mid-stack, they rebase the reviews above for you. |
| `gs review create [range] -t "..."` | Carve commits into a review. `c<n>` numbers come from `gs stack --commits`. |
| `gs commit --review -t "..."` | Commit, carve a one-commit review, and push in one step. |
| `gs checkout r<n>` / `gs top` | Move to a review's tip, or back to the top of the stack. |
| `gs push` | Push the branch and manifest atomically. Prints one line per new patchset. |
| `gs sync` | Reconcile with the server and rebase the stack onto a moved base. |
| `gs review split` / `fold` / `reorder` / `retitle` / `abandon` | Restructure the stack. |
| `gs submit [r<n>]` / `gs submit --stack` | Land through a review, or land every review in the stack at once. |
| `gs revert r<n>` | Undo a landed review with a forward revert, as a new stack. |
| `gs cleanup` | Delete a fully landed branch, local and remote. |
| `gs worktree add <branch>` | New branch plus a linked worktree under `.worktrees/`. |
| `gs repo cat` / `search` / `get` / `commit` | Read and change a repo over the API, with no clone. |
| `gs ui` | Open the web console. |

`gs --help` lists every command, `gs help workflow` and `gs help refs` are built-in refreshers, and the [CLI docs](https://gitstack.sh/docs/cli-conventions) cover each area in depth (their source is `marketing/content/docs/`).

### When gs refuses

`gs` is the only write path in a GitStack repo. A raw `git commit`, `git rebase`, or `git push` moves commits the manifest still points at, and the stack goes out of sync. Read-only git (`log`, `diff`, `show`) is fine. When a repo is in a broken state, `gs` refuses destructive commands and prints the fix:

| State | Meaning | Fix |
|---|---|---|
| rebase in progress | A `gs commit` or `gs amend` paused on a conflict. | Resolve, then `gs commit --continue` (or `--abort`). |
| sync in progress | A `gs sync` paused on a conflict with the moved base. | Resolve, `gs add` the files, then `gs sync --continue` (or `--abort`). |
| last push rejected | The server refused your last `gs push`. | `gs sync` |
| manifest diverged | Someone else pushed since you last synced. | `gs sync` |
| HEAD not at a review tip | Committing here would split a review. | `gs top` |

The files `gs` keeps under `.gitstack/` are listed in [metadata-files.md](docs/operations/metadata-files.md).

## Run your own server

`compose.yaml` runs the server image beside Postgres 17, with git packs in a folder on the `gitstack-data` volume. To try it on your machine, download it, put the two required values in a `.env` beside it, and start it:

```sh
mkdir gitstack && cd gitstack
curl -fsSLO https://raw.githubusercontent.com/alethi-dev/gitstack/main/compose.yaml
printf 'GITSTACK_PUBLIC_URL=http://localhost:8080\nGITSTACK_SECRET_KEY=%s\n' \
  "$(openssl rand -base64 32)" > .env
docker compose up -d
docker compose logs gitstack | grep "setup token"   # claim the server at /setup with this token
```

Open `http://localhost:8080`, enter the token, pick a handle, and create a passkey. That account is the server's admin. Then point `gs` at it with `gs login --profile local --server http://localhost:8080`.

Generate the secret key once and keep it, because it seals the GitHub credentials the server stores, and a server with a new key can't decrypt them. The root `Dockerfile` builds the same image from source. It builds the UI with Bun, embeds it and the site content into `gitstack-server`, and copies only the Go binaries into a Debian slim image. The health check is `GET /api/v1/health`.

| Setting | What it does |
|---|---|
| `GITSTACK_SECRET_KEY` | Required. Signs sessions and encrypts stored credentials. |
| `GITSTACK_DATABASE_URL` | Required. The Postgres for refs, review data, and the app tables. |
| `GITSTACK_OBJSTORE` | Where packs go: `file:///abs/path`, or `s3://bucket/prefix/` with the usual `AWS_*` variables. |
| `GITSTACK_PUBLIC_URL` | The address people reach the server at. On https with a domain name, or `http://localhost`, it turns on passkeys. |
| `GITSTACK_GH_CLIENT_ID`, `GITSTACK_GH_CLIENT_SECRET` | GitHub sign-in, optional. |
| `GITSTACK_OIDC_ISSUER`, `GITSTACK_OIDC_CLIENT_ID` | One OIDC provider, optional. |

A server needs at least one sign-in method (passkeys, GitHub, or OIDC) and refuses to start with none; `gitstack-server check-config` lists the methods it would offer. Every other variable is optional and documented in `.env.example` and [production.md](docs/operations/production.md), including GitHub App import and mirroring ([github-app.md](docs/operations/github-app.md)), outbound email, and size limits.

Run one server per database. Every repo write takes a lease in Postgres, so a deploy that starts the new server before stopping the old one is safe, but running two all the time is not supported yet. When the server needs more room, give it more CPU, memory, or disk. The [self-hosting docs](https://gitstack.sh/docs/self-hosting) cover a first install, HTTPS, backups, and upgrades, and [production.md](docs/operations/production.md) is the operator reference.

## Architecture

### What runs where

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/system-dark.svg">
    <img src="docs/assets/readme/system-light.svg" alt="People using the gs CLI, coding agents using the gs CLI and JSON API, and browsers using the web console all talk to gitstack-server, one Go process. The server talks both ways with an optional GitHub mirror and with CI (Buildkite or a webhook). It keeps its data in Postgres (refs, reviews, accounts), a local repo cache that can be thrown away, and an object store holding git packs in a bucket or folder." width="100%">
  </picture>
</p>

People, agents, and browsers all talk to one server process. `gs` pushes and fetches over git smart HTTP and sends its other commands to the JSON API, agents use the same two, and the browser loads server-rendered pages that update live over server-sent events.

The server keeps its data in the storage core ([storage.md](docs/operations/storage.md)). Postgres holds every repo's refs, the record of its packs, the review data (reviews, comments, approvals, land journals), and the app tables (users, sessions, access grants, orgs, billing, linked GitHub issues and checks). Git packs live in an object store, an S3-compatible bucket or a folder. Each server keeps a cache of each repo on its own disk, which it can delete at any time and fill again from Postgres and the object store.

A plain `git clone` carries code and branches but no review history, which `gs`, the web console, and the API read from the server.

GitHub and CI are optional ([Working alongside GitHub](#working-alongside-github)). CI can run on GitHub Actions through the mirror, on Buildkite, or on any builder that answers a webhook.

### Inside the server

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/server-dark.svg">
    <img src="docs/assets/readme/server-light.svg" alt="gitstack-server in four layers, one lane per kind of request. Page loads go from the browser to Pages, through the Reads, Diffs and Search operations, to repo reads on the git side and the repo cache. git push and fetch go from the gs CLI to the git transport, through the Transport operation, to a git subprocess and the repo cache. JSON API calls from gs and agents go to the JSON API, through the Reviews and Land operations, to the review engine and Postgres. In the left lane, hooks on the git side call back up through the Callbacks interface to gitcallbacks on the app side, which publishes events to the browser over SSE. The app side also keeps its own tables in Postgres." width="100%">
  </picture>
</p>

The `gitserver` contract, the dashed layer in the middle, splits the server in two.

- **The app side** (`internal/server/**`, `ui/server`) serves pages, the JSON API, git transport routes, and webhooks. It reaches a repository only through the operations in `internal/server/gitserver` (Reads, Diffs, Search, Transport, Reviews, Land, and a few more), which name a repo by its id and pass plain data. `mage lint` fails if app code imports a git-side package.
- **The git side** (`internal/server/gitserver/local`) owns every repo. It runs git, and the review engine (patchsets, policy, landing) lives here. Every write goes through subprocess `git`; go-git is used only for reads.
- **Callbacks** run the other way. When the git side needs a decision mid-push or mid-land, such as whether a push is allowed or a land meets the policy, its hooks ask the app side through `gitcallbacks`, which also publishes the events that reach open browser tabs over SSE.

### Three binaries

| Binary | Source | What it is |
|---|---|---|
| `gs` | `cmd/gs`, `internal/gs/*` | The CLI. It shells out to git for every write and talks to the server over git smart HTTP and the JSON API. |
| `gitstack-server` | `cmd/gitstack-server` | The server: git transport, JSON API, web console, public site, and GitHub webhooks in one process. |
| `gsadmin` | `cmd/gsadmin`, `internal/gsadmin/*` | The operator CLI, with read-only views into repo, server, and identity state and the error history. |

### Directory map

| Path | What's there |
|---|---|
| `cmd/` | Entry points for `gs`, `gitstack-server`, and `gsadmin`. |
| `internal/gs/` | CLI commands. `internal/gs/skill/gitstack.md` is the agent skill that `gs skill install` writes. |
| `internal/manifest/` | The branch manifest, shared by client and server. |
| `internal/server/gitserver/` | The `gitserver` contract, and in `local/` the git side that implements it. |
| `internal/server/review/` | The review model: patchset classification, diff mapping, landing, policy. |
| `internal/storage/` | The storage core: refs in Postgres, packs in the object store, the repo cache. |
| `internal/server/httpapi/` | JSON API, git smart HTTP, webhooks. |
| `internal/server/identity/` | Sign-in, authorization, sessions, users. |
| `internal/server/github*/` | GitHub App access, import, mirroring, and the inbound issue, pull request, and check sync. |
| `internal/server/db/` | The app tables on Postgres: goose migrations, sqlc queries, the pools. |
| `internal/server/nodes/` | Dependency wiring with [graft](https://github.com/grindlemire/graft). |
| `ui/server/`, `ui/views/`, `ui/components/` | Page handlers and templ templates. |
| `ui/widgets/` | Solid islands for the interactive parts. |
| `ui/styles/` | Tailwind v4 sources and tokens. |
| `marketing/` | Site content: docs and blog markdown, the installer, share cards. |
| `changelog/` | User-facing release notes, shown at `/changelog`. |
| `magefiles/` | The `mage` task runner (its own Go module). |
| `test/integration/` | End-to-end tests that start a server and drive it with `gs` and git. |
| `docs/` | Design docs, operations runbooks, API references. |

The CLI and server are Go, with `urfave/cli/v3` for commands and Postgres through pgx, goose, and sqlc. Pages are server-rendered [templ](https://templ.guide) with htmx, interactive widgets are Solid islands, styles are Tailwind v4, and Bun with Vite builds the frontend.

## Development

`AGENTS.md` is the source of truth for project conventions, and coding agents read it too. [CONTRIBUTING.md](CONTRIBUTING.md) covers the review workflow and dependency policy.

### Prerequisites

- **Go**, at the version in `go.mod`'s `toolchain` line (the `go` command downloads it).
- **Bun**, at the version pinned in `ui/package.json`.
- **mage**, from `go install github.com/magefile/mage@latest`.
- **Docker** (Colima or Docker Desktop). The sandbox, the dev server, and the tests run Postgres 17 in a container, which `mage db up` starts.
- **git**, and the `gs` CLI to commit and push your changes.
- **mkcert** (optional). After `brew install mkcert && mkcert -install`, the sandbox serves HTTPS with a locally trusted certificate.

### First run

```sh
gs clone alethi-dev/gitstack && cd gitstack
(cd ui && bun install --frozen-lockfile)
mage sandbox up                     # build, start a server, seed users and a repo
```

`mage sandbox up` prints a login URL and seeds a repo with a two-review stack and three users: `dev` (owner), `dev2` (writer), and `dev3` (reader). Run `gs` against it as any of them:

```sh
./dev/sandbox/gs stack              # as dev
./dev/sandbox/gs-as dev2 stack      # as dev2
```

Each worktree gets its own sandbox state under `dev/sandbox/` and its own port, so several can run at once. `mage sandbox reload` rebuilds and restarts while keeping state, `mage sandbox reset` starts fresh, and `mage sandbox destroy` removes it.

### Connect a local server to GitHub

The sandbox stands in for GitHub with a fake built into the server, so imports, mirroring, and GitHub sign-in work with nothing to set up. To try them against GitHub itself, run the dev server, `mage dev up`, with a GitHub OAuth app and a GitHub App of your own. It runs beside the sandbox on its own port and keeps its state between restarts.

1. **Copy the settings template.** `cp .env.local.github.example .env.local.github`, then set `GITSTACK_SECRET_KEY` to the output of `openssl rand -base64 32`. The steps below fill in the rest, and every URL uses the port in `GITSTACK_LISTEN` (8080 in the template).
2. **Make a webhook channel.** GitHub can't reach `127.0.0.1`, so its webhooks go through [smee.io](https://smee.io). Open https://smee.io/new and put the channel's URL in `GITSTACK_DEV_SMEE_URL`. `mage dev up` runs the smee client (`smee` if it's installed, else `npx smee-client`), which forwards each delivery to `/hooks/github`.
3. **Create an OAuth app for sign-in.** On GitHub, open Settings, Developer settings, OAuth Apps, New OAuth App. Use `http://127.0.0.1:8080` as the homepage and `http://127.0.0.1:8080/auth/github/callback` as the callback URL. Put its client ID and a new client secret in `GITSTACK_GH_CLIENT_ID` and `GITSTACK_GH_CLIENT_SECRET`.
4. **Create a GitHub App for repos.** Open Developer settings, GitHub Apps, New GitHub App:
   - Callback URL: `http://127.0.0.1:8080/github/app/user/callback`
   - Setup URL: `http://127.0.0.1:8080/github/install/callback`
   - Webhook URL: your smee channel, with a secret from `openssl rand -hex 32` that also goes in `GITSTACK_GH_APP_WEBHOOK_SECRET`
   - Permissions and events: the ones listed below

   Then copy the App's ID, its slug (the last part of its URL), and its client ID into the file, generate a client secret for `GITSTACK_GH_APP_CLIENT_SECRET`, and generate a private key, saved as `.secrets/github-app.pem`. Install the App on the account or repos you want to try.
5. **Start it.** Run `mage dev up`, open the address it prints, and sign in with GitHub. Point `gs` at it with `gs login --profile dev --server http://127.0.0.1:8080`, then bring a repo over with `gs repo import github <owner>/<repo>`.

<details>
<summary>GitHub App permissions and events</summary>

These match the App the server registers for itself on a self-host (`internal/server/githubapp/manifest.go`); [github-app.md](docs/operations/github-app.md) says what each one is for.

| Permission | Access |
|---|---|
| Repository: Contents, Administration, Workflows, Issues, Pull requests, Actions | Read and write |
| Repository: Metadata, Checks, Commit statuses | Read |
| Organization: Members | Read |
| Account: Email addresses | Read |

Events: Issues, Issue comment, Pull request, Pull request review, Pull request review comment, Check run, Check suite, Status, Push, Repository ruleset, Branch protection rule, Branch protection configuration, Organization.

</details>

`mage dev reload` rebuilds and restarts, `mage dev logs` follows the server's log, and `mage dev down` stops it.

### Checks

```sh
mage build                          # templ generate, UI bundle, Go binaries
mage test                           # Go unit tests (capped parallelism)
mage test unit ./internal/<pkg>/... # one package while iterating
mage test integration               # end-to-end suite, a few minutes
mage ui test                        # Go UI tests and vitest
mage ui e2e                         # Playwright (first: cd ui && bunx playwright install chromium)
mage lint                           # golangci-lint, magefiles vet, TS format, CSS scope, TS typecheck
./test/docker-smoke.sh              # production image boots healthy as non-root
```

The integration suite is the main proof that the product still works, so run it for anything touching server or CLI behavior. Prefer `mage test` over bare `go test`, because it skips git's fsync and hides your `~/.gitconfig` the way CI does. CI runs the browser suite only on `main`, where a failure keeps that commit from deploying, so run `mage ui e2e` once before landing.

### Generated files

| Edit this | Not this | Regenerate with |
|---|---|---|
| `*.templ` | `*_templ.go` | `go tool templ generate` |
| `internal/server/db/queries/*.sql`, migrations | `internal/server/db/*.sql.go` | `go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.30.0 generate -f internal/server/db/sqlc.yaml` |
| `ui/styles/app.css` | `ui/static/css/app.css` (gitignored) | `cd ui && bun run build:css` |
| `docs/assets/readme/diagrams/*.go` | `docs/assets/readme/*.svg` | `cd docs/assets/readme/diagrams && go run .` |
| `docs/assets/readme/banner/generate.mjs` | `docs/assets/readme/banner.svg` | `node docs/assets/readme/banner/generate.mjs` |

Generated files are committed, and CI fails when the generated Go files drift.

### Making a change

Changes are stacks of small reviews, one idea each, with titles that say what the review does (`billing: proration service`, not `part 2`). Work in a linked worktree so you don't collide with other work in the main checkout:

```sh
gs worktree add my-change && cd .worktrees/my-change
# edit, then commit in steps
gs add <files> && gs commit -m "area: what this step does"
gs review create -t "area: what the review does"
```

A change users will notice (a new page, control, CLI flag, or a fix to something they could hit) gets an entry in `changelog/`. The format and its rules are in `changelog/changelog.go`.

## Contributing

GitStack is developed on GitStack, and it takes changes from anyone. Clone the repo with `gs clone alethi-dev/gitstack`, commit on a branch, and run `gs submit`. Without write access to the repo, your stack goes to your own lane (`@you/branch`), where a maintainer reviews and lands it. You can also open a pull request on the [GitHub mirror](https://github.com/alethi-dev/gitstack), which GitStack imports as a stack.

Before your first change lands, you agree to the Contributor License Agreement in [CLA.md](CLA.md), on the review page `gs submit` prints or with `gs cla agree`. [CONTRIBUTING.md](CONTRIBUTING.md) covers setup, the commit email the CLA checks, and the dependency policy, and [Contributing through a lane](https://gitstack.sh/docs/contributing-through-a-lane) covers lanes in detail.

## Further reading

- **[docs/operations/](docs/operations/)** covers running the server: [production.md](docs/operations/production.md) (topology, config, upgrades, rollback), [storage.md](docs/operations/storage.md), [backup-and-recovery.md](docs/operations/backup-and-recovery.md), [reverse-proxy.md](docs/operations/reverse-proxy.md), [sign-in.md](docs/operations/sign-in.md), [oidc.md](docs/operations/oidc.md), [account-recovery.md](docs/operations/account-recovery.md), [github-app.md](docs/operations/github-app.md), [landing-policy.md](docs/operations/landing-policy.md), [required-checks.md](docs/operations/required-checks.md), [metadata-files.md](docs/operations/metadata-files.md), [releasing.md](docs/operations/releasing.md).
- **[docs/design/](docs/design/)** holds dated design docs. Start with [scale-out](docs/design/2026-09-30-scale-out.md) for the app and git-side split and [cloud storage](docs/design/2026-10-17-cloud-storage.md) for the storage core.
- **[docs/api/](docs/api/)** has the API error codes, the capabilities table, and endpoint references.
- **[ui/README.md](ui/README.md)** and **[marketing/README.md](marketing/README.md)** cover the frontend and the site.
- **[SECURITY.md](SECURITY.md)** says how to report a vulnerability.

## Community

Ask questions, share ideas, and show what you built in the [GitStack Discord](https://discord.gg/gWTw4H7raW). Report security problems by email, as [SECURITY.md](SECURITY.md) says, not in Discord.

## Email updates

To hear about new releases and posts, sign up in the box at the end of [the launch essay](https://gitstack.sh/blog/the-rest-of-us). The blog also has an [RSS feed](https://gitstack.sh/blog/rss.xml).

## License

The GitStack server is AGPL-3.0 and `gs` is Apache-2.0; [LICENSING.md](LICENSING.md) says which code is which, and [TRADEMARKS.md](TRADEMARKS.md) covers the GitStack name. `gs` releases are published through [alethi-dev/gitstack-releases](https://github.com/alethi-dev/gitstack-releases).
