package local

import (
	"context"
	"os/exec"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/oklog/ulid/v2"
)

// A replayed patchset base is loose objects in the cache it was replayed
// in. Once that cache is evicted and filled again from the truth, the
// remembered tree is gone from it: the next ReviewDiffBase replays again
// rather than hand out a tree the folder does not hold.
func TestReviewDiffBaseUnderTheStorageCoreAfterAnEviction(t *testing.T) {
	f := newCommitFixtureFor(t, gitserver.RepoIDFor(ulid.Make().String(), "dev", "repo"))
	ctx := context.Background()
	commit := func(parent string, files map[string]string) string {
		t.Helper()
		var entries []refs.TreeEntry
		for name, body := range files {
			sha, err := refs.HashObject(ctx, f.bare, []byte(body))
			if err != nil {
				t.Fatal(err)
			}
			entries = append(entries, refs.TreeEntry{Name: name, SHA: sha})
		}
		tree, err := refs.MakeTree(ctx, f.bare, entries)
		if err != nil {
			t.Fatal(err)
		}
		sha, err := refs.CommitTree(ctx, f.bare, refs.CommitTreeArgs{
			Tree: tree, Parent: parent, AuthorName: "t", AuthorEmail: "t@x", AuthorWhen: "1700000000 +0000",
			CommitterName: "t", CommitterEmail: "t@x", CommitterWhen: "1700000000 +0000", Message: "c"})
		if err != nil {
			t.Fatal(err)
		}
		return sha
	}
	// Patchset 1 changes b on m0; main then moves (c changes) and
	// patchset 2 is the same change rebased onto m1.
	m0 := commit("", map[string]string{"a": "a\n", "b": "b\n", "c": "c\n"})
	p1 := commit(m0, map[string]string{"a": "a\n", "b": "b2\n", "c": "c\n"})
	m1 := commit(m0, map[string]string{"a": "a\n", "b": "b\n", "c": "c2\n"})
	p2 := commit(m1, map[string]string{"a": "a\n", "b": "b3\n", "c": "c2\n"})
	for ref, sha := range map[string]string{"refs/heads/main": m1, "refs/heads/old": p1, "refs/heads/feature": p2} {
		if err := refs.ForceUpdateRef(ctx, f.bare, ref, sha); err != nil {
			t.Fatal(err)
		}
	}
	core := repocachetest.New(t, repocachetest.Options{})
	quietSizes(t)
	core.Store(t, f.repo.ID, f.bare)
	core.Use(t)

	tree := func(sha string) string { return f.git(t, "rev-parse", sha+"^{tree}") }
	req := gitserver.ReviewDiffBaseRequest{Repo: f.repo, ReviewID: "R1", Patchset: 2, Base: "patchset:1", Review: &gitserver.DiffReview{
		BranchName: "feature", BaseBranch: "main",
		Patchsets: []store.Patchset{
			{Num: 1, BaseSHA: m0, BaseTreeSHA: tree(m0), TipSHA: p1, TipTreeSHA: tree(p1)},
			{Num: 2, BaseSHA: m1, BaseTreeSHA: tree(m1), TipSHA: p2, TipTreeSHA: tree(p2)},
		},
	}}
	srv := f.st.srv
	inCache := func(sha string) bool {
		return exec.Command("git", "--git-dir="+core.CacheDir(f.repo.ID), "cat-file", "-e", sha+"^{tree}").Run() == nil
	}
	first, err := srv.ReviewDiffBase(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if first.BaseTreeSHA == tree(p1) || !inCache(first.BaseTreeSHA) {
		t.Fatalf("base = %s: want a replayed tree in the cache, not patchset 1's tip tree", first.BaseTreeSHA)
	}
	if !core.Manager.Drop(f.repo.ID) {
		t.Fatal("the cache was not evicted")
	}
	second, err := srv.ReviewDiffBase(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if second.BaseTreeSHA != first.BaseTreeSHA {
		t.Fatalf("base after the eviction = %s, want the same replay %s", second.BaseTreeSHA, first.BaseTreeSHA)
	}
	if !inCache(second.BaseTreeSHA) {
		t.Fatal("ReviewDiffBase handed out a remembered tree the refilled cache does not hold")
	}
}
