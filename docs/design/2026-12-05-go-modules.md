# Go modules: go install from a GitStack path

Status: deployed (2026-12-05).

## The problem

`go install gitstack.sh/alice/tool/cmd/tool@latest` failed. The go command
looks an import path up with `GET https://<path>?go-get=1` and expects a
`go-import` meta tag naming the repo's VCS and clone URL. gitstack.sh had
no handler for it: the repo root went to the repo page (a `/login`
redirect for anonymous callers) and a package path below it, such as
`/cmd/tool`, was the router's 404.

Everything after the lookup already worked. Public repos take anonymous
smart-HTTP clones, which is what `proxy.golang.org` and `sum.golang.org`
need, and the git side runs real `git upload-pack`, so the go command's
shallow tag fetches work. Versions are semver tags (`gs tag`). GitStack
needs no module proxy or checksum database of its own.

## What it does

`goGet` (`internal/server/httpapi/goget.go`) is the last middleware before
routing. A `GET` with `go-get=1` whose path is `/<ns>/<repo>[/<pkg>]`, with
a valid namespace that is not reserved and a valid repo name, gets a small
page with:

- `go-import`: `<host>/<ns>/<repo> git <origin>/<ns>/<repo>.git`
- `go-source`: the repo page, `/tree/HEAD{/dir}` and
  `/blob/HEAD{/dir}/{file}#L{line}`, for pkg.go.dev's source links

The prefix is always the repo root, whatever the package path. Host and
scheme are the request's: the go command checks that the prefix matches the
import path it asked for, so `GITSTACK_PUBLIC_URL` cannot stand in. Any
other request goes on to the routes.

## Private repos: the same answer for every path

Every well-formed path gets the same page, whether the repo is public,
private or missing, as GitHub does. The alternative, the same 404 for
private and missing repos, would also hide which repos exist, but it breaks
private modules. The go command sends the `?go-get=1` request without git
credentials (it reads only `.netrc`), so a `GOPRIVATE` user would get the
404 even though their git clone signs in through gs's credential helper. A
page that is the same for every path tells no one anything, and git's own
auth still guards the code.

## Usage tracking

Two PostHog events, both under the server's shared distinct id with
`$process_person_profile: false` unless a signed-in user made the request.

`go_import_resolved` is captured for each `?go-get=1` lookup of a repo that
exists, with `repo`, `visibility`, `package` (the path below the repo) and
`client`: `go` for the go command (User-Agent
`GoCommand/1 (+https://go.dev/cmd/go)`, cmd/go/internal/web), else
`other`. Lookups of paths no repo has (crawlers, typos) are not counted.

The module mirror runs the go command, so its lookups also arrive as `go`
(seen in prod 2026-12-05, from Google addresses). Its git requests carry
their own User-Agent, `GoModuleMirror/1.0 (+https://proxy.golang.org)`, so
`go_mirror_fetch` (`repo`, `visibility`) is captured when the mirror asks
for a repo's refs for a fetch (`info/refs?service=git-upload-pack`, after
the read check). The mirror's ls-remote and fetch each ask, within a
second or two, so a server counts one event per repo per minute.

What this cannot see: `proxy.golang.org` fetches a version once and serves
every later install from its cache, and it publishes no download counts.
`go_mirror_fetch` follows demand through the mirror (a new version asked
for, a refresh of `@latest`), and `go_import_resolved` with `client = go`
minus the mirror's share shows direct use; neither counts installs. If that
number matters later, pkg.go.dev's "Imported by" count and deps.dev's
dependents are the only outside sources.

## Tests

- `goget_test.go`: root, package path, `.git` suffix, private and missing
  repos (identical but for the name), paths left to the routes, the event.
- `test/integration/goinstall_test.go`: a real
  `go install gitstack.test/alice/<repo>/cmd/hello@latest` with
  `GOPROXY=direct` against the suite's server. An import path cannot carry
  a port, so the go command and git reach the server as an HTTP proxy for
  the `gitstack.test` host, with `GOINSECURE` allowing plain http.

## Checked after deploy

`proxy.golang.org` reaches gitstack.sh through Cloudflare: its `@v/list`
for `gitstack.sh/alethi-dev/gitstack` gave `v0.21.0`, fetched from
`https://gitstack.sh/alethi-dev/gitstack.git`.
