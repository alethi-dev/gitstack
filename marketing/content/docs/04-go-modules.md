---
title: Go modules on GitStack
description: Install and import Go modules from a GitStack repo by its path, release versions with gs tag, and use private repos with GOPRIVATE.
section: guides
date: 2026-12-05
tags: [go, modules, releases]
---

# Go modules on GitStack

A Go module in a GitStack repo installs and imports from its GitStack path,
the way a module on GitHub does from its github.com path.

## The import path

A repo's module path is the server's host followed by the repo's namespace
and name. For a repo at `https://gitstack.sh/alice/tool`, the first line of
its `go.mod` is:

```
module gitstack.sh/alice/tool
```

Packages inside it add their folder to that path:

```bash
go install gitstack.sh/alice/tool/cmd/tool@latest
go get gitstack.sh/alice/tool@v1.2.0
```

The go command refuses a module whose `go.mod` names a different path, with
`module declares its path as`. A repo that moved from GitHub keeps
`module github.com/...` until you change it: update the `module` line and the
repo's imports of its own packages, land that, and tag a new version.

## Releasing a version

Go reads versions from the repo's semver tags, such as `v1.2.0`. Tag a
landed commit with [gs tag](/docs/landing-and-cleanup#gs-tag):

```bash
gs tag v1.2.0 origin/main -m "1.2.0"
```

`go get gitstack.sh/alice/tool@latest` then picks up `v1.2.0`. Tags in
GitStack never move, and Go's checksum database remembers every version it
has seen, so fix a bad release by tagging the next version. From `v2` on, Go
requires the module path to end in the major version (`gitstack.sh/alice/tool/v2`).

## How the go command finds the code

For a path on `gitstack.sh`, the go command asks
`https://gitstack.sh/alice/tool?go-get=1`. GitStack answers with a `go-import`
tag naming the repo's clone URL, and the go command reads the tags and
fetches the code over git.

By default that happens on `proxy.golang.org`, the public module mirror,
which fetches each version once and serves it from then on; `sum.golang.org`
records its checksum. Both read the repo without signing in, so this works
for public repos as it is.

## Private repos

The public mirror and checksum database cannot read a private repo. Tell the
go command to fetch your namespace's modules directly:

```bash
go env -w GOPRIVATE=gitstack.sh/alice/*
```

The go command then clones with your own git, which signs in to GitStack with
the credentials [gs login](/docs/repo-lifecycle#gs-login) set up. On a
machine without `gs login`, such as CI, give git a token in `~/.netrc`; any
login name works, and `gs auth token` prints a token:

```
machine gitstack.sh login token password <token>
```

## Self-hosted servers

A self-hosted server answers the same way for its own host, so a repo at
`https://git.example.com/team/lib` is the module `git.example.com/team/lib`.
Go import paths cannot carry a port, so the server has to answer on the
standard HTTPS port.
