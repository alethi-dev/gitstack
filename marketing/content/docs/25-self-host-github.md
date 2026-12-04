---
title: Connect GitHub
description: Create the GitStack GitHub App from Admin, Server or bring your own, then import repos, mirror them to GitHub, gate lands on GitHub checks and sign people in with GitHub.
section: self-host
slug: self-host-github
date: 2026-11-15
tags: [self-hosting, github, mirroring]
draft: true
---

# Connect GitHub

This page is for an admin who wants the server to work with GitHub, which
is optional. Without it, repos live on your server alone and people sign in
with passkeys or OIDC. Connecting a GitHub App adds:

- **Mirroring.** GitStack pushes each repo's branches to a linked GitHub
  repo, so GitHub Actions and anything else reading GitHub keep working.
- **Imports.** People bring an existing GitHub repo over, issues and pull
  requests included.
- **Checks.** GitHub reports CI results back, and a repo's landing policy can
  require them before a land.
- **Sign in with GitHub**, through the App's own OAuth client.

## Before you connect

GitHub sends webhooks and sign-ins back to `GITSTACK_PUBLIC_URL`, so it has
to be a domain name GitHub can reach. While it is `localhost` (or a name
under `.localhost`), an IP address, or unset, Admin, Server shows the GitHub
App as Unavailable, with "GitHub can only reach this server at a public
address. Set GITSTACK_PUBLIC_URL to it and restart."

The server checks only the name, so a name that resolves on your network
alone passes and webhooks still never arrive. With Tailscale, use
`tailscale funnel`, which puts the server on the internet, since
`tailscale serve` keeps it on your tailnet
([HTTPS and proxies](/docs/self-host-https)). Use https for the URL too,
since passkeys on that host need it.

Your proxy has to pass `POST /hooks/github` through to the server. The
server reads at most 5 MiB of a delivery.

## Create the App

1. Open Admin, Server and find GitHub.
2. Under Owner, pick Your account or Organization, and type the
   organization's name for the second.
3. Choose Continue on GitHub. The server sends GitHub a manifest describing
   the App, and GitHub opens its page for creating one on that owner.
4. Create the App on GitHub. GitHub sends you back to "GitHub made the App",
   which names the App and its owner.
5. Check the owner, then choose Use this App.

The App is live at once, with no restart. Its name is `GitStack <your
host>`, cut to the 34 characters GitHub allows. The server stores its ID,
private key, client secret and webhook secret in Postgres, sealed under
`GITSTACK_SECRET_KEY`, so keep that key with your backups
([The secret key](/docs/self-host-backups#the-secret-key)).

Between Continue on GitHub and Use this App, the server holds the step in
memory for an hour, tied to your session. A restart in between, or a
different browser, means starting from step 1. With more than one server
running behind a load balancer, only the server that started the step
knows it, so create the App with one server running, or with sticky
routing that sends your browser to the same server each time.

The manifest makes a private App. GitHub lets a private App be installed
only on the account that owns it, so pick as the owner the account or
organization that holds the repos you will mirror.

To stop, choose Disconnect. Mirroring and GitHub sign-in stop, and the App
stays on GitHub until you delete it there.

## What the App asks for

The manifest requests these permissions:

| Permission | Access | Used for |
| --- | --- | --- |
| Metadata | Read | Every App has it. Also reads a branch's rulesets. |
| Contents | Read and write | Imports, and pushing branches to the mirror. |
| Administration | Read and write | Creating the GitHub side of a `--github` repo, and reading classic branch protection. |
| Workflows | Read and write | Mirror pushes that change files under `.github/workflows/`, which GitHub refuses without it. |
| Issues | Read and write | Issue sync, and comments and closes written back from GitStack. |
| Pull requests | Read and write | Importing pull requests as reviews, and comments, merges and closes written back. |
| Checks | Read | Check results for the landing gate. |
| Commit statuses | Read | Results from CI that reports commit statuses. |
| Actions | Read and write | Re-running a failed job once before reverting a land that turned the default branch red. |
| Members (organization) | Read | Reading a person's role in a GitHub organization. Admins of the GitHub organization join its GitStack organization when they connect GitHub, and leave it when they leave the GitHub organization or stop being an admin of it; org owners and admins on GitStack add everyone else. |
| Email addresses (account) | Read | Storing a person's verified emails when they connect GitHub, so their commits count as theirs. |

It subscribes to these webhook events:

| Events | Used for |
| --- | --- |
| `issues`, `issue_comment` | Issue sync, and conversation comments on pull requests. |
| `pull_request`, `pull_request_review`, `pull_request_review_comment` | Pull request sync. |
| `check_run`, `check_suite`, `status` | CI results. |
| `push` | Following commits and branch deletions made on GitHub directly. GitStack skips the echoes of its own pushes. |
| `repository_ruleset`, `branch_protection_rule`, `branch_protection_configuration` | Refreshing the branch protection warning when a rule changes on GitHub. |
| `organization` | Removing a member from a GitStack organization right away when they leave the GitHub organization. A demotion is caught by the hourly sweep. |

GitHub also sends every App its installation events, which tell the server
when an installation or its repos change.

The manifest sets the App's URLs from `GITSTACK_PUBLIC_URL`:

| URL | Path |
| --- | --- |
| Webhook | `/hooks/github` |
| Callback URLs | `/auth/github/callback` (sign-in) and `/github/app/user/callback` (connecting a GitHub account) |
| Setup URL | `/github/install/callback` |

When you move the server to another domain, the App keeps the URLs it was
made with. Change them in the App's settings on GitHub.

## Bring your own App

Instead of creating the App from Admin, Server, you can configure one by
environment variables. When they are set, they decide, and the page shows
the App as "Set by GITSTACK_GH_APP_*" with Connect turned off, and changes
need a restart.

| Variable | Default | Meaning |
| --- | --- | --- |
| `GITSTACK_GH_APP_ID` | | The App's numeric ID. Setting the ID, the slug or a key turns the App on, and then the ID, the slug and a key are all required. |
| `GITSTACK_GH_APP_SLUG` | | The short name in the App's URL (`github.com/apps/<slug>`). |
| `GITSTACK_GH_APP_PRIVATE_KEY` | | The App's private key, PEM. |
| `GITSTACK_GH_APP_PRIVATE_KEY_FILE` | | A path to the PEM, in place of the variable above. |
| `GITSTACK_GH_APP_WEBHOOK_SECRET` | | The App's webhook secret. Without it the server answers deliveries with 503 `github_inbound_disabled`. |
| `GITSTACK_GH_APP_CLIENT_ID` | | The App's client ID, for connecting a person's GitHub account (imports, `--github` repos). |
| `GITSTACK_GH_APP_CLIENT_SECRET` | | The App's client secret. |
| `GITSTACK_GH_APP_SETUP_URL` | `<public URL>/github/install/callback` | Where GitHub returns after an install. |
| `GITSTACK_GH_APP_USER_CALLBACK_URL` | `<public URL>/github/app/user/callback` | Where GitHub returns after a person authorizes the App. |

On GitHub, give the App the permissions and events in the tables above,
point its webhook at `https://git.example.com/hooks/github` with the same
secret, and register the callback and setup URLs.

GitHub sign-in is separate in this setup. Set `GITSTACK_GH_CLIENT_ID` and
`GITSTACK_GH_CLIENT_SECRET` to an OAuth app's credentials, or to the App's
own client ID and secret when the App lists `/auth/github/callback` among
its callback URLs, as the manifest's App does. The sign-in variables are
covered in [Claim the server and sign in](/docs/self-host-sign-in#github).

## Install the App on repos

The App reaches only the repos it is installed on. Signed in to GitStack,
open `https://git.example.com/github/install/start`, which sends you to the
App's install page on GitHub, and pick the repositories. GitHub then returns
you to the server. The Import from GitHub page walks a person through the
same install when the App can see none of their accounts.

When you add permissions to the App in its settings on GitHub, GitHub puts
each installation into a "review and accept new permissions" state. The
installation's owner accepts once on GitHub, with no reinstall.

## Import a repo

Import from GitHub, on the dashboard, opens a page (`/-/import/github`)
where a person connects their GitHub account, chooses repositories from
every account the App can see, and imports them as a batch. From the CLI,
`gs repo import github <owner>/<repo>` imports one, and
`gs repo create --github` makes a new repo on both sides. A repo already
on GitStack gets a new GitHub mirror with `gs repo mirror-github`, or Mirror
to GitHub on its settings page. All three are in
[Repos & auth](/docs/repo-lifecycle#gs-repo-import-github).

An imported repo stays linked to its GitHub repo as a mirror, and GitStack
becomes the place its changes land.

## What GitHub sees

- **Branches.** GitStack pushes the default branch after each land, and each
  stack's branch at the tip of its top review, through a queue that retries.
  GitHub runs CI on a branch's head, so a lower review of a stack is tested
  only when GitStack pushes its tip to `gitstack/ci/<review-id>`, on
  request. A contributor's lane reaches GitHub only when a land asks for its
  checks.
- **Pull requests.** GitStack does not open pull requests on GitHub. The
  ones people open there are imported as reviews, unless the repo's policy
  closes them
  ([Keep the GitHub mirror honest](/docs/taking-contributions#keep-the-github-mirror-honest)).
- **Comments and merges** GitStack writes back post as the App's bot
  account. A person who turns on Post to GitHub as me in Settings posts as
  themselves.
- **Commits made on GitHub** come back through the `push` webhook. A
  background poll also re-syncs each linked repo, every 15 minutes while
  the repo is active and at least hourly while it is quiet, to catch a
  webhook GitHub dropped.

`gs repo mirror-status` shows each branch's state against GitHub, and
`gs repo resync-github` and `gs repo pull-github` settle a branch that
differs ([Repos & auth](/docs/repo-lifecycle#gs-repo-mirror-status)).

A GitHub rule that refuses direct pushes to the default branch (required
pull requests, required status checks, a merge queue) refuses every land's
mirror push, because a land makes new commits that GitHub has no pull
request or checks for. Add the App to each ruleset's bypass list, or turn
the rule off and require the same checks in GitStack. The repo's home page
and its settings page warn about such rules before the first land.

## Checks

GitHub reports results to GitStack by webhook, for the commits GitStack
pushed. To gate landing on them, a repo lists the check names it requires in
the `[checks]` table of its `.gitstack/policy.toml`
([.gitstack/policy.toml](/docs/configuration-and-files#gitstackpolicytoml)).
A land is refused until those checks pass on the exact commit at the top of
what it lands, and `gs submit` waits for them.

CI has to run on pushes to the mirrored branches, since a workflow that
runs only for pull requests never reports on them. Alternatively, set
`dispatch` in `[checks]` to a workflow GitStack starts when it needs the
checks. When a land turns a required check red on the default branch,
GitStack re-runs the failed jobs once, and reverts the land when they fail
again. The re-run needs the Actions permission
([When a land breaks the branch](/docs/landing-and-cleanup#when-a-land-breaks-the-branch)).

`gsadmin webhooks stats` shows recent deliveries by event and status, with
the failure reasons, when results stop arriving.

## Sign in with GitHub

Once the App is connected, the sign-in page offers Sign in with GitHub.
Signing up that way follows the server's signup mode like any other method
([Who can sign up](/docs/self-host-sign-in#who-can-sign-up)). Someone with
an account adds GitHub in Settings, Sign-in methods, and connecting a first
GitHub account for imports adds it as a sign-in method too.

## Security

GitHub runs a pushed tree's own workflow files with your repository's
secrets, and GitStack pushes every stack's branch. Keep deploy secrets in
GitHub Environments limited to protected branches, and set the default
workflow permissions to read-only.

The App can write contents, workflows and settings on every repo it is
installed on. When you install it, choose Only select repositories and pick
the repos you mirror. Each webhook delivery is checked against the webhook
secret, and one that does not match is refused with 401 `bad_signature`.
