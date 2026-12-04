package httpapi

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// pushFixture clones tester/demo over smart HTTP and returns the clone path
// plus a runner for fixture git commands inside it. Raw git is fine for test
// fixtures; the push under test goes through the server's receive-pack.
func pushFixture(t *testing.T, tsURL string) (string, func(stdin string, args ...string) (string, error)) {
	t.Helper()
	work := t.TempDir()
	url := strings.Replace(tsURL, "http://", "http://gs:test-token@", 1) + "/tester/demo.git"
	if out, err := exec.Command("git", "clone", url, filepath.Join(work, "demo")).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	cwd := filepath.Join(work, "demo")
	run := func(stdin string, args ...string) (string, error) {
		c := exec.Command("git", args...)
		c.Dir = cwd
		c.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x",
			"GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z")
		if stdin != "" {
			c.Stdin = strings.NewReader(stdin)
		}
		var out bytes.Buffer
		c.Stdout = &out
		c.Stderr = &out
		err := c.Run()
		return strings.TrimSpace(out.String()), err
	}
	return cwd, run
}

func mustRun(t *testing.T, run func(string, ...string) (string, error), stdin string, args ...string) string {
	t.Helper()
	out, err := run(stdin, args...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func bareRef(t *testing.T, bare, ref string) string {
	t.Helper()
	out, err := newGitCmd(bare, "rev-parse", "--verify", "--quiet", ref).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// bareHasObject reports whether the bare repo stores the object. rev-parse
// accepts any well-formed full id without looking it up, so this uses
// cat-file -e, which does.
func bareHasObject(t *testing.T, bare, sha string) bool {
	t.Helper()
	return newGitCmd(bare, "cat-file", "-e", sha).Run() == nil
}

// TestReceivePackRefusesGitmodulesSymlink pushes a commit whose tree makes
// .gitmodules a symbolic link (the object shape behind the CVE-2018-11235
// client exploit) through the smart-HTTP receive-pack and asserts the push
// is refused with an fsck error and main never moves.
func TestReceivePackRefusesGitmodulesSymlink(t *testing.T) {
	t.Parallel()
	ts, root := newGitTestServer(t)
	bare := repotest.Path(root, "tester", "demo")
	before := bareRef(t, bare, "refs/heads/main")
	if before == "" {
		t.Fatal("seeded repo has no main")
	}

	_, run := pushFixture(t, ts.URL)
	target := mustRun(t, run, "target\n", "hash-object", "-w", "--stdin")
	tree := mustRun(t, run, "120000 blob "+target+"\t.gitmodules\n", "mktree")
	sha := mustRun(t, run, "", "commit-tree", tree, "-p", "HEAD", "-m", "gitmodules symlink")

	out, err := run("", "push", "origin", sha+":refs/heads/main")
	if err == nil {
		t.Fatalf("push of a .gitmodules symlink succeeded; want refusal\n%s", out)
	}
	if !strings.Contains(out, "gitmodulesSymlink") {
		t.Errorf("refusal did not name gitmodulesSymlink:\n%s", out)
	}
	if after := bareRef(t, bare, "refs/heads/main"); after != before {
		t.Errorf("main moved from %s to %s despite the refused push", before, after)
	}
	if bareHasObject(t, bare, sha) {
		t.Errorf("refused commit %s was stored in the bare repo", sha)
	}
}

// TestReceivePackAcceptsDowngradedHistoricalNoise pushes a commit whose
// ident lines carry the pre-1.0 timezone "-0", written with hash-object
// --literally. fsck flags it as badTimezone; the downgrade list turns that
// into a warning so the push lands and main advances.
func TestReceivePackAcceptsDowngradedHistoricalNoise(t *testing.T) {
	t.Parallel()
	ts, root := newGitTestServer(t)
	bare := repotest.Path(root, "tester", "demo")

	_, run := pushFixture(t, ts.URL)
	parent := mustRun(t, run, "", "rev-parse", "HEAD")
	tree := mustRun(t, run, "", "rev-parse", "HEAD^{tree}")
	raw := "tree " + tree + "\nparent " + parent + "\n" +
		"author t <t@x> 1234567890 -0\n" +
		"committer t <t@x> 1234567890 -0\n\n" +
		"bad timezone\n"
	sha := mustRun(t, run, raw, "hash-object", "-t", "commit", "-w", "--literally", "--stdin")

	out, err := run("", "push", "origin", sha+":refs/heads/main")
	if err != nil {
		t.Fatalf("push of a bad-timezone commit refused despite the downgrade: %v\n%s", err, out)
	}
	if !strings.Contains(out, "badTimezone") {
		t.Errorf("downgraded badTimezone should surface as a remote warning:\n%s", out)
	}
	if got := bareRef(t, bare, "refs/heads/main"); got != sha {
		t.Errorf("main = %s; want the pushed commit %s", got, sha)
	}
}

// TestReceivePackAcceptsWellFormedPush is the control: an ordinary commit
// still lands with fsck on, and no fsck output leaks into the push.
func TestReceivePackAcceptsWellFormedPush(t *testing.T) {
	t.Parallel()
	ts, root := newGitTestServer(t)
	bare := repotest.Path(root, "tester", "demo")

	cwd, run := pushFixture(t, ts.URL)
	if err := os.WriteFile(filepath.Join(cwd, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, run, "", "add", "a.txt")
	mustRun(t, run, "", "commit", "-m", "add a")
	sha := mustRun(t, run, "", "rev-parse", "HEAD")
	out := mustRun(t, run, "", "push", "origin", "HEAD:refs/heads/main")
	if strings.Contains(out, "fsck") || strings.Contains(out, "warning:") {
		t.Errorf("well-formed push produced fsck noise:\n%s", out)
	}
	if got := bareRef(t, bare, "refs/heads/main"); got != sha {
		t.Errorf("main = %s; want %s", got, sha)
	}
}
