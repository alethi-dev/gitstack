---
title: Sign in without GitHub
date: 2026-11-09
summary: A server can run with passkeys or an OIDC provider as its only sign-in method. Pages that need GitHub ask you to connect it first.
surface: web
quiet: true
---

- On a server with the GitHub App, creating or importing a repository and
  creating an org send an account with no GitHub to Connect GitHub first.
- On a server without the GitHub App, Settings says so and what that turns
  off.
- `gitstack-server check-config` lists the sign-in methods a server would
  offer.
