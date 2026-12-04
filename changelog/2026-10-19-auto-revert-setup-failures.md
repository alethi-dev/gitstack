---
title: Auto-revert ignores CI setup failures
date: 2026-10-19
summary: A land whose CI failed while setting up, before any build or test, is re-run and reported instead of reverted, unless the land changed CI or toolchain files.
surface: web
quiet: true
link: /docs/landing-and-cleanup#when-a-land-breaks-the-branch
link_label: When a land breaks the branch
---

A required check can fail before it tests anything: a tool download goes
down, or a runner never starts. GitStack now reads the failed GitHub Actions
job's steps. A failure in an unnamed checkout, cache, `actions/setup-*` or
`oven-sh/setup-bun` step, in a step named `Setup: ...`, or in a job that never
got a runner no longer counts against the land, and GitStack re-runs the check
instead. Any other failed step still does.

If setup keeps failing, the land's authors get a comment instead of a
revert. A land that changes CI or toolchain files (anything under `.github/`,
`go.mod`, `.nvmrc`, `package.json`, `bun.lock`, `Dockerfile` and a few more)
may have broken setup itself, so its setup failures still count against it and
it is reverted as before.
