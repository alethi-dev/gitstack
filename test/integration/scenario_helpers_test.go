//go:build integration

package integration_test

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/login"
)

// Scenario is a test helper that drives a fresh repo + clone through a
// series of CLI commands, records every command and its output, and lets
// callers chain assertions in a fluent style.
//
// Typical use:
//
//	func TestScenarioQuickstart(t *testing.T) {
//	    s := NewScenario(t)
//	    s.Commit("a.txt", "A", "A")
//	    s.Commit("b.txt", "B", "B")
//	    s.Commit("c.txt", "C", "C")
//	    s.GS("push").MustSucceed()
//	    s.GS("review", "create", "HEAD~3..HEAD~1", "-t", "A+B").
//	        MustSucceed().
//	        ExpectStdout("created R1")
//	    s.LGTMAs("bob", "R1")
//	    s.GS("submit", "r1").MustSucceed()
//	}
//
// At the end of the test the recorded transcript is printed via t.Log so
// `go test -v` shows the full terminal-history-style record:
//
//	$ git add a.txt
//	$ gs commit -m A
//	$ gs review create HEAD~3..HEAD~1 -t A+B
//	created R1 (position 1)
//	> lgtm-as bob R1
//	$ gs submit --stack
//	submitted R1 → <sha>
//
// `$` marks an OS command (anything you could type); `>` marks a test-only
// meta-action (LGTM via API, comment as a different user, etc.).
type Scenario struct {
	t           *testing.T
	repo        string // "alice/itestN"
	clone       string // absolute path to the working tree
	currentUser string // who's driving the CLI right now (default "alice")
	multiUser   bool   // set true on the first As() call; controls transcript style
	log         []transcriptEntry
}

type transcriptEntry struct {
	kind   rune // '$' for shell command, '>' for meta-action
	user   string
	cmd    string
	stdout string
	stderr string
	exit   int
}

// NewScenario sets up a fresh per-test repo and clone. Cleans up via t.Cleanup.
// Transcript is printed on test cleanup via t.Log, so `go test -v` shows it.
func NewScenario(t *testing.T) *Scenario {
	t.Helper()
	repoQual, clone := newRepoAndClone(t)

	s := &Scenario{t: t, repo: repoQual, clone: clone, currentUser: "alice"}
	t.Cleanup(func() {
		if t.Failed() || testing.Verbose() {
			t.Log("\n" + s.Transcript())
		}
	})
	return s
}

// As switches the active CLI identity for subsequent GS/Git calls.
// Sticky — stays in effect until the next As() call. Also updates the
// clone's git user.name/user.email so any commits land with this user's
// identity (relevant for `gs commit` / `gs amend`; harmless for HTTP-only
// verbs like `gs review approve`).
//
// First As() call flips the transcript into multi-user mode, prefixing
// each line with `[user]`. Single-user scenarios stay clean.
//
// Calling As() with the already-active user is a no-op.
func (s *Scenario) As(user string) *Scenario {
	s.t.Helper()
	if user == s.currentUser {
		return s
	}
	// Validate the user is one we know about — fails fast on typos.
	_ = tokenFor(s.t, user)

	if out, err := exec.Command("git", "-C", s.clone, "config", "user.name", user).CombinedOutput(); err != nil {
		s.t.Fatalf("git config user.name: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "-C", s.clone, "config", "user.email", user+"@gitstack.test").CombinedOutput(); err != nil {
		s.t.Fatalf("git config user.email: %v\n%s", err, out)
	}

	s.multiUser = true
	s.currentUser = user
	// Record the switch under the new user, so transcript reads naturally.
	s.logMeta(fmt.Sprintf("acting as %s", user))
	return s
}

var commentIDRe = regexp.MustCompile(`^comment (\S+) on `)

// CommentAsLine opens a line-anchored thread on file:line as user via gs
// review comment and returns the new comment id (the thread root).
func (s *Scenario) CommentAsLine(user, reviewID, file, line, body string) string {
	s.t.Helper()
	prev := s.currentUser
	s.As(user)
	out := s.GS("review", "comment", reviewID,
		"--file", file, "--line", line, "-m", body).
		MustSucceed().Stdout()
	s.As(prev)
	m := commentIDRe.FindStringSubmatch(out)
	if len(m) < 2 {
		s.t.Fatalf("could not parse comment id from gs output: %q", out)
	}
	return m[1]
}

// Repo returns the scenario's "<ns>/<name>" qualified repo id.
func (s *Scenario) Repo() string { return s.repo }

// Clone returns the absolute path of the scenario's working tree.
func (s *Scenario) Clone() string { return s.clone }

// GS runs `gs <args...>` in the clone directory.
func (s *Scenario) GS(args ...string) *Result {
	s.t.Helper()
	return s.run('$', "gs "+joinArgs(args), binGS, args...)
}

// Git runs `git <args...>` in the clone directory.
func (s *Scenario) Git(args ...string) *Result {
	s.t.Helper()
	return s.run('$', "git "+joinArgs(args), "git", append([]string{"-C", s.clone}, args...)...)
}

// WriteFile writes content to <clone>/path (creating parents as needed).
// Logged as a meta-action so the transcript shows what changed.
func (s *Scenario) WriteFile(path, content string) {
	s.t.Helper()
	full := filepath.Join(s.clone, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		s.t.Fatalf("mkdir for %s: %v", path, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		s.t.Fatalf("write %s: %v", path, err)
	}
	s.logMeta(fmt.Sprintf("write %s (%d bytes)", path, len(content)))
}

// Commit writes a file, git-adds it, and runs `gs commit -m <msg>`. Fails
// the test on any error.
func (s *Scenario) Commit(path, content, msg string) {
	s.t.Helper()
	s.WriteFile(path, content)
	s.Git("add", path).MustSucceed()
	s.GS("commit", "-m", msg).MustSucceed()
}

// LGTMAs records a "lgtm" verdict as the given user.
func (s *Scenario) LGTMAs(user, reviewID string) {
	s.t.Helper()
	lgtmAs(s.t, tokenFor(s.t, user), s.repo, reviewID)
	s.logMeta(fmt.Sprintf("lgtm-as %s %s", user, reviewID))
}

// Transcript returns the recorded session as a terminal-history-like string.
// Each command appears on its own line prefixed `$` (shell) or `>` (meta);
// output (if any) is shown verbatim below; failed commands include their
// exit code.
func (s *Scenario) Transcript() string {
	var sb strings.Builder
	sb.WriteString("--- transcript ---\n")
	for _, e := range s.log {
		if s.multiUser {
			fmt.Fprintf(&sb, "%c [%s] %s\n", e.kind, e.user, e.cmd)
		} else {
			fmt.Fprintf(&sb, "%c %s\n", e.kind, e.cmd)
		}
		if e.stdout != "" {
			sb.WriteString(strings.TrimRight(e.stdout, "\n"))
			sb.WriteString("\n")
		}
		if e.stderr != "" {
			sb.WriteString(strings.TrimRight(e.stderr, "\n"))
			sb.WriteString("\n")
		}
		if e.exit != 0 {
			fmt.Fprintf(&sb, "[exit %d]\n", e.exit)
		}
	}
	return sb.String()
}

// run is the shared implementation for GS/Git. Captures stdout, stderr,
// and exit code; records to the transcript. Uses the currently-active
// user's HOME so gs reads the right login config.
func (s *Scenario) run(kind rune, display, name string, args ...string) *Result {
	s.t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = s.clone
	cmd.Env = append(os.Environ(), "HOME="+homeForUser(s.t, s.currentUser))
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	exit := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exit = ee.ExitCode()
		} else {
			exit = -1
		}
	}
	entry := transcriptEntry{
		kind:   kind,
		cmd:    display,
		stdout: stdout.String(),
		stderr: stderr.String(),
		exit:   exit,
		user:   s.currentUser,
	}
	s.log = append(s.log, entry)
	return &Result{s: s, display: display, stdout: stdout.String(), stderr: stderr.String(), exit: exit, err: err}
}

// logMeta appends a non-shell entry attributed to the active user.
func (s *Scenario) logMeta(line string) {
	s.log = append(s.log, transcriptEntry{kind: '>', cmd: line, user: s.currentUser})
}

// Result is what GS/Git return; chainable assertions hang off it.
type Result struct {
	s       *Scenario
	display string
	stdout  string
	stderr  string
	exit    int
	err     error
}

// Stdout returns the captured stdout (verbatim, including trailing newline).
func (r *Result) Stdout() string { return r.stdout }

// MustSucceed fails the test (Fatalf) if the command exited non-zero.
// Returns r so it's chainable.
func (r *Result) MustSucceed() *Result {
	r.s.t.Helper()
	if r.err != nil {
		r.s.t.Fatalf("%s failed: exit=%d err=%v\nstderr:\n%s\nstdout:\n%s",
			r.display, r.exit, r.err, r.stderr, r.stdout)
	}
	return r
}

// MustFail fails the test if the command exited zero. Returns r so callers
// can chain ExpectStderr / ExpectStdout to inspect the failure output.
func (r *Result) MustFail() *Result {
	r.s.t.Helper()
	if r.err == nil {
		r.s.t.Fatalf("%s expected to fail, but exited 0\nstdout:\n%s", r.display, r.stdout)
	}
	return r
}

// ExpectStdout asserts that substr appears somewhere in stdout.
func (r *Result) ExpectStdout(substr string) *Result {
	r.s.t.Helper()
	if !strings.Contains(r.stdout, substr) {
		r.s.t.Errorf("%s: stdout missing %q\nactual stdout:\n%s", r.display, substr, r.stdout)
	}
	return r
}

// ExpectStderr asserts that substr appears somewhere in stderr.
func (r *Result) ExpectStderr(substr string) *Result {
	r.s.t.Helper()
	if !strings.Contains(r.stderr, substr) {
		r.s.t.Errorf("%s: stderr missing %q\nactual stderr:\n%s", r.display, substr, r.stderr)
	}
	return r
}

// ExpectNoStderr asserts that substr does NOT appear in stderr.
func (r *Result) ExpectNoStderr(substr string) *Result {
	r.s.t.Helper()
	if strings.Contains(r.stderr, substr) {
		r.s.t.Errorf("%s: stderr unexpectedly contains %q\nactual stderr:\n%s", r.display, substr, r.stderr)
	}
	return r
}

// ExpectNoStdout asserts that substr does NOT appear in stdout. Useful for
// negative checks like "R1 didn't get a new patchset on this push."
func (r *Result) ExpectNoStdout(substr string) *Result {
	r.s.t.Helper()
	if strings.Contains(r.stdout, substr) {
		r.s.t.Errorf("%s: stdout unexpectedly contains %q\nactual stdout:\n%s", r.display, substr, r.stdout)
	}
	return r
}

// ActiveLGTMCount returns the number of non-withdrawn LGTMs on reviewID.
// Calls the projection endpoint directly; doesn't shell out to gs.
func (s *Scenario) ActiveLGTMCount(reviewID string) int {
	s.t.Helper()
	return activeLGTMCount(s.t, s.repo, reviewID)
}

// userHomes caches per-user $HOME directories with their gs-login config
// pre-seeded. alice maps to the suite-wide homeDir (set up by TestMain);
// the others get their own home under homeDir/users/<user>/ so they're
// cleaned up when TestMain wipes homeDir at the end of the package run.
var (
	userHomesMu sync.Mutex
	userHomes   = map[string]string{}
)

// homeForUser returns a $HOME directory where `gs` will read the given
// user's login config. Created (and gs login run) on first call per user.
func homeForUser(t *testing.T, user string) string {
	t.Helper()
	userHomesMu.Lock()
	defer userHomesMu.Unlock()
	if h, ok := userHomes[user]; ok {
		return h
	}
	if user == "alice" {
		userHomes[user] = homeDir
		return homeDir
	}
	home := filepath.Join(homeDir, "users", user)
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatalf("mkdir home for %s: %v", user, err)
	}
	if err := login.PersistAt(home, serverURL, tokenFor(t, user), true); err != nil {
		t.Fatalf("seed %s creds: %v", user, err)
	}
	userHomes[user] = home
	return home
}

// tokenFor looks up the suite-global token for a user name.
func tokenFor(t *testing.T, user string) string {
	switch user {
	case "alice":
		return aliceToken
	case "bob":
		return bobToken
	case "carol":
		return carolToken
	case "dave":
		return daveToken
	case "eve":
		return eveToken
	}
	t.Fatalf("unknown user %q (want alice|bob|carol|dave|eve)", user)
	return ""
}

// joinArgs quotes args that contain spaces so the transcript reads correctly.
func joinArgs(args []string) string {
	parts := make([]string, len(args))
	for i, a := range args {
		if strings.ContainsAny(a, " \t\"'") {
			parts[i] = fmt.Sprintf("'%s'", strings.ReplaceAll(a, "'", `'\''`))
		} else {
			parts[i] = a
		}
	}
	return strings.Join(parts, " ")
}
