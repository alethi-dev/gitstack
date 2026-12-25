// Package gittest builds git fixtures for tests with as few git processes as
// possible. Starting git costs about 15ms on macOS, and fixture setup that ran
// one git per object, or rebuilt the same repository for every test, was most
// of the unit suite's run time.
//
// WriteCommits writes any number of commits with one git fast-import.
// Template builds a fixture directory once per test binary and hands each
// test a private copy. Git runs any other git command a test needs. Only
// test code imports this package.
package gittest

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Commit is one commit for WriteCommits.
type Commit struct {
	// Ref is the ref the commit is written to. Empty writes the commit
	// without leaving a ref behind.
	Ref string
	// Parent is the commit's parent: an id, any revision git resolves, or
	// ":N" for the Nth commit (from 1) of the same WriteCommits call. Empty
	// makes a root commit.
	Parent string
	// Files are written on top of the parent's tree as regular files
	// (mode 100644), path -> content. Paths may name subdirectories.
	Files map[string]string
	// Message is the commit message; a trailing newline is added when it
	// has none, as git commit-tree -m does.
	Message string
	// Ident is the author and committer, "Name <email>". Empty uses
	// DefaultIdent.
	Ident string
	// When is the author and committer date. Zero means now, as
	// git commit-tree dates a commit.
	When time.Time
}

// DefaultIdent is the identity git itself would use in a test run: the
// GIT_COMMITTER_NAME/EMAIL a package's TestMain pins when set, else the
// identity mage test writes into its throwaway global config.
func DefaultIdent() string {
	name, email := os.Getenv("GIT_COMMITTER_NAME"), os.Getenv("GIT_COMMITTER_EMAIL")
	if name == "" || email == "" {
		name, email = "GitStack Test", "test@gitstack.invalid"
	}
	return name + " <" + email + ">"
}

// scratchRef carries commits whose Commit.Ref is empty. It is reset with no
// target at the end of the stream, which fast-import treats as a deletion,
// so it never reaches the repository.
const scratchRef = "refs/gittest/scratch"

// WriteCommits writes commits into the repository at gitDir with a single
// git fast-import and returns their ids in order. Refs are updated
// unconditionally, like git update-ref, so a root commit may replace an
// existing branch.
func WriteCommits(t testing.TB, gitDir string, commits ...Commit) []string {
	t.Helper()
	var in strings.Builder
	written := map[string]string{} // ref -> mark of the last commit written to it
	for i, c := range commits {
		ref := c.Ref
		if ref == "" {
			ref = scratchRef
		}
		// Reset first so a commit never inherits an earlier commit of the
		// same stream as its parent by accident.
		fmt.Fprintf(&in, "reset %s\n", ref)
		switch parent := c.Parent; {
		case parent == "":
		case written[parent] != "":
			// The ref's tip is only in this stream so far.
			fmt.Fprintf(&in, "from %s\n", written[parent])
		case parent == ref:
			// fast-import refuses a branch as its own start point; ^0
			// reads the ref's current value instead.
			fmt.Fprintf(&in, "from %s^0\n", parent)
		default:
			fmt.Fprintf(&in, "from %s\n", parent)
		}
		written[ref] = Mark(i + 1)
		ident := c.Ident
		if ident == "" {
			ident = DefaultIdent()
		}
		msg := c.Message
		if !strings.HasSuffix(msg, "\n") {
			msg += "\n"
		}
		when := c.When
		if when.IsZero() {
			when = time.Now()
		}
		date := fmt.Sprintf("%d %s", when.Unix(), when.Format("-0700"))
		fmt.Fprintf(&in, "commit %s\nmark :%d\nauthor %s %s\ncommitter %s %s\ndata %d\n%s", ref, i+1, ident, date, ident, date, len(msg), msg)
		for _, p := range slices.Sorted(maps.Keys(c.Files)) {
			body := c.Files[p]
			fmt.Fprintf(&in, "M 100644 inline %s\ndata %d\n%s\n", QuotePath(p), len(body), body)
		}
		fmt.Fprintf(&in, "\nget-mark :%d\n", i+1)
	}
	fmt.Fprintf(&in, "reset %s\n\n", scratchRef)

	out := FastImport(t, gitDir, in.String())
	ids := strings.Fields(out)
	if len(ids) != len(commits) {
		t.Fatalf("fast-import returned %d ids for %d commits: %q", len(ids), len(commits), out)
	}
	return ids
}

// FastImport feeds stream to git fast-import in the repository at gitDir
// and returns what it printed (the answers to get-mark and cat-blob
// commands). Dates in the stream are raw ("<unix seconds> <+hhmm>"). Refs
// are updated unconditionally.
func FastImport(t testing.TB, gitDir, stream string) string {
	t.Helper()
	cmd := exec.Command("git", "--git-dir", gitDir, "fast-import", "--quiet", "--force", "--date-format=raw")
	cmd.Stdin = strings.NewReader(stream)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git fast-import in %s: %v\n%s", gitDir, err, stderr.String())
	}
	return stdout.String()
}

// Mark names the nth commit (from 1) of the same WriteCommits call as a
// Parent.
func Mark(n int) string { return ":" + strconv.Itoa(n) }

// QuotePath C-quotes a path for a FastImport stream, so any byte is allowed.
func QuotePath(p string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`)
	return `"` + r.Replace(p) + `"`
}
