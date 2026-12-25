package local

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// commitReviewRepo lands reviews of both land kinds on acme/site through
// the real land pipeline, with commits pushed straight to main around them
// (and one merge land written by hand, as older servers made them). The
// repo is in the truth of the test's storage core (onCore); bare is its
// workbench, where the test writes its commits and sends them on.
type commitReviewRepo struct {
	t      *testing.T
	root   string
	bare   string
	stacks *Stacks
}

func newCommitReviewRepo(t *testing.T) *commitReviewRepo {
	t.Helper()
	onCore(t) // before the review data, which it keys by repo id
	root := t.TempDir()
	if err := repotest.Create(root, "acme", "site"); err != nil {
		t.Fatal(err)
	}
	bare := repotest.Path(root, "acme", "site")
	storeOnCore(t, bare)
	return &commitReviewRepo{t: t, root: root, bare: bare,
		stacks: NewStacks(root, StacksConfig{}, &fakeCallbacks{})}
}

// dir is the repo's cache, where the test reads what the lands wrote.
func (r *commitReviewRepo) dir() string {
	r.t.Helper()
	return coreDir(r.t, r.bare)
}

// catchUp brings the workbench's branches level with the repo's, which
// the lands moved, so the next commits can sit on them.
func (r *commitReviewRepo) catchUp() {
	r.t.Helper()
	gittest.Git(r.t, r.bare, "fetch", "--quiet", "--no-tags", r.dir(), "+refs/heads/*:refs/heads/*")
}

// push writes commits on top of parent ("" for a root) and points ref at
// the last, then sends ref on to the repo. It returns their ids, oldest
// first.
func (r *commitReviewRepo) push(ref, parent string, msgs ...string) []string {
	r.t.Helper()
	r.catchUp()
	cs := make([]gittest.Commit, len(msgs))
	for i, m := range msgs {
		p := parent
		if i > 0 {
			p = gittest.Mark(i)
		}
		cs[i] = gittest.Commit{Parent: p, Message: m,
			Files: map[string]string{strings.ReplaceAll(m, " ", "-") + ".txt": m + "\n"}}
	}
	cs[len(cs)-1].Ref = ref
	shas := gittest.WriteCommits(r.t, r.bare, cs...)
	sendToCore(r.t, r.bare, ref)
	return shas
}

// review saves an open review on branch over shas (oldest first), sitting
// on base.
func (r *commitReviewRepo) review(id, branch, kind string, pos int, base string, shas []string) {
	r.t.Helper()
	tip := shas[len(shas)-1]
	if _, err := storetest.SaveReview(context.Background(), r.bare, &store.Review{
		ReviewID: id, Repo: "acme/site", BranchName: branch, BaseBranch: "main", PositionInStack: pos,
		AuthorULID: "01HAAAAAAAAAAAAAAAAAAAAAAA", Status: store.StatusOpen, DefaultMergeKind: kind,
		Title: id + " title", CreatedAt: "2026-05-27T00:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: tip,
			TipTreeSHA: gittest.Git(r.t, r.bare, "rev-parse", tip+"^{tree}"), BaseSHA: base,
			CommitSHAs: shas, CreatedAt: "2026-05-27T00:00:00Z"}},
	}, ""); err != nil {
		r.t.Fatal(err)
	}
}

func (r *commitReviewRepo) land(branch string) gitserver.LandResult {
	r.t.Helper()
	res, err := r.stacks.Land(context.Background(), gitserver.LandRequest{
		Repo: repotest.RepoID("acme", "site"), Branch: branch,
		LanderULID: "01HBBBBBBBBBBBBBBBBBBBBBBB", DefaultBranch: "main",
		ReviewURLPrefix: "https://gitstack.example/acme/site/reviews/",
	})
	if err != nil {
		r.t.Fatalf("land %s: %v", branch, err)
	}
	return res
}

// pastMergeLand records review id as landed with a merge commit of tip
// into main, the way the retired merge kind landed, and returns the merge.
func (r *commitReviewRepo) pastMergeLand(id, tip string) string {
	r.t.Helper()
	r.catchUp()
	base := r.main()
	merge := gittest.Git(r.t, r.bare, "-c", "user.name=Old Land", "-c", "user.email=old@land",
		"commit-tree", tip+"^{tree}", "-p", base, "-p", tip, "-m", "Merge "+id)
	gittest.Git(r.t, r.bare, "update-ref", "refs/heads/main", merge, base)
	sendToCore(r.t, r.bare, "refs/heads/main")
	if err := storetest.Mutate(context.Background(), r.bare, id, func(rec *store.Review) error {
		rec.Status = store.StatusLanded
		rec.LandedMergeKind = store.MergeKindMerge
		rec.LandedCommitSHA = merge
		rec.LandedAt = time.Now().UTC().Add(time.Minute).Format(time.RFC3339)
		return nil
	}); err != nil {
		r.t.Fatal(err)
	}
	return merge
}

func (r *commitReviewRepo) main() string {
	return gittest.Git(r.t, r.dir(), "rev-parse", "refs/heads/main")
}

func TestReviewForCommit(t *testing.T) {
	r := newCommitReviewRepo(t)
	base := r.push("refs/heads/main", "", "base")[0]
	direct := r.push("refs/heads/main", base, "direct push")[0]

	// Stack 1: R1 squashes, so R2's three rebase-kind commits are replayed
	// onto the squash commit and rewritten.
	f := r.push("refs/heads/feat", direct, "r1 one", "r2 one", "r2 two", "r2 three")
	r.review("R1", "feat", store.MergeKindSquash, 1, direct, f[:1])
	r.review("R2", "feat", store.MergeKindRebase, 2, f[0], f[1:])
	r.land("feat")
	squash := gittest.Git(t, r.dir(), "rev-parse", r.main()+"~3")
	rewritten := strings.Fields(gittest.Git(t, r.dir(), "rev-list", "--reverse", squash+"..main"))
	if len(rewritten) != 3 {
		t.Fatalf("R2 landed %d commits, want 3", len(rewritten))
	}

	// Stack 2: R3 is rebase-kind on the current main, so it fast-forwards.
	g := r.push("refs/heads/feat2", r.main(), "r3 one", "r3 two")
	r.review("R3", "feat2", store.MergeKindRebase, 1, r.main(), g)
	r.land("feat2")
	if r.main() != g[1] {
		t.Fatalf("R3 did not fast-forward: main %s, want %s", r.main(), g[1])
	}

	// Stack 3: R4 landed its two commits with a merge commit, as reviews
	// did before history went linear. Lands no longer make one, so write it.
	h := r.push("refs/heads/feat3", r.main(), "r4 one", "r4 two")
	r.review("R4", "feat3", store.MergeKindMerge, 1, r.main(), h)
	merge := r.pastMergeLand("R4", h[1])

	after := r.push("refs/heads/main", merge, "after")[0]
	stray := r.push("refs/heads/side", base, "never landed")[0]

	s := New(r.root)
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		rev   string
		want  string
		exact bool
	}{
		{"squash commit", squash, "R1", true},
		{"rewritten rebase bottom", rewritten[0], "R2", false},
		{"rewritten rebase middle", rewritten[1], "R2", false},
		{"rewritten rebase tip", rewritten[2], "R2", true},
		{"abbreviated id", rewritten[1][:10], "R2", false},
		{"fast-forward bottom", g[0], "R3", false},
		{"fast-forward tip", g[1], "R3", true},
		{"merged-in commit", h[0], "R4", false},
		{"merge commit", merge, "R4", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := s.ReviewForCommit(ctx, fixtureRepoSite, c.rev)
			if err != nil {
				t.Fatalf("ReviewForCommit: %v", err)
			}
			if got.Record.Review.ReviewID != c.want || got.Exact != c.exact || !strings.HasPrefix(got.SHA, c.rev) || len(got.SHA) != 40 {
				t.Errorf("got %s exact=%v sha=%s; want %s exact=%v", got.Record.Review.ReviewID, got.Exact, got.SHA, c.want, c.exact)
			}
		})
	}
	for _, c := range []struct {
		name string
		rev  string
		want error
	}{
		{"pushed straight to main before the lands", direct, gitserver.ErrReviewNotFound},
		{"the first commit", base, gitserver.ErrReviewNotFound},
		{"pushed straight to main after the lands", after, gitserver.ErrReviewNotFound},
		{"a review's own commit the land rewrote", f[2], gitserver.ErrReviewNotFound},
		{"a commit on another branch", stray, gitserver.ErrReviewNotFound},
		{"no such commit", strings.Repeat("d", 40), gitserver.ErrUnknownRev},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := s.ReviewForCommit(ctx, fixtureRepoSite, c.rev)
			if !errors.Is(err, c.want) {
				t.Errorf("ReviewForCommit = %s, %v; want %v", got.Record.Review.ReviewID, err, c.want)
			}
		})
	}
	if _, err := s.ReviewForCommit(ctx, gitserver.RepoID{Namespace: "acme", Name: "nope"}, base); !errors.Is(err, gitserver.ErrRepoNotFound) {
		t.Errorf("unknown repo err = %v; want ErrRepoNotFound", err)
	}

	// A landed commit's full id is one indexed lookup; another commit
	// misses it and scans the landed records.
	qctx, queries := reviewdbtest.CountQueries(ctx)
	if got, err := s.ReviewForCommit(qctx, fixtureRepoSite, squash); err != nil || got.Record.Review.ReviewID != "R1" {
		t.Fatalf("squash commit = %s, %v", got.Record.Review.ReviewID, err)
	}
	if q := queries(); len(q) != 1 || !strings.Contains(q[0], "landed_commit_sha = $6") {
		t.Errorf("a landed commit cost %q; want the landed-commit lookup alone", q)
	}
	if got, err := s.ReviewForCommit(qctx, fixtureRepoSite, rewritten[1]); err != nil || got.Record.Review.ReviewID != "R2" {
		t.Fatalf("rewritten middle = %s, %v", got.Record.Review.ReviewID, err)
	}
	if q := queries(); len(q) != 2 {
		t.Errorf("a commit inside a landed range cost %q; want the lookup, then the scan", q)
	}
}

var fixtureRepoSite = repotest.RepoID("acme", "site")
