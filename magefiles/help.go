//go:build mage

package main

import (
	"fmt"
	"strings"
)

// usageError carries pre-formatted help or usage text. finish() prints it
// verbatim (to stdout when code==0, stderr otherwise) and exits with code,
// skipping the stack trace and "elapsed" timing line that real failures get.
// Help requests, the top-level overview, and "unknown subcommand" all flow
// through here so dev-task help reads like a CLI instead of a panic.
type usageError struct {
	text string
	code int
}

func (e *usageError) Error() string { return e.text }

// sub is one subcommand of a mage target.
type sub struct {
	name string // "up", "adduser"
	arg  string // operand hint shown after the name, e.g. "<handle> [role]"
	desc string
}

// group is a mage target that dispatches to subcommands.
type group struct {
	target string // "dev"
	blurb  string
	subs   []sub
}

// groups is the single source of truth for the dispatching targets. It drives
// per-target help (`mage dev help`), the top-level overview (`mage help`), and
// the "unknown subcommand" guards. Keep it in sync with the dispatch switches.
var groups = []group{
	{"dev", "Persistent dev environment (real dev GitHub App).", []sub{
		{"up", "", "build, start, and health-check the server"},
		{"down", "", "stop the server"},
		{"reload", "", "rebuild binaries and restart"},
		{"status", "", "show whether the server is up and its login URL"},
		{"logs", "", "tail -f the server log"},
	}},
	{"sandbox", "Ephemeral, no-auth, multi-user sandbox. Serves https when mkcert is installed (checked on up/reload; $GITSTACK_SANDBOX_TLS=off opts out).", []sub{
		{"up", "[--localhost|--no-localhost]", "build, seed, and start the sandbox on the storage core (its own database on gitstack-pg and bucket prefix on gitstack-minio, both started if needed); --localhost serves it at localhost instead of 127.0.0.1, for passkeys (kept until --no-localhost)"},
		{"down", "", "stop the server"},
		{"reload", "[--localhost|--no-localhost]", "rebuild binaries and restart"},
		{"reset", "", "wipe all sandbox state and re-seed from scratch (keeps --localhost)"},
		{"destroy", "", "stop and remove the sandbox and its gs auth profiles (run before removing the worktree)"},
		{"gc", "[--dry-run]", "remove the databases, bucket prefixes, gs auth profiles and git credential helpers of sandboxes whose worktree or env file is gone (any worktree of this clone, or the env file a database records); --dry-run only lists them"},
		{"status", "", "show server state, login URL, users, and token paths"},
		{"logs", "", "tail -f the server log"},
		{"adduser", "<handle> [role]", "add a user (role defaults to writer)"},
		{"rmuser", "<handle>", "remove a user"},
		{"agent", "<handle>", "mint an agent token for a user (gs login --agent); act as it with ./dev/sandbox/gs-as <handle>-agent"},
		{"users", "", "list users (alias of status)"},
		{"firstboot", "[up|down|destroy|status|logs]", "a self-host on its first start, separate from this sandbox: empty database, a folder store, no users, GitHub stand-in, so every page goes to /setup; prints the URL and setup token (up is the default)"},
		{"perf", "[--delay 1ms] [--bucket-delay 10ms] [--runs 5] [--cold-runs 3] [--json <file>] [--spans <file>] [--repo <name>] [--linux]", "time a fixed script of user actions with and without a delay on every Postgres round trip and every bucket call, side by side from the server's spans, and each read and push as the first request on wiped caches; --spans keeps the spans it read; --repo runs it on another of dev's repos; --linux runs the server in a Linux container under Colima"},
		{"fixture", "", "refuses for now: dev/fixture, a repo shaped like GitStack's own in production, is written on the volume, which the storage core never reads"},
	}},
	{"tls", "Local HTTPS certificate for this worktree's sandbox (mkcert).", []sub{
		{"status", "", "show mkcert, CA trust, and the certificate's path, names, and expiry"},
		{"renew", "", "regenerate the certificate now (then `mage sandbox reload` to serve it)"},
	}},
	{"db", "Local Postgres (postgres:17 container gitstack-pg under Colima docker) for the storage core tests.", []sub{
		{"up", "", "start the container on 127.0.0.1:5432, creating it and its volume on first use"},
		{"down", "[--force]", "stop and remove the container, keeping its volume; refuses while other worktrees' tests or sandboxes are connected unless --force"},
		{"reset", "[--force]", "remove the container and its volume, then start a fresh one; refuses as down does"},
		{"compat", "[<sha>] [--run <regex>] [--no-pages] [--keep]", "run an older build's integration and page tests over this tree's migrations, to prove a rollback to it still works; <sha> defaults to the commit production runs, --run replaces the default integration tests, --no-pages skips the page tests, --keep leaves the exported tree in dev/compat/tree"},
	}},
	{"minio", "Local S3 (MinIO container gitstack-minio under Colima docker) for the S3 backend's tests.", []sub{
		{"up", "", "start the container on 127.0.0.1:9000, creating it and its volume on first use"},
		{"down", "", "stop and remove the container, keeping its volume"},
		{"reset", "", "remove the container and its volume, then start a fresh one"},
	}},
	{"storage", "The storage core, locally and on production (docs/operations/storage.md).", []sub{
		{"e2e", "[go test args]", "the storage core's end-to-end run: every kind of write checked against the truth, a wiped cache, crashes mid-push and mid-land, a MinIO outage, conflicting pushes, a second server over the same truth (--core, from when there were two runs, is accepted and changes nothing)"},
		{"s3test", "[go test args]", "the S3 contract suite against a provider's test bucket, credentials from ~/.config/gitstack/s3-test.env (never the command line)"},
		{"psql", "[--env prod [--write]] [psql flags] [query]", "psql on the sandbox's storage database (no query opens a shell); --env prod goes through the Railway CLI, read only unless --write (asks first)"},
		{"bucket", "[--env prod] [mc args]", "mc on the sandbox's bucket prefix, paths relative to it (no args lists it); --env prod runs only ls, cat, stat, find, du and tree, with a read-only key"},
	}},
	{"ui", "UI / asset pipeline.", []sub{
		{"build", "", "templ gen + vite + budget check + go build"},
		{"gen", "", "run templ generate"},
		{"vite", "", "build the product JS/CSS bundle"},
		{"bundle-check", "", "check bundle-size budgets"},
		{"dev", "", "watch loop: templ + vite + tailwind + air (Ctrl-C to stop)"},
		{"test", "", "UI Go handler tests + vitest, capped at half the CPUs like `mage test`"},
		{"e2e", "", "browser end-to-end tests, capped at half the CPUs like `mage test`"},
	}},
	{"design", "Design-system export for claude.ai/design (ui/designkit).", []sub{
		{"kit", "[dir]", "render the real templ components into static previews + CSS + fonts (default dev/design-kit)"},
	}},
	{"test", "Go tests, capped at half the CPUs ($GITSTACK_TEST_PROCS overrides). Each test binary times out after 5m, the integration suite after 20m (5m with -run); $GITSTACK_TEST_TIMEOUT or a -timeout flag overrides. A run waits for one of 2 machine-wide test slots, shared with mage ui test and e2e ($GITSTACK_TEST_SLOTS; 0 turns them off).", []sub{
		{"unit", "[args]", "unit tests, default ./... (bare `mage test` runs this)"},
		{"changed", "[args]", "unit tests of the packages this branch changed vs origin/main, 2 at a time"},
		{"integration", "[args]", "integration suite (build tag integration)"},
		{"all", "", "unit, then integration"},
	}},
}

// plainTargets are mage targets that take no subcommand; shown in the overview.
var plainTargets = []sub{
	{"build", "", "build UI assets + the gs and gitstack-server binaries"},
	{"lint", "", "CI's lint job: golangci-lint, magefiles vet, TS format, CSS scope, TS typecheck"},
	{"fmt", "", "format Go and TS in place"},
	{"deploy", "[sha] [--rollback]", "deploy main's tip (or sha) to production via the deploy workflow, then follow the run"},
	{"deploy status", "", "show the commit production runs and the main commits it does not have yet"},
}

func findGroup(target string) (group, bool) {
	for _, g := range groups {
		if g.target == target {
			return g, true
		}
	}
	return group{}, false
}

// knownSub reports whether name is a real subcommand of target.
func knownSub(target, name string) bool {
	g, _ := findGroup(target)
	for _, s := range g.subs {
		if s.name == name {
			return true
		}
	}
	return false
}

func (s sub) line() string {
	name := s.name
	if s.arg != "" {
		name += " " + s.arg
	}
	return fmt.Sprintf("  %-24s %s", name, s.desc)
}

// helpFor returns one target's help as a code-0 usageError (prints to stdout).
func helpFor(target string) error {
	g, ok := findGroup(target)
	if !ok {
		return &usageError{text: overviewText()}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\nUsage: mage %s <subcommand> [args]\n\nSubcommands:\n", g.blurb, g.target)
	for _, s := range g.subs {
		b.WriteString(s.line() + "\n")
	}
	return &usageError{text: strings.TrimRight(b.String(), "\n")}
}

// unknownSub reports an unrecognized subcommand and shows the target's
// subcommands. It exits non-zero so scripts notice the misuse.
func unknownSub(target, name string) error {
	g, _ := findGroup(target)
	var b strings.Builder
	fmt.Fprintf(&b, "unknown subcommand %q for `mage %s`\n\nSubcommands:\n", name, target)
	for _, s := range g.subs {
		b.WriteString(s.line() + "\n")
	}
	return &usageError{text: strings.TrimRight(b.String(), "\n"), code: 2}
}

// overviewText renders every target and subcommand for `mage help`.
func overviewText() string {
	var b strings.Builder
	b.WriteString("gitstack dev tasks. Run `mage <target> help` for one target's details.\n")
	for _, g := range groups {
		fmt.Fprintf(&b, "\nmage %s <subcommand>  — %s\n", g.target, g.blurb)
		for _, s := range g.subs {
			b.WriteString(s.line() + "\n")
		}
	}
	b.WriteString("\nStandalone targets:\n")
	for _, s := range plainTargets {
		fmt.Fprintf(&b, "  mage %-20s %s\n", s.name, s.desc)
	}
	return strings.TrimRight(b.String(), "\n")
}
