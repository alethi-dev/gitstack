---
title: Run GitStack on your machine
description: Start a GitStack server and its Postgres on your laptop with Docker Compose, claim it, sign in with gs, land a first stack, and wipe it when you are done.
section: self-host
slug: self-host-locally
date: 2026-11-15
tags: [self-hosting, quickstart, docker]
draft: true
---

# Run GitStack on your machine

This quickstart is for trying GitStack before you put it on a server. You
end with the server and its Postgres running in Docker on your laptop at
`http://localhost:8080`, an admin account, and a first stack landed. The
compose file publishes the server on `127.0.0.1` only, so other machines
cannot reach it, and GitHub stays off, since GitHub cannot send webhooks to
a laptop.

You need:

- Docker with the Compose plugin 2.24 or newer (`docker compose version`
  prints its version),
- `gs`, installed as in [Getting Started](/docs/getting-started#install-the-cli),
- a browser with a password manager or security key that can hold a
  passkey.

## Start the server

Make a folder for it, download the compose file of the newest release,
`{{release}}`, which runs that release's server image, and write the two
values the server needs into a `.env` file beside it. Every release is listed on the
[releases page](https://github.com/alethi-dev/gitstack-releases/releases).

```sh
mkdir gitstack && cd gitstack
curl -fsSLO https://github.com/alethi-dev/gitstack-releases/releases/download/v{{release}}/compose.yaml
printf 'GITSTACK_PUBLIC_URL=http://localhost:8080\nGITSTACK_SECRET_KEY=%s\n' \
  "$(openssl rand -base64 32)" > .env
docker compose up -d
```

Docker Compose reads `.env` from the folder you run it in, so every later
`docker compose` command in this folder starts the server with the same
values. Keep the file, because the server seals the credentials it stores,
such as a GitHub App's, with `GITSTACK_SECRET_KEY`, and cannot open them
without the same key.

The address is `localhost` because a passkey works only on an `https://`
address or on `http://localhost`, and the server refuses to make one for an
IP address such as `127.0.0.1`. Open the server at exactly the address in
`.env`, since the server accepts a passkey only from the page at that
address.

If port 8080 is taken, publish the server on another port and give it the
matching address. Replace the `GITSTACK_PUBLIC_URL` line in `.env` with
these two lines, run `docker compose up -d` again, and use `9090` wherever
this page says `8080`:

```sh
GITSTACK_BIND=127.0.0.1:9090
GITSTACK_PUBLIC_URL=http://localhost:9090
```

## Claim it

A new server has no users and shows one page, `/setup`, which asks for a
setup token. The server prints the token to its log:

```sh
docker compose logs gitstack | grep "setup token"
```

The line ends with the token:

```text
gitstack-1  | {"time":"...","level":"WARN","msg":"This server has no users yet. Open http://localhost:8080/setup and enter this setup token: <token>"}
```

Open `http://localhost:8080`, enter the token, pick a handle, and choose
Create passkey. That account is the server's admin. The server then shows
your recovery codes; save them, because with only a passkey they are your
way back in if you lose it. After the codes you land on Admin, Server, where
you choose who can sign up and whether the server sends the
[usage ping](/docs/self-host-configuration#usage-ping). The GitHub App on that page stays unavailable
while the server is on `localhost`.

The token lives in the server's memory, so a restart before you claim the
server prints a new one. [Claim the server and sign in](/docs/self-host-sign-in)
covers the setup token, signup modes and inviting people.

## Sign in with gs

```sh
gs login --server http://localhost:8080
```

`gs` prints a URL and opens it in your browser, on a page that asks "Sign
in gs as alice?" and names your machine. Choose Approve and go back to the
terminal. `gs whoami` shows the login:

```text
Signed in as alice (ulid: 01M7H22D76185AJ4J387M792D6)
Profile:     default
Server:      http://localhost:8080
```

A plain `gs login` replaces the login `gs` already has. If `gs` is signed
in to gitstack.sh or another server, sign in to a named profile instead, so
the other login stays, and select the profile for the commands on this
page:

```sh
gs login --profile local --server http://localhost:8080
export GS_PROFILE=local
```

## Land a first stack

Create a repo on the server and clone it. `--seed` gives `main` a first
commit, so reviews have something to land on:

```sh
gs repo create hello --seed --clone
cd hello
```

Make two commits on a branch and carve each into a review:

```sh
gs switch -c add-readme
echo "# hello" > README.md
gs add README.md
gs commit -m "add a readme"
echo "Notes on hello." >> README.md
gs add README.md
gs commit -m "describe the repo"

gs review create c1 -t "add a readme"
gs review create -t "describe the repo"
gs stack
```

The second `gs review create` reaches the tip of the branch, so it pushes
the stack. Open `http://localhost:8080/alice/hello` (with your own handle)
to see both reviews. A new repo needs no approvals before a review lands,
so you can land the stack now and clean up the branch:

```sh
gs submit --stack
gs cleanup
```

[Getting Started](/docs/getting-started#make-your-first-stack) goes on from
here with review feedback, amends and landing one review at a time.

## Stop and start it

```sh
docker compose stop    # stop the containers, keep everything
docker compose start   # start them again
```

`docker compose down` removes the containers and keeps your data too,
because the data lives in two volumes, which `docker volume ls` lists as
`gitstack_postgres-data` (the database) and `gitstack_gitstack-data` (the
repos' files) when the folder is named `gitstack`. `docker compose up -d`
brings the server back with your repos, reviews and logins.

## Wipe it

Sign `gs` out while the server still runs, so it can revoke the login, then
remove the containers and both volumes:

```sh
gs logout
docker compose down -v
```

`gs logout` revokes your device tokens on the server, then removes the
login from `~/.config/gs` and the git credential entry it added for
`http://localhost:8080`. With a named profile, run it with
`GS_PROFILE=local` still set. `docker compose down -v` deletes every
repo, review and account on the server. To free the disk the images use as
well, remove them:

```sh
docker image rm ghcr.io/alethi-dev/gitstack:{{release}} postgres:17
```

Your browser keeps the passkey it made for `localhost`. It cannot sign in to
a new server, so delete it in your browser's or password manager's passkey
settings.

To put GitStack on a machine other people reach, go on to
[Install on a server](/docs/self-host-install).
