---
title: Trusted proxies for self-hosted servers
date: 2026-11-01
summary: New server setting GITSTACK_TRUSTED_PROXIES: list the proxies in front of a self-hosted server so client IPs and HTTPS can't be spoofed.
surface: web
quiet: true
---

- List CIDRs, single addresses, `private` or `cloudflare`. Once set, the
  server reads the client address and HTTPS from a listed proxy's
  headers only, so per-IP rate limits count real clients.
- Left unset, the server works as before and logs a warning at start.
  `gitstack-server check-config` shows the same warning.
- Admin, Client IP shows the address your proxy connects from, the
  headers it sent, and what the server reads from them.
- Sign-in rate limits count an IPv6 client by its /64.
