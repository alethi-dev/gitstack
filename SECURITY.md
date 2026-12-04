# Security Policy

## Reporting a vulnerability

Report security issues privately to **dev@alethi.dev** with a subject line
starting with `[SECURITY]`. Do not open a public issue for anything you
believe is a vulnerability.

Include what you can of:

- The affected component (`gs` CLI, `gitstack-server`, the gitstack.sh
  service, or the marketing site) and version (`gs version`, or the server
  image tag).
- Steps to reproduce, a proof of concept, or the relevant request/response.
- Your assessment of impact (who can do what that they shouldn't).

You will get an acknowledgment within three business days. We ask that you
give us a reasonable window to ship a fix before public disclosure; we will
credit reporters in release notes unless you ask otherwise. There is
currently no bug bounty.

Good-faith research against **your own** self-hosted instance or accounts is
welcome. Do not test against other people's data on gitstack.sh, run
denial-of-service tests against the hosted service, or use social
engineering against Alethi or its users.

## Supported versions

GitStack is pre-1.0. Security fixes are shipped for:

| Component | Supported |
|---|---|
| gitstack.sh (hosted) | always current |
| Latest tagged release of `gs` and `gitstack-server` | yes |
| Older releases | no — upgrade to the latest release |

Every server enforces a minimum `gs` version, one minor behind its
release, and `GITSTACK_MIN_CLIENT_VERSION` can raise it; when a release
fixes a client-side vulnerability, the hosted service may raise it. It applies to `gs` only,
which identifies itself on every API request; other API clients are not
refused by it.

## Scope notes

- `GITSTACK_DEV_AUTH=true` and the `mage sandbox`/`mage dev` environments
  deliberately disable authentication. They are development tools; reports
  that require dev mode are not vulnerabilities. The server refuses to
  start with dev mode on Railway, at a public URL off the machine, or on a
  listen address other machines can reach.
- Self-hosted deployments are expected to follow
  [`docs/operations/production.md`](docs/operations/production.md) —
  in particular running exactly one instance and fronting it with a reverse
  proxy per [`docs/operations/reverse-proxy.md`](docs/operations/reverse-proxy.md)
  (client-IP forwarding is load-bearing for rate limiting). Issues
  reproducible only by deviating from documented deployment requirements
  should still be reported, but may be triaged as hardening rather than
  vulnerabilities.

## Dependency vulnerabilities

CI runs `govulncheck` over the Go module (blocking on vulnerabilities
reachable from our code) and `bun audit` over production JS dependencies
(blocking at high severity or above). See
[CONTRIBUTING.md](CONTRIBUTING.md) for the update process.
