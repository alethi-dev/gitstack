---
title: gs login asks you to approve in the browser
date: 2026-11-01
summary: The browser now shows what is asking for a gs login, and gs gets a token only when you press Approve.
surface: web
quiet: true
---

- The confirm page shows the account gs will sign in as, the name the
  device gave itself, and when and from which IP the login started.
- When the login started from a different network than your browser, a
  warning shows and Deny becomes the main button.
- Deny ends the login, and gs stops waiting.
