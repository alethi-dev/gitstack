package local

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// authorLog runs AuthorLog on main and returns its lines.
func authorLog(t *testing.T, s *Server, since string) (gitserver.AuthorLogResult, []string) {
	t.Helper()
	var buf bytes.Buffer
	res, err := s.AuthorLog(context.Background(), gitserver.AuthorLogRequest{Repo: testRepo, Branch: "main", Since: since}, &buf)
	if err != nil {
		t.Fatalf("AuthorLog: %v", err)
	}
	var lines []string
	for ln := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
		if ln == "" {
			continue
		}
		e, ok := gitserver.ParseAuthorLine(ln)
		if !ok || len(e.SHA) != 40 {
			t.Fatalf("unparseable line %q", ln)
		}
		lines = append(lines, e.At.UTC().Format(time.RFC3339)+" "+e.Email)
	}
	return res, lines
}

// testIdentEnv gives the merge commits an identity: CI has none.
var testIdentEnv = []string{"GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.com"}

func runGitT(t *testing.T, bare string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
	cmd.Env = append(os.Environ(), testIdentEnv...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestAuthorLogWalksOnlyNewNonMergeCommits(t *testing.T) {
	s, bare := newFixture(t)
	first := mustResolve(t, s, "main")
	res, lines := authorLog(t, s, "")
	if res.Tip != first || !res.Rewalked {
		t.Fatalf("full walk = %+v, want tip %s, rewalked", res, first)
	}
	if want := []string{"2026-09-01T12:00:00Z ada@example.com"}; strings.Join(lines, "|") != strings.Join(want, "|") {
		t.Fatalf("full walk lines = %v, want %v", lines, want)
	}

	// Two commits on top of main, then a merge of docs into main.
	when := time.Date(2026, 9, 2, 8, 0, 0, 0, time.UTC)
	gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Parent: first, Message: "two", Ident: "Bo <Bo@Example.com>", When: when, Files: map[string]string{"a": "1"}},
		gittest.Commit{Ref: "refs/heads/main", Parent: ":1", Message: "three", Ident: "Ada <ada@example.com>", When: when.Add(time.Hour), Files: map[string]string{"a": "2"}},
	)
	sendToCore(t, bare, "refs/heads/main")
	head := mustResolve(t, s, "main")
	docs := mustResolve(t, s, "docs")
	merge := runGitT(t, bare, "commit-tree", "-p", head, "-p", docs, "-m", "merge docs", head+"^{tree}")
	runGitT(t, bare, "update-ref", "refs/heads/main", merge)
	sendToCore(t, bare, "refs/heads/main")

	res, lines = authorLog(t, s, first)
	if res.Tip != merge || res.Rewalked {
		t.Fatalf("incremental walk = %+v, want tip %s, not rewalked", res, merge)
	}
	// The merge is skipped; the docs commit it brought in is new on main.
	// Order is topological, so compare as sets.
	want := []string{
		"2026-09-02T09:00:00Z ada@example.com",
		"2026-09-02T08:00:00Z Bo@Example.com",
		"2026-09-01T13:00:00Z bo@example.com",
	}
	slices.Sort(lines)
	slices.Sort(want)
	if strings.Join(lines, "|") != strings.Join(want, "|") {
		t.Fatalf("incremental lines = %v, want %v", lines, want)
	}

	// Caught up: nothing to write.
	res, lines = authorLog(t, s, merge)
	if res.Tip != merge || res.Rewalked || len(lines) != 0 {
		t.Fatalf("caught-up walk = %+v %v, want nothing", res, lines)
	}
}

// Each line names its first parent, and a commit comes before its parents.
func TestAuthorLogNamesFirstParents(t *testing.T) {
	s, bare := newFixture(t)
	first := mustResolve(t, s, "main")
	when := time.Date(2026, 9, 2, 8, 0, 0, 0, time.UTC)
	gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Parent: first, Message: "two", Ident: "Bo <bo@example.com>", When: when, Files: map[string]string{"a": "1"}},
		gittest.Commit{Ref: "refs/heads/main", Parent: ":1", Message: "three", Ident: "Bo <bo@example.com>", When: when, Files: map[string]string{"a": "2"}},
	)
	sendToCore(t, bare, "refs/heads/main")
	var buf bytes.Buffer
	if _, err := s.AuthorLog(context.Background(), gitserver.AuthorLogRequest{Repo: testRepo, Branch: "main"}, &buf); err != nil {
		t.Fatal(err)
	}
	var got []gitserver.AuthorEntry
	for ln := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
		e, ok := gitserver.ParseAuthorLine(ln)
		if !ok {
			t.Fatalf("unparseable line %q", ln)
		}
		got = append(got, e)
	}
	if len(got) != 3 || got[0].FirstParent != got[1].SHA || got[1].FirstParent != got[2].SHA || got[2].SHA != first || got[2].FirstParent != "" {
		t.Fatalf("entries = %+v, want three, each followed by its first parent, the root last", got)
	}
}

func TestAuthorLogRewalksAfterARewrite(t *testing.T) {
	s, bare := newFixture(t)
	first := mustResolve(t, s, "main")
	when := time.Date(2026, 9, 3, 8, 0, 0, 0, time.UTC)
	gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Parent: first, Message: "kept", Ident: "Ada <ada@example.com>", When: when, Files: map[string]string{"a": "1"}},
	)
	sendToCore(t, bare, "refs/heads/main")
	old := mustResolve(t, s, "main")
	// Rewrite main: a new root replaces both commits.
	gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Message: "rewritten", Ident: "Cy <cy@example.com>", When: when, Files: map[string]string{"b": "1"}},
	)
	sendToCore(t, bare, "refs/heads/main")
	for _, since := range []string{old, "0123456789abcdef0123456789abcdef01234567", "not-an-id"} {
		res, lines := authorLog(t, s, since)
		if !res.Rewalked || len(lines) != 1 || lines[0] != "2026-09-03T08:00:00Z cy@example.com" {
			t.Errorf("since %s: %+v %v, want a rewalk of the one new commit", since, res, lines)
		}
	}
}

func TestAuthorLogMissingBranch(t *testing.T) {
	s, _ := newFixture(t)
	var buf bytes.Buffer
	res, err := s.AuthorLog(context.Background(), gitserver.AuthorLogRequest{Repo: testRepo, Branch: "nope"}, &buf)
	if err != nil || res.Tip != "" || buf.Len() != 0 {
		t.Fatalf("missing branch = %+v %q %v, want nothing", res, buf.String(), err)
	}
}

// A branch whose full ref is over MaxRevBytes still reads: the server
// builds that ref itself, and the cap is for revs a caller sends.
func TestAuthorLogLongBranch(t *testing.T) {
	s, bare := newFixture(t)
	first := mustResolve(t, s, "main")
	branch := "x/" + strings.Repeat("b", 200) + "/" + strings.Repeat("c", 100)
	ref := "refs/heads/" + branch
	shas := gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: ref, Parent: first, Message: "long", Ident: "Ada <ada@example.com>", When: time.Date(2026, 9, 4, 8, 0, 0, 0, time.UTC), Files: map[string]string{"a": "1"}},
	)
	sendToCore(t, bare, ref)
	var buf bytes.Buffer
	res, err := s.AuthorLog(context.Background(), gitserver.AuthorLogRequest{Repo: testRepo, Branch: branch}, &buf)
	if err != nil || res.Tip != shas[0] {
		t.Fatalf("long branch = %+v %v, want tip %s", res, err, shas[0])
	}
}
