package local

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// The commit list is the same before and after the switch, by the new
// titles, and each commit is in it once.
func TestRewriteCommits(t *testing.T) {
	ctx := context.Background()
	w := newLeakRepo(t)
	c := w.commits
	// A branch on top of main, and the secret in a commit's own title that
	// only R2 keeps.
	wl, err := lockRepo(ctx, w.repo, w.bare)
	if err != nil {
		t.Fatal(err)
	}
	commit := func(parent, title string) string {
		return bareGit(t, wl.Dir(), "-c", "user.name=A", "-c", "user.email=a@example.com", "commit-tree", "-p", parent, "-m", title, parent+"^{tree}")
	}
	side, kept := commit(c[3], "on the side"), commit(c[2], "say "+leaked)
	bareGit(t, wl.Dir(), "update-ref", "refs/heads/side", side)
	bareGit(t, wl.Dir(), "-c", "user.name=A", "-c", "user.email=a@example.com", "tag", "-a", "-m", "one", "v1", c[2])
	bareGit(t, wl.Dir(), "update-ref", "refs/gitstack/reviews/R2/patchsets/2", kept)
	if err := wl.End(ctx); err != nil {
		t.Fatal(err)
	}
	rw, to := w.check()

	row := func(old, title, review string) gitserver.RewrittenCommit {
		return gitserver.RewrittenCommit{Old: old, New: to[old], Title: title, ReviewID: review}
	}
	want := []gitserver.RewrittenBranch{
		{Ref: "refs/heads/main", Total: 3, Commits: []gitserver.RewrittenCommit{row(c[4], "later", "R4"), row(c[3], "drop config", "R3"), row(c[2], "add config", "R2")}},
		{Ref: "refs/heads/side", Total: 1, Commits: []gitserver.RewrittenCommit{row(side, "on the side", "")}},
		{Ref: gitserver.RewrittenInReviews, Total: 1, Commits: []gitserver.RewrittenCommit{row(kept, "say "+blanked, "R2")}},
	}
	list := func(req gitserver.RewriteCommitsRequest) []gitserver.RewrittenBranch {
		t.Helper()
		req.Repo, req.ID = w.repo, rw.ID
		got, err := w.s.RewriteCommits(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	same := func(a, b gitserver.RewrittenBranch) bool {
		return a.Ref == b.Ref && a.Total == b.Total && slices.Equal(a.Commits, b.Commits)
	}
	if got := list(gitserver.RewriteCommitsRequest{Limit: 10}); !slices.EqualFunc(got, want, same) {
		t.Errorf("while it waits:\n%+v\nwant\n%+v", got, want)
	}
	// The limit is for all of them, and the counts stay.
	if got := list(gitserver.RewriteCommitsRequest{Limit: 2}); len(got) != 3 || len(got[0].Commits) != 2 || len(got[1].Commits) != 0 || got[1].Total != 1 {
		t.Errorf("two of them: %+v", got)
	}
	if got := list(gitserver.RewriteCommitsRequest{Ref: "refs/heads/main", Skip: 2, Limit: 10}); len(got) != 1 || !slices.Equal(got[0].Commits, want[0].Commits[2:]) {
		t.Errorf("the rest of main: %+v", got)
	}
	if got, err := w.s.GetRewrite(ctx, w.repo, rw.ID); err != nil || got.ID != rw.ID || len(got.Moved) != 0 {
		t.Errorf("the rewrite: %+v, %v", got, err)
	}

	if _, err := w.apply(rw.ID); err != nil {
		t.Fatal(err)
	}
	if got := list(gitserver.RewriteCommitsRequest{Limit: 10}); !slices.EqualFunc(got, want, same) {
		t.Errorf("once applied:\n%+v\nwant\n%+v", got, want)
	}
	if _, err := w.s.UndoRewrite(ctx, w.repo, rw.ID, operator); err != nil {
		t.Fatal(err)
	}
	if got := list(gitserver.RewriteCommitsRequest{Limit: 10}); len(got) != 0 {
		t.Errorf("once taken back: %+v", got)
	}
}

// A push while a rewrite waits is named, since it can no longer be applied.
func TestGetRewriteMoved(t *testing.T) {
	ctx := context.Background()
	w := newLeakRepo(t)
	rw, _ := w.check()
	bareGit(t, w.bare, "update-ref", "refs/heads/new", w.commits[0])
	sendToCore(t, w.bare, "refs/heads/new")
	got, err := w.s.GetRewrite(ctx, w.repo, rw.ID)
	if err != nil || strings.Join(got.Moved, " ") != "refs/heads/new" {
		t.Errorf("moved %v, %v", got.Moved, err)
	}
	_, err = w.s.GetRewrite(ctx, w.repo, "none")
	wantRewriteRefusal(t, err, gitserver.RewriteNotFound)
}

// A waiting rewrite's commits diff against the ones that replace them, and
// nothing but that reads the history it holds.
func TestRewriteDiffs(t *testing.T) {
	ctx := context.Background()
	w := newLeakRepo(t)
	rw, to := w.check()
	old := w.commits[2]
	rng := gitserver.DiffRange{Base: old, Tip: to[old], Rewrite: rw.ID}

	list, err := w.s.FileList(ctx, w.repo, rng)
	if err != nil || !slices.Equal(list.Files, []gitserver.FileChange{{Path: "config", Status: "M", Added: 1, Removed: 1}}) {
		t.Errorf("the files: %+v, %v", list, err)
	}
	files, err := w.s.RewriteFiles(ctx, w.repo, rw.ID, 10)
	if err != nil || len(files) != 1 || files[0] != (gitserver.RewrittenFileChange{FileChange: list.Files[0], Old: old, New: to[old]}) {
		t.Errorf("the newest change of each file: %+v, %v", files, err)
	}
	var diff strings.Builder
	req := gitserver.FileDiffRequest{Repo: w.repo, Range: rng, Path: "config", MaxBytes: 1 << 20}
	if _, err := w.s.FileDiff(ctx, req, &diff); err != nil || !strings.Contains(diff.String(), "-"+leaked+"\n+"+blanked+"\n") {
		t.Errorf("the diff: %s, %v", diff.String(), err)
	}
	for sha, want := range map[string]string{old: leaked, to[old]: blanked} {
		_, rd, err := w.s.DiffBlob(ctx, gitserver.BlobRequest{Repo: w.repo, Commit: sha, Path: "config", Rewrite: rw.ID})
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(rd)
		rd.Close()
		if err != nil || string(body) != want+"\n" {
			t.Errorf("config in %s: %q, %v", sha, body, err)
		}
	}
	if _, err := w.s.FileList(ctx, w.repo, gitserver.DiffRange{Base: old, Tip: to[old]}); err == nil {
		t.Error("the repo itself has the new commit already")
	}

	if _, err := w.apply(rw.ID); err != nil {
		t.Fatal(err)
	}
	_, err = w.s.FileList(ctx, w.repo, rng)
	wantRewriteRefusal(t, err, gitserver.RewriteNotFound)
}
