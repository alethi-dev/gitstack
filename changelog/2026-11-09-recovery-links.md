---
title: Recovery links for locked-out accounts
date: 2026-11-09
summary: A server's operator can send you a one-time link that signs you in just long enough to add a new sign-in method.
surface: web
quiet: true
---

- The link works once, for 10 minutes.
- Until you add a passkey, GitHub sign-in or the server's OIDC provider,
  the account shows only the recovery page.
- Finishing signs out your other browsers, and your gs devices unless you
  untick Sign out every device.
- Operators mint links with `gitstack-server admin login-link`.
