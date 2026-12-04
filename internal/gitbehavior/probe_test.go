package gitbehavior

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// zeroOID is git's all-zero object id (SHA-1 repos).
const zeroOID = "0000000000000000000000000000000000000000"

// pinnedGit is the git release these probes describe: the upstream version
// of production's git package, ARG GIT_VERSION in the Dockerfile.
// TestProductionGitIsPinned fails when the two disagree.
const pinnedGit = "2.39.5"

// requiredEnv names the variable that makes a probe fail, rather than skip,
// on any git but exactly pinnedGit. CI's git-probes job sets it
// (.github/git-probes.sh), so the probes cannot pass there by skipping.
const requiredEnv = "GITSTACK_GITBEHAVIOR_REQUIRED"

// requirePinnedGit skips the probe on a git from another release line. The
// probes pin exact hook traffic, which other releases change (later gits
// send symref updates through the hook, for one), so on a newer git they
// would fail without saying anything about production. Within the pinned
// line (macOS ships 2.39.x too) the probe runs. With requiredEnv set to 1,
// any git but exactly pinnedGit fails the probe instead.
func requirePinnedGit(t *testing.T) {
	t.Helper()
	out, err := exec.Command("git", "version").Output()
	if err != nil {
		t.Fatalf("git version: %v", err)
	}
	m := regexp.MustCompile(`^git version ((\d+\.\d+)\.\d+)`).FindStringSubmatch(string(out))
	if m == nil {
		t.Fatalf("unparseable git version %q", out)
	}
	if os.Getenv(requiredEnv) == "1" {
		if m[1] != pinnedGit {
			t.Fatalf("%s=1: probe needs exactly git %s; this is %s", requiredEnv, pinnedGit, strings.TrimSpace(string(out)))
		}
		return
	}
	if series := pinnedGit[:strings.LastIndex(pinnedGit, ".")]; m[2] != series {
		t.Skipf("probe pins git %s behavior; this is %s", pinnedGit, strings.TrimSpace(string(out)))
	}
}

// result is one finished git command.
type result struct {
	Stdout, Stderr string
	Code           int
}

// run runs git in dir with the server's sanitized environment plus a fixed
// identity and any extra variables. It never fails the test, so a probe can
// look at a refusal.
func run(t *testing.T, dir, stdin string, extraEnv []string, args ...string) result {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(append(gitcmd.BaseEnv(),
		"GIT_AUTHOR_NAME=Probe", "GIT_AUTHOR_EMAIL=probe@gitstack.invalid",
		"GIT_COMMITTER_NAME=Probe", "GIT_COMMITTER_EMAIL=probe@gitstack.invalid",
		"GIT_AUTHOR_DATE=1700000000 +0000", "GIT_COMMITTER_DATE=1700000000 +0000",
	), extraEnv...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	res := result{Stdout: out.String(), Stderr: errb.String()}
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		res.Code = exit.ExitCode()
	default:
		t.Fatalf("git %v: %v", args, err)
	}
	return res
}

// git runs git in dir and fails the test on a non-zero exit. It returns
// trimmed stdout.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return gitWith(t, dir, "", nil, args...)
}

// gitWith is git with stdin and extra environment.
func gitWith(t *testing.T, dir, stdin string, extraEnv []string, args ...string) string {
	t.Helper()
	res := run(t, dir, stdin, extraEnv, args...)
	if res.Code != 0 {
		t.Fatalf("git %v: exit %d\n%s", args, res.Code, res.Stderr)
	}
	return strings.TrimSpace(res.Stdout)
}

// newBare makes an empty bare repo whose HEAD names refs/heads/main.
func newBare(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "repo.git")
	git(t, "", "init", "--quiet", "--bare", "--initial-branch=main", dir)
	return dir
}

// commit writes a commit holding files (path -> content) on top of parent
// ("" for a root commit) without touching any ref, and returns its id.
func commit(t *testing.T, bare, parent string, files map[string]string, msg string) string {
	t.Helper()
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(t.TempDir(), "index")}
	if parent != "" {
		gitWith(t, bare, "", env, "read-tree", parent)
	}
	for path, body := range files {
		id := blob(t, bare, body)
		gitWith(t, bare, "", env, "update-index", "--add", "--cacheinfo", "100644,"+id+","+path)
	}
	tree := gitWith(t, bare, "", env, "write-tree")
	args := []string{"commit-tree", tree, "-m", msg}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	return git(t, bare, args...)
}

// blob writes body as a blob and returns its id.
func blob(t *testing.T, bare, body string) string {
	t.Helper()
	return gitWith(t, bare, body, nil, "hash-object", "-w", "--stdin")
}

// call is one run of the reference-transaction hook: its state argument
// and the ref lines git sent on stdin.
type call struct {
	State string
	Lines []string
}

func (c call) String() string { return c.State + ": " + strings.Join(c.Lines, " | ") }

// line formats a hook stdin line.
func line(old, new, ref string) string { return old + " " + new + " " + ref }

// hook is a hooks directory holding a reference-transaction hook that
// appends every call to a log file.
type hook struct {
	Dir string
	log string
}

// newHook installs a logging reference-transaction hook. It logs each call
// as "state <state>" followed by the stdin lines. extra is shell that runs
// after the logging with $state, $lines and $log set; it may append "# "
// note lines to "$log", and its exit status is the hook's.
func newHook(t *testing.T, extra string) hook {
	t.Helper()
	dir := t.TempDir()
	h := hook{Dir: dir, log: filepath.Join(dir, "log")}
	script := fmt.Sprintf(`#!/bin/sh
log=%q
state="$1"
lines=$(cat)
printf 'state %%s\n' "$state" >> "$log"
if [ -n "$lines" ]; then printf '%%s\n' "$lines" >> "$log"; fi
%s
`, h.log, extra)
	if err := os.WriteFile(filepath.Join(dir, "reference-transaction"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return h
}

// args prefixes a git command line with the -c that turns this hook on.
func (h hook) args(args ...string) []string {
	return append([]string{"-c", "core.hooksPath=" + h.Dir}, args...)
}

// receivePack is a receive-pack command line that runs this hook.
func (h hook) receivePack() string { return "git -c core.hooksPath=" + h.Dir + " receive-pack" }

// calls parses the log. Note lines ("# ...") stay with the call they follow.
func (h hook) calls(t *testing.T) []call {
	t.Helper()
	body, err := os.ReadFile(h.log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls []call
	for _, l := range strings.Split(strings.TrimRight(string(body), "\n"), "\n") {
		if state, ok := strings.CutPrefix(l, "state "); ok {
			calls = append(calls, call{State: state})
			continue
		}
		if len(calls) == 0 {
			t.Fatalf("hook log line before any state: %q", l)
		}
		calls[len(calls)-1].Lines = append(calls[len(calls)-1].Lines, l)
	}
	return calls
}

// reset empties the log.
func (h hook) reset(t *testing.T) {
	t.Helper()
	if err := os.Remove(h.log); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

// wantCalls fails unless got equals want exactly, printing both.
func wantCalls(t *testing.T, what string, got, want []call) {
	t.Helper()
	if !slices.EqualFunc(got, want, func(a, b call) bool {
		return a.State == b.State && slices.Equal(a.Lines, b.Lines)
	}) {
		t.Fatalf("%s: hook calls\n got: %s\nwant: %s", what, fmtCalls(got), fmtCalls(want))
	}
}

func fmtCalls(cs []call) string {
	var b strings.Builder
	for _, c := range cs {
		b.WriteString("\n  " + c.String())
	}
	if b.Len() == 0 {
		return "(none)"
	}
	return b.String()
}

// pair is the prepared and committed calls of one successful transaction.
func pair(lines ...string) []call {
	return []call{{State: "prepared", Lines: lines}, {State: "committed", Lines: lines}}
}

// push pushes from src to dst with receivePack as the receive-pack command
// line. MAINDIR is dst in the hook's environment.
func push(t *testing.T, src, dst, receivePack string, args ...string) result {
	t.Helper()
	full := append([]string{"push", "--porcelain", "--receive-pack=" + receivePack}, args...)
	return run(t, src, "", []string{"MAINDIR=" + dst}, full...)
}

// refExists reports whether ref resolves in repo.
func refExists(t *testing.T, repo, ref string) bool {
	t.Helper()
	return run(t, repo, "", nil, "rev-parse", "--verify", "--quiet", ref).Code == 0
}
