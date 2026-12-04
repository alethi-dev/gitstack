---
title: Sign in with your own OIDC provider
date: 2026-11-09
summary: Self-hosted servers can offer sign-in through one OpenID Connect provider, such as Keycloak or Authentik, set with GITSTACK_OIDC_* variables.
surface: web
quiet: true
---

- People sign in and sign up with the provider, and add it to an existing
  account in Settings, Sign-in methods.
- When an action needs a recent sign-in, GitStack asks the provider to
  sign you in again.
- The provider's verified emails are used to match your commits only when
  the operator sets `GITSTACK_OIDC_TRUST_EMAILS`.
