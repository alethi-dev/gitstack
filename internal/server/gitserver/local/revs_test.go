package local

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// revsFixture is acme/widgets with some history to walk: main is
// c1 <- c2 <- c3, user/feature is c2 <- c4, merged is a merge of c3 and
// c4, and v1 is an annotated tag of c1.
type revsFixture struct {
	s              *Server
	bare           string
	c1, c2, c3, c4 string
	merge          string
}

func newRevsFixture(t *testing.T) revsFixture {
	t.Helper()
	root := t.TempDir()
	bare := repotest.Path(root, "acme", "widgets")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"--git-dir", bare, "-c", "user.name=T", "-c", "user.email=t@example.com"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if out, err := exec.Command("git", "init", "--quiet", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	when := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	shas := gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Message: "initial", When: when, Files: map[string]string{"README.md": "one"}},
		gittest.Commit{Ref: "refs/heads/main", Parent: ":1", Message: "second", When: when.Add(time.Minute), Files: map[string]string{"README.md": "two"}},
		gittest.Commit{Ref: "refs/heads/main", Parent: ":2", Message: "third", When: when.Add(2 * time.Minute), Files: map[string]string{"README.md": "three"}},
		gittest.Commit{Ref: "refs/heads/user/feature", Parent: ":2", Message: "feature", When: when.Add(3 * time.Minute), Files: map[string]string{"f.txt": "f"}},
	)
	f := revsFixture{bare: bare, c1: shas[0], c2: shas[1], c3: shas[2], c4: shas[3]}
	f.merge = git("commit-tree", f.c3+"^{tree}", "-p", f.c3, "-p", f.c4, "-m", "merge")
	git("update-ref", "refs/heads/merged", f.merge)
	git("tag", "-a", "v1", "-m", "v1", f.c1)
	storeOnCore(t, bare)
	f.s = New(root)
	return f
}

// The forms the product's own URLs use, and git's plain ancestry, still
// resolve.
func TestResolveRevAcceptedForms(t *testing.T) {
	f := newRevsFixture(t)
	ctx := context.Background()
	for rev, want := range map[string]string{
		"main":                     f.c3,
		"main~2":                   f.c1,
		"main~":                    f.c2,
		"main^":                    f.c2,
		"main^0":                   f.c3,
		"HEAD":                     f.c3,
		"HEAD~1":                   f.c2,
		"refs/heads/main":          f.c3,
		"user/feature":             f.c4,
		"user/feature~1":           f.c2,
		"v1":                       f.c1,
		"refs/tags/v1":             f.c1,
		"merged^1":                 f.c3,
		"merged^2":                 f.c4,
		"merged^2~1":               f.c2,
		f.c3:                       f.c3,
		f.c3[:7]:                   f.c3,
		f.c3[:7] + "~1":            f.c2,
		strings.ToUpper(f.c3[:12]): f.c3,
	} {
		got, err := f.s.ResolveRev(ctx, testRepo, rev)
		if err != nil || got.SHA != want {
			t.Errorf("ResolveRev(%q) = %+v, %v; want %s", rev, got, err, want)
		}
	}
	if got, err := f.s.ResolveRev(ctx, testRepo, "user/feature"); err != nil || !got.Branch {
		t.Errorf("user/feature = %+v, %v; want a branch", got, err)
	}
	if got, err := f.s.ResolveRev(ctx, testRepo, "main~1"); err != nil || got.Branch {
		t.Errorf("main~1 = %+v, %v; want a commit, not a branch", got, err)
	}
}

// git's expensive forms are refused by every read that resolves a rev,
// before any history is walked.
func TestReadsRefuseExpensiveRevs(t *testing.T) {
	f := newRevsFixture(t)
	ctx := context.Background()
	for _, rev := range []string{
		"main^{/initial}",
		"main^{/nomatch}",
		":/initial",
		"main:README.md",
		"main@{0}",
		"main^{commit}",
		"main..user/feature",
		"main~1001",
	} {
		if got, err := f.s.ResolveRev(ctx, testRepo, rev); !errors.Is(err, gitserver.ErrInvalidRev) {
			t.Errorf("ResolveRev(%q) = %+v, %v; want ErrInvalidRev", rev, got, err)
		}
		if got, err := f.s.Commits(ctx, testRepo, []string{rev}); err != nil || got[0].SHA != "" {
			t.Errorf("Commits(%q) = %+v, %v; want a zero commit", rev, got, err)
		}
		if got, err := f.s.CountCommits(ctx, testRepo, []gitserver.CommitRange{{Include: rev}}); err != nil || got[0] != -1 {
			t.Errorf("CountCommits(%q) = %v, %v; want -1", rev, got, err)
		}
		if _, err := f.s.CommitDiff(ctx, testRepo, rev); !errors.Is(err, gitserver.ErrInvalidRev) {
			t.Errorf("CommitDiff(%q): err = %v, want ErrInvalidRev", rev, err)
		}
		if _, err := f.s.ResolveCommit(ctx, testRepo, rev); !errors.Is(err, gitserver.ErrInvalidRev) {
			t.Errorf("ResolveCommit(%q): err = %v, want ErrInvalidRev", rev, err)
		}
		if got, err := f.s.BranchLog(ctx, testRepo, rev, 10); err != nil || len(got.Commits) != 0 {
			t.Errorf("BranchLog(%q) = %+v, %v; want nothing", rev, got, err)
		}
		if _, err := f.s.ReadConfig(ctx, testRepo, rev, []string{"README.md"}); !errors.Is(err, gitserver.ErrInvalidRev) {
			t.Errorf("ReadConfig(%q): err = %v, want ErrInvalidRev", rev, err)
		}
	}
}

// A hex string shorter than an abbreviated id is a name only: it never
// becomes an object lookup.
func TestResolveRevShortHexIsANameOnly(t *testing.T) {
	f := newRevsFixture(t)
	for _, rev := range []string{f.c3[:1], f.c3[:3]} {
		if got, err := f.s.ResolveRev(context.Background(), testRepo, rev); !errors.Is(err, gitserver.ErrUnknownRev) {
			t.Errorf("ResolveRev(%q) = %+v, %v; want ErrUnknownRev", rev, got, err)
		}
	}
}

// ^N past a commit's parents names nothing (go-git's own parser took the
// second parent for any N above 1).
func TestResolveRevParentPastTheLast(t *testing.T) {
	f := newRevsFixture(t)
	for _, rev := range []string{"merged^3", "main~3", "main~2^"} {
		if got, err := f.s.ResolveRev(context.Background(), testRepo, rev); !errors.Is(err, gitserver.ErrUnknownRev) {
			t.Errorf("ResolveRev(%q) = %+v, %v; want ErrUnknownRev", rev, got, err)
		}
	}
}

// The ancestry walk stops when the request's context ends.
func TestResolveStopsWhenContextEnds(t *testing.T) {
	f := newRevsFixture(t)
	r, err := openBare(f.bare)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := resolve(ctx, r, f.bare, "main~2"); !errors.Is(err, context.Canceled) {
		t.Errorf("resolve(main~2) on an ended context: err = %v, want context.Canceled", err)
	}
	if _, _, err := resolve(ctx, r, f.bare, f.c3[:7]); !errors.Is(err, context.Canceled) {
		t.Errorf("resolve(abbreviated id) on an ended context: err = %v, want context.Canceled", err)
	}
}

// A branch from a request reaches git only as a ref name: one carrying
// revision syntax reads as absent instead of being searched for.
func TestRevParseVerifyTakesRefNamesOnly(t *testing.T) {
	f := newRevsFixture(t)
	ctx := context.Background()
	if sha, found, err := revParseVerify(ctx, f.bare, "refs/heads/user/feature"); err != nil || !found || sha != f.c4 {
		t.Errorf("refs/heads/user/feature = %q, %v, %v; want c4", sha, found, err)
	}
	for _, ref := range []string{"refs/heads/main^{/initial}", "refs/heads/main~1", "refs/heads/main@{0}", "refs/heads/main:README.md"} {
		if sha, found, err := revParseVerify(ctx, f.bare, ref); err != nil || found {
			t.Errorf("revParseVerify(%q) = %q, %v, %v; want absent", ref, sha, found, err)
		}
	}
	if _, err := f.s.BranchManifest(ctx, gitserver.BranchManifestRequest{Repo: testRepo, Branch: "main^{/initial}", DefaultBranch: "main"}); err == nil {
		t.Error("BranchManifest(main^{/initial}) succeeded, want a refusal")
	}
	if _, found, err := f.s.UncoveredDiff(ctx, testRepo, "main^{/initial}"); err != nil || found {
		t.Errorf("UncoveredDiff(main^{/initial}) = %v, %v; want nothing", found, err)
	}
}
