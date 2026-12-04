# GitHub App setup

GitStack talks to GitHub through two credentials. A GitHub OAuth app signs
people in, and a GitHub App imports repositories, mirrors them, and syncs
issues, pull requests, and CI checks between the two sides. The full
environment surface, with defaults, is in `.env.example`, and the rest of
the server configuration is in [production.md](production.md).

On a self-host, an admin can make the App instead: Admin, Server, Create
GitHub App registers one from a manifest built in code
(`internal/server/githubapp/manifest.go`, the permissions and events below),
on the admin's account or an organization, and stores its credentials in
the database, sealed under `GITSTACK_SECRET_KEY`. That App's OAuth client is
also GitHub sign-in's. It needs `GITSTACK_PUBLIC_URL` at a public address
GitHub can reach, and takes effect without a restart. Env variables, when
set, win over it, so this page is for an App made by hand or the hosted
service; keep its lists in step with the manifest.

The local sandbox needs none of this. `mage sandbox up` sets
`GITSTACK_GH_APP_MODE=local` and serves imports and mirror pushes from bare
repos under `dev/sandbox/github/`. Its GitHub sign-in is a stand-in for
the OAuth app, served by the server itself (`GITSTACK_GH_OAUTH_MODE=local`,
which the server refuses without `GITSTACK_DEV_AUTH`); AGENTS.md describes
its account picker.

## Sign-in (OAuth app)

```
GITSTACK_GH_CLIENT_ID=<github-oauth-client-id>
GITSTACK_GH_CLIENT_SECRET=<github-oauth-client-secret>
GITSTACK_GH_CALLBACK_URL=https://<domain>/auth/github/callback
```

GitHub is one sign-in method among passkeys and an OIDC provider; a server
needs at least one. See [sign-in.md](sign-in.md).

## Import and mirroring (GitHub App)

```
GITSTACK_GH_APP_MODE=github
GITSTACK_GH_APP_ID=<numeric-app-id>
GITSTACK_GH_APP_SLUG=<app-slug>
GITSTACK_GH_APP_PRIVATE_KEY_FILE=<path-to-pem>   # or GITSTACK_GH_APP_PRIVATE_KEY=<pem>
```

Set the App's setup callback to `https://<domain>/github/install/callback`
and give it these permissions:

- **Repository**: Metadata read, Contents read/write, Administration
  read/write, and Workflows read/write. GitHub refuses a mirror push that
  changes files under `.github/workflows/` unless the App has Workflows
  write.
- **Organization**: Members read. GitStack uses it to read a user's role
  in a GitHub org, with that user's own GitHub authorization. Only an
  admin of the GitHub org (GitHub's `admin` role, an org owner in GitHub's
  settings) joins its GitStack org on their own: when they connect GitHub,
  install the App, or import one of its repos. A plain member of the
  GitHub org is not joined, because
  every GitStack org member can write to every repo of the org, which the
  GitHub org's base permission and teams may not allow; an org owner or
  admin on GitStack adds them by handle. A membership GitHub gave is taken
  away again when GitHub says the person left the GitHub org or is no
  longer an admin of it: when they next connect GitHub, install the App or
  import, and in an hourly sweep that reads the GitHub org's member list
  through the App installation. Someone who leaves the GitHub org also
  loses it right away on the `organization` webhook. Only a
  definite answer removes anyone; an outage or a lapsed authorization
  keeps the membership. GitHub never removes the org's owners, a member an
  org owner or admin added by hand, or one whose role they changed.
  Without this permission nobody joins or creates an org namespace
  automatically, though org owners and admins can still add members by
  handle.
- **Account**: Email addresses read. Connecting a first GitHub account
  also makes it the account's GitHub sign-in, and GitStack then stores the
  account's verified emails, as a GitHub sign-in does. Without this
  permission it stores only the public email, and the rest wait for the
  first GitHub sign-in.

## Creating GitHub repositories from GitStack

`gs init --github` and `gs repo create --github` create the GitHub side
with the user's authorization, which needs the App's client credentials and
user callback:

```
GITSTACK_GH_APP_CLIENT_ID=<github-app-client-id>
GITSTACK_GH_APP_CLIENT_SECRET=<github-app-client-secret>
GITSTACK_GH_APP_USER_CALLBACK_URL=https://<domain>/github/app/user/callback
```

## Issues, pull requests, and CI status

Issue sync, CI badges, write-back from GitStack to GitHub, and reverting a
land that broke the default branch need five more permissions on top of the
ones above:

- Issues read/write, for issue sync and for comments and closes written
  back from GitStack.
- Pull requests read/write, for PR sync and for PR comment, merge, and close
  write-back.
- Checks read, for `check_run` and `check_suite`.
- Commit statuses read, for legacy `status` events.
- Actions read/write, so the server can re-run a failed GitHub Actions job
  once before it reverts a land that turned the default branch red, and to
  tell a fork's GitHub Actions runs from the repository's own. Without
  it, such a land is only reported (see [landing-policy.md](landing-policy.md)),
  and every GitHub Actions check run counts as a fork's, so a required
  check that GitHub Actions reports never passes and each land needs an
  owner's `--skip-checks`. That holds until the installation owner accepts
  the new permission, and for an installation that grants Actions read only.

Adding permissions puts each existing installation into a "review and accept
new permissions" state. The installation owner approves it once, and the new
scopes take effect without a reinstall.

Then subscribe the App to these webhook events:

- `issues`, `issue_comment`, `pull_request`, `pull_request_review`,
  `pull_request_review_comment`
- `check_run`, `check_suite`, `status`
- `push`, which keeps GitStack's default branch current with commits made on
  GitHub directly (a CMS, a web edit) and follows branches deleted there.
  GitStack recognizes the echoes of its own pushes and skips them.
- `repository_ruleset`, `branch_protection_rule`, and
  `branch_protection_configuration` (all three need Administration read), so
  the branch protection warning on a repo's home page follows a rule change
  on GitHub right away instead of up to 15 minutes later.
- `organization` (needs Members read), so a member who leaves a GitHub org
  loses the GitStack org membership GitHub gave them right away; a demotion
  is caught by the hourly sweep. An App created before this event was
  added needs it ticked under "Subscribe to events" in its settings; the
  installations need not accept anything new, since the Members permission
  is already theirs.

- `repository` (needs only Metadata read), so a repository renamed or
  transferred on GitHub is followed: the GitStack repo's link takes the
  repository's new owner and name, found by its id. Without it the 6-hourly
  stats poll, which reads the repository by its id, catches the rename. An
  App created before this event was added needs it ticked under "Subscribe
  to events"; the installations need not accept anything new.

PR conversation comments arrive on `issue_comment`, so they need no event or
config key of their own.

Point the App's webhook URL at `https://<domain>/hooks/github` and set the
secret:

```
GITSTACK_GH_APP_WEBHOOK_SECRET=<github-app-webhook-secret>
```

Comments, replies, merges and closes that GitStack writes to GitHub post
as the GitStack App (a bot account) by default. A user who connects GitHub
and turns on "Post to GitHub as me" in settings posts as themselves through
their GitHub user token, and their land commits name them as the author. If
that token lapses, GitStack asks them to reconnect instead of posting as
the bot.

## Public repositories that take contributions

A public repository takes changes through contributors' lanes, and the App
closes pull requests opened on its GitHub mirror with a comment pointing to
them. Keep GitHub from bypassing GitStack's review, landing policy and CLA:
add a `CONTRIBUTING.md`, let only the App push the default branch with a
ruleset, keep deploy secrets in GitHub Environments limited to protected
branches, and set the default workflow permissions to read-only. The
maintainers' guide at `/docs/taking-contributions` on the site has the
`CONTRIBUTING.md` text and the ruleset to import.
