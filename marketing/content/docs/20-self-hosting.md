---
title: Self-hosting
description: What a self-hosted GitStack server is made of, what it needs from your machine, what stays on gitstack.sh, and where each part of the setup is covered.
section: self-host
slug: self-hosting
date: 2026-11-15
tags: [self-hosting, operations]
draft: true
---

# Self-hosting

You can run the GitStack server yourself, on a machine you control, and
point `gs` at it in place of gitstack.sh. Repos, reviews, accounts and
settings then live on your machine, and only the people you let sign up
get an account.

## What you run

A self-hosted server has four pieces:

- **The server container.** One `gitstack-server` process, from the image
  `ghcr.io/alethi-dev/gitstack` (built for `linux/amd64` and
  `linux/arm64`). It serves the web console, the API and git over HTTP,
  and it carries its own copy of git, pinned to the release the server is
  tested against.
- **Postgres.** It holds accounts, reviews, comments, settings, and the
  branches and tags of each repo. The shipped `compose.yaml` runs `postgres:17` beside
  the server; you can point the server at a Postgres of your own instead.
- **An object store** for the files of every repo (git packs). The
  compose file uses a folder, `/data/objects` on the `gitstack-data`
  volume. An S3-compatible bucket works too.
- **A cache disk.** The server works on copies of your repos on the
  container's own disk and fills them again from Postgres and the object
  store whenever the container is recreated, so the cache is not part of
  a backup.

Run one server per database. These pages set up and operate a single
server.

## What you need

- A machine with Docker and Docker Compose. A laptop is enough to try it
  ([Run GitStack on your machine](/docs/self-host-locally)); for a server
  people share, a Linux machine or VM
  ([Install on a server](/docs/self-host-install)).
- The address people will reach it at, set as `GITSTACK_PUBLIC_URL` before
  the first start. Passkeys are bound to it, and they work only on an
  `https://` address or on `http://localhost`.
- A proxy for HTTPS, such as Caddy or Tailscale, because the server speaks
  plain HTTP unless you give it a certificate
  ([HTTPS and proxies](/docs/self-host-https)).
- Disk for the object store, which keeps every file a push wrote (the
  server deletes nothing from a folder store by default), and for the
  cache, which may use up to half of the disk it is on unless you set
  `GITSTACK_STORAGE_CACHE_BUDGET` ([Storage](/docs/self-host-storage)).
- `gs` on each machine that pushes, installed from gitstack.sh as in
  [Getting Started](/docs/getting-started#install-the-cli).

GitHub is optional. To mirror repos there and let people sign in with
GitHub, the server needs a public HTTPS address, because GitHub sends it
pushes and check results by webhook
([Connect GitHub](/docs/self-host-github)).

## What stays on gitstack.sh

Some of the server's code runs only on the hosted service: billing and plan
limits, product analytics, the demo repo, and the public site (homepage,
docs, blog, changelog, legal pages, the `gs` installer and the newsletter).
The hosted service turns them on with `GITSTACK_HOSTED`, which a self-host
leaves unset. Your server enforces no plan limits, sends no analytics, and
serves the console, the API and git.

## In this section

| Page | What it covers |
| --- | --- |
| [Run GitStack on your machine](/docs/self-host-locally) | A server on your laptop at `http://localhost:8080`, claimed, signed in, with a first stack landed. |
| [Install on a server](/docs/self-host-install) | A Linux machine, DNS, the compose file, the two required variables, ports, sizing, and running it as a service. |
| [HTTPS and proxies](/docs/self-host-https) | Caddy, nginx, Tailscale and Cloudflare in front of the server, trusted proxies, and git over HTTPS through a proxy. |
| [Claim the server and sign in](/docs/self-host-sign-in) | The setup token, the first admin, who can sign up, sign-in methods, and recovery. |
| [Connect GitHub](/docs/self-host-github) | The GitHub App, webhooks, mirroring, imports, checks, and GitHub sign-in. |
| [Storage](/docs/self-host-storage) | Where each kind of data lives, folder or bucket, the cache budget, and storage health. |
| [Backups and restore](/docs/self-host-backups) | What to back up, in which order, and how to restore and test a restore. |
| [Upgrades](/docs/self-host-upgrades) | Image tags, upgrading, forward-only migrations, and `gs` compatibility. |
| [Running the server](/docs/self-host-operations) | Health checks, logs, the admin pages, `gsadmin`, email, maintenance, and troubleshooting. |
| [Build from source](/docs/self-host-from-source) | Building the binaries and the image yourself, and running the server without Docker. |
| [Server configuration](/docs/self-host-configuration) | Every environment variable a self-host may set. |
| [Server commands](/docs/self-host-commands) | `gitstack-server` subcommands and the `gsadmin` commands an operator uses. |
