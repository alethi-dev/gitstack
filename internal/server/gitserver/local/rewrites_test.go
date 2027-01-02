package local

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local/rewrite"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local/rewrite/rewritetest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
)

const (
	leaked  = "hunter2-secret"
	blanked = "xxxxxxxxxxxxxx"
	owner   = "01HX0000000000000000000001"
	comment = "01HZ0000000000000000000C01"
)

// fakeRewriter is the app's part, recording what it is told.
type fakeRewriter struct {
	commit  error
	update  error
	applied []gitserver.AppliedRewrite
	updated []gitserver.RewrittenRepo

	// The GitHub mirror, for a test that has one.
	github string
	rules  map[string]string
	refuse error
	push   func(context.Context, gitserver.RepoID, []gitserver.MirrorMove) ([]gitserver.MirrorOutcome, error)
	pushed []gitserver.MirrorMove
}

func (f *fakeRewriter) CommitRewrite(_ context.Context, _ refstore.Tx, rw gitserver.AppliedRewrite) error {
	f.applied = append(f.applied, rw)
	return f.commit
}

func (f *fakeRewriter) UpdateRewritten(_ context.Context, rw gitserver.RewrittenRepo) error {
	f.updated = append(f.updated, rw)
	return f.update
}

// leakRepo is a repo whose main landed a secret in R2 and took it out
// again in R3, with an open stack (R1) from before the secret.
type leakRepo struct {
	t       *testing.T
	s       *Server
	app     *fakeRewriter
	repo    gitserver.RepoID
	root    string
	bare    string                     // the workbench
	edit    func(stream string) string // what the owner's rewrite does
	commits []string
}

func newLeakRepo(t *testing.T) *leakRepo {
	t.Helper()
	onCore(t)
	root := t.TempDir()
	if err := repotest.Create(root, "acme", "leak"); err != nil {
		t.Fatal(err)
	}
	w := &leakRepo{t: t, root: root, app: &fakeRewriter{}, edit: func(s string) string { return strings.ReplaceAll(s, leaked, blanked) }, repo: repotest.RepoID("acme", "leak"), bare: repotest.Path(root, "acme", "leak")}
	w.s = New(root, WithRewriter(w.app))
	const ident = "A <a@example.com>"
	when := time.Date(2026, 5, 20, 10, 0, 0, 0, time.UTC)
	w.commits = gittest.WriteCommits(t, w.bare,
		gittest.Commit{Ref: "refs/heads/main", When: when, Ident: ident, Message: "one", Files: map[string]string{"a": "a\n"}},
		gittest.Commit{Ref: "refs/heads/early", Parent: gittest.Mark(1), When: when, Ident: ident, Message: "early", Files: map[string]string{"b": "b\n"}},
		gittest.Commit{Ref: "refs/heads/main", Parent: gittest.Mark(1), When: when, Ident: ident, Message: "add config", Files: map[string]string{"config": leaked + "\n"}},
		gittest.Commit{Ref: "refs/heads/main", Parent: gittest.Mark(3), When: when, Ident: ident, Message: "drop config", Files: map[string]string{"config": "none\n"}},
		gittest.Commit{Ref: "refs/heads/main", Parent: gittest.Mark(4), When: when, Ident: ident, Message: "later", Files: map[string]string{"a": "a2\n"}},
	)
	ctx := context.Background()
	for i, r := range []struct {
		branch, status string
		base, tip      string
	}{
		{"early", store.StatusOpen, w.commits[0], w.commits[1]},
		{"leak", store.StatusLanded, "", w.commits[2]}, // on main itself, so no base is on record
		{"fix", store.StatusLanded, w.commits[2], w.commits[3]},
		{"later", store.StatusLanded, w.commits[3], w.commits[4]},
	} {
		id := "R" + string(rune('1'+i))
		rev := &store.Review{ReviewID: id, Repo: "acme/leak", BranchName: r.branch, BaseBranch: "main", PositionInStack: 1, AuthorULID: owner,
			Title: r.branch, Status: r.status, CreatedAt: "2026-05-20T10:00:00Z", DefaultMergeKind: store.MergeKindSquash,
			Patchsets: []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial, BaseSHA: r.base, TipSHA: r.tip, TipTreeSHA: w.tree(r.tip),
				CommitSHAs: []string{r.tip}, CreatedAt: "2026-05-20T10:00:00Z"}}}
		if r.base != "" {
			rev.Patchsets[0].BaseTreeSHA = w.tree(r.base)
		}
		if r.status == store.StatusLanded {
			rev.LandedAt, rev.LandedMergeKind, rev.LandedCommitSHA, rev.LandedByULID = "2026-05-20T11:00:00Z", store.MergeKindSquash, r.tip, owner
			rev.LandedBaseSHA = cmp.Or(r.base, w.commits[0])
		}
		if _, err := storetest.SaveReview(ctx, w.bare, rev, ""); err != nil {
			t.Fatal(err)
		}
		if err := store.WritePatchsetPin(ctx, w.bare, id, 1, r.tip); err != nil {
			t.Fatal(err)
		}
		body, err := manifest.MarshalBlob(&manifest.Manifest{Branch: r.branch, BranchTip: r.tip, Reviews: []manifest.ManifestRow{{ReviewID: id, TipSHA: r.tip}}})
		if err != nil {
			t.Fatal(err)
		}
		blob, err := refs.HashObject(ctx, w.bare, body)
		if err != nil {
			t.Fatal(err)
		}
		ref, _ := refs.ManifestRef(r.branch)
		bareGit(t, w.bare, "update-ref", ref, blob)
		storetest.RecordManifest(t, w.bare, r.branch)
	}
	op, _ := json.Marshal(map[string]any{"op": "comment_created", "op_id": "01HY0000000000000000000P01", "comment_id": comment, "author": owner,
		"body": "is this real?", "created_at": "2026-05-20T10:30:00Z",
		"anchor": ops.Anchor{Kind: ops.AnchorLine, CommitSHA: w.commits[2], File: "config", StartLine: 1, EndLine: 1}})
	h, err := storetest.Open(ctx, w.bare)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if err := store.Apply(ctx, h, func(wr store.Writer) error {
		return wr.AppendOps(ctx, store.OpBundle{ReviewID: "R2", AuthorULID: owner, Ops: []json.RawMessage{op}, At: when})
	}); err != nil {
		t.Fatal(err)
	}
	storeOnCore(t, w.bare)
	return w
}

func (w *leakRepo) tree(sha string) string { return bareGit(w.t, w.bare, "rev-parse", sha+"^{tree}") }

func (w *leakRepo) truth() map[string]string { return testCore.Truth(w.t, w.repo.ID) }

// upload is the request an owner sends who replaced the secret.
func (w *leakRepo) upload() (gitserver.CheckRewriteRequest, map[string]string) {
	w.t.Helper()
	dir := coreDir(w.t, w.bare)
	now, _, err := refsAndHead(context.Background(), dir)
	if err != nil {
		w.t.Fatal(err)
	}
	var names []string
	for name := range now {
		if !strings.HasSuffix(name, "/manifest") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	bundle, commits := rewritetest.Upload(w.t, dir, names, w.edit)
	f, err := os.Open(bundle)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { f.Close() })
	return gitserver.CheckRewriteRequest{Repo: w.repo, Bundle: f, CommitMap: strings.NewReader(rewritetest.CommitMap(commits)),
		Lease: rewrite.Leased(now), ActorULID: owner}, commits
}

func (w *leakRepo) check() (gitserver.Rewrite, map[string]string) {
	w.t.Helper()
	req, commits := w.upload()
	rw, err := w.s.CheckRewrite(context.Background(), req)
	if err != nil {
		w.t.Fatal(err)
	}
	return rw, commits
}

func (w *leakRepo) apply(id string) (gitserver.Rewrite, error) {
	return w.s.ApplyRewrite(context.Background(), gitserver.ApplyRewriteRequest{Repo: w.repo, ID: id, ActorULID: owner, Reason: "a key leaked"})
}

func wantRewriteRefusal(t *testing.T, err error, code string) {
	t.Helper()
	var r *gitserver.RewriteRefusal
	if !errors.As(err, &r) || r.Code != code {
		t.Fatalf("got %v, want a %s refusal", err, code)
	}
}

func TestRewrite(t *testing.T) {
	ctx := context.Background()
	w := newLeakRepo(t)
	before := w.truth()
	rw, commits := w.check()
	// A folder's listing is kept in memory by its commit's id, and answers
	// from there without a look at the repo.
	listing := gitserver.ListTreesRequest{Repo: w.repo, Commit: w.commits[2], Paths: []string{""}}
	if _, err := w.s.ListTrees(ctx, listing); err != nil {
		t.Fatal(err)
	}

	// The check changes nothing anyone reads.
	if got := w.truth(); !maps.Equal(got, before) {
		t.Fatalf("the check moved refs: %v", got)
	}
	r := rw.Report
	if rw.State != gitserver.RewriteVerified || r.Rewritten != 3 || len(r.Blocking) != 0 || len(r.Lost) != 0 ||
		!slices.Equal(r.Files, []gitserver.RewrittenFile{{Path: "config", Commits: 1, Old: w.commits[2], New: commits[w.commits[2]]}}) ||
		!slices.Equal(r.Diffs, []gitserver.RewrittenPatchset{{ReviewID: "R2", Patchset: 1}, {ReviewID: "R3", Patchset: 1}}) ||
		!slices.Equal(r.Comments, []gitserver.RewrittenFileComment{{ReviewID: "R2", CommentID: comment, File: "config"}}) || r.CommentCount != 1 {
		t.Fatalf("the report: %+v", rw)
	}
	req, _ := w.upload()
	_, err := w.s.CheckRewrite(ctx, req)
	wantRewriteRefusal(t, err, gitserver.RewriteWaiting)

	old := w.commits
	rw, err = w.apply(rw.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rw.State != gitserver.RewriteDone || rw.AppliedBy != owner || rw.Reason != "a key leaked" ||
		len(rw.Report.Files) != 0 || rw.Report.FileCount != 1 || rw.Report.Comments[0].File != "" || rw.Report.Comments[0].CommentID != comment {
		t.Errorf("after the switch: %+v", rw)
	}
	if u := w.app.updated; len(u) != 1 || len(u[0].Commits) != 3 || !slices.Equal(u[0].Files, []string{"config"}) {
		t.Errorf("the app was told %+v", u)
	}
	if a := w.app.applied; len(a) != 1 || a[0].OldTip != old[4] || a[0].NewTip != commits[old[4]] || a[0].Rewritten != 3 {
		t.Errorf("the audit got %+v", a)
	}

	// The refs are the mapped ones; the finished stacks' manifests are gone
	// and the open one's is as it was.
	want := map[string]string{"refs/gitstack/branches/early/manifest": before["refs/gitstack/branches/early/manifest"]}
	for name, sha := range before {
		if !strings.HasSuffix(name, "/manifest") {
			want[name] = commits[sha]
		}
	}
	if got := w.truth(); !maps.Equal(got, want) {
		t.Errorf("refs after the switch:\n%v\nwant\n%v", got, want)
	}
	// Nothing the server holds for the repo has the secret or an old id.
	if err := w.s.readRepo(ctx, w.repo, func(dir string) error {
		for _, sha := range []string{old[2], old[3], old[4], bareGit(t, w.bare, "rev-parse", old[2]+":config")} {
			if out := bareGitIn(t, dir, sha+"\n", "cat-file", "--batch-check"); !strings.Contains(out, "missing") {
				t.Errorf("the repo still has %s: %s", sha, out)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if got, err := w.s.ListTrees(ctx, listing); !errors.Is(err, gitserver.ErrUnknownRev) {
		t.Errorf("a removed commit still lists its files: %+v, %v", got, err)
	}

	// The records name the new commits, and the reviews still show.
	rec, err := w.s.Review(ctx, w.repo, "R2")
	if err != nil {
		t.Fatal(err)
	}
	if ps := rec.Review.Patchsets[0]; rec.Review.LandedCommitSHA != commits[old[2]] || ps.TipSHA != commits[old[2]] || ps.BaseSHA != "" || rec.Review.LandedBaseSHA != old[0] || ps.RewriteID != rw.ID {
		t.Errorf("R2 after the switch: %+v", rec.Review)
	}
	if now, err := w.s.RewrittenCommits(ctx, w.repo, old); err != nil || len(now) != 3 || now[old[2]] != commits[old[2]] {
		t.Errorf("old commits became %v, %v", now, err)
	}
	// An old id leads on, in every form a page takes one, and anything else
	// stays unknown.
	for rev, want := range map[string]string{
		old[2]:                       commits[old[2]],
		strings.ToUpper(old[2][:12]): commits[old[2]],
		old[4][:9] + "~1":            commits[old[4]] + "~1",
		strings.Repeat("0", 40):      "",
		"main":                       "",
		"not a rev":                  "",
	} {
		if now, err := w.s.CurrentRev(ctx, w.repo, rev); err != nil || now != want {
			t.Errorf("%q is now %q, %v; want %q", rev, now, err, want)
		}
	}
	for _, rev := range []string{old[2], old[2][:10]} {
		if cr, err := w.s.ReviewForCommit(ctx, w.repo, rev); err != nil || cr.Record.Review.ReviewID != "R2" {
			t.Errorf("the review of old commit %s: %+v, %v", rev, cr.Record.Review.ReviewID, err)
		}
	}
	h, err := store.Open(ctx, store.Repo{ID: w.repo.ID, Bare: coreDir(t, w.bare)})
	if err != nil {
		t.Fatal(err)
	}
	dangling, err := store.FindDanglingPatchsets(ctx, h, coreDir(t, w.bare), nil)
	h.Close()
	if err != nil || len(dangling) != 0 {
		t.Errorf("patchsets whose commits are missing: %v, %v", dangling, err)
	}

	// The replaced store is marked, and due for the purge in a week.
	mk, err := repocache.ReadMarker(ctx, testCore.Objects, w.repo.ID, rw.ID)
	var kept store.NewRewrite
	if err != nil || json.Unmarshal(mk.Rewrite, &kept) != nil || len(kept.Commits) != 3 || len(kept.RemovedBlobs) != 1 || len(kept.RemovedPaths) != 1 {
		t.Errorf("the marker: %+v, %v", mk, err)
	}
	// Applying it again is no work and no error.
	if again, err := w.apply(rw.ID); err != nil || again.State != gitserver.RewriteDone || len(w.app.applied) != 1 {
		t.Errorf("apply again: %+v, %v", again, err)
	}
	// The repo takes writes.
	if err := w.s.ArchiveRepo(ctx, gitserver.ArchiveRepoRequest{Repo: w.repo}); !errors.Is(err, errNoArchiver) {
		t.Error(err)
	}
	wl, err := lockRepo(ctx, w.repo, w.bare)
	if err != nil {
		t.Fatal(err)
	}
	if err := refs.UpdateRef(wl.Context(ctx), wl.Dir(), "refs/heads/new", want["refs/heads/main"], ""); err != nil {
		t.Error(err)
	}
	if err := wl.End(ctx); err != nil {
		t.Fatal(err)
	}
	if got := w.truth()["refs/heads/new"]; got != want["refs/heads/main"] {
		t.Errorf("a branch made after the switch is at %q", got)
	}
}

// Whatever stops a rewrite leaves the repo as it was.
func TestRewriteRefused(t *testing.T) {
	ctx := context.Background()
	w := newLeakRepo(t)
	rw, _ := w.check()

	w.app.commit = errors.New("the audit log is down")
	if _, err := w.apply(rw.ID); !errors.Is(err, w.app.commit) {
		t.Fatalf("with the audit failing: %v", err)
	}
	w.app.commit = nil
	if rec, err := w.s.Review(ctx, w.repo, "R2"); err != nil || rec.Review.LandedCommitSHA != w.commits[2] {
		t.Fatalf("R2 after a failed switch: %+v, %v", rec.Review, err)
	}

	bareGit(t, w.bare, "update-ref", "refs/heads/new", w.commits[0])
	sendToCore(t, w.bare, "refs/heads/new")
	_, err := w.apply(rw.ID)
	wantRewriteRefusal(t, err, gitserver.RewriteRefsMoved)

	if err := w.s.CancelRewrite(ctx, w.repo, rw.ID); err != nil {
		t.Fatal(err)
	}
	_, err = w.apply(rw.ID)
	wantRewriteRefusal(t, err, gitserver.RewriteNotFound)
	wantRewriteRefusal(t, w.s.CancelRewrite(ctx, w.repo, rw.ID), gitserver.RewriteNotFound)
	if rec, err := w.s.Review(ctx, w.repo, "R2"); err != nil || rec.Review.LandedCommitSHA != w.commits[2] {
		t.Fatalf("R2 after the refusals: %+v, %v", rec.Review, err)
	}
}

// An open stack on commits that change is reported, and nothing is kept.
func TestRewriteBlockedByAStack(t *testing.T) {
	ctx := context.Background()
	w := newLeakRepo(t)
	if err := storetest.Mutate(ctx, w.bare, "R4", func(r *store.Review) error {
		r.Status, r.LandedAt, r.LandedCommitSHA, r.LandedMergeKind, r.LandedByULID = store.StatusOpen, "", "", "", ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	bareGit(t, w.bare, "update-ref", "refs/heads/later", w.commits[4])
	sendToCore(t, w.bare, "refs/heads/later")
	rw, _ := w.check()
	if rw.ID != "" || !slices.Equal(rw.Report.Blocking, []string{"later (R4)"}) {
		t.Fatalf("a rewrite under an open stack: %+v", rw)
	}
	if all, err := w.s.ListRewrites(ctx, w.repo); err != nil || len(all) != 0 {
		t.Errorf("kept %v, %v", all, err)
	}
}

// A step that fails after the switch is done again by the job, and the old
// files are held until it is.
func TestRewriteStepsAreResumed(t *testing.T) {
	ctx := context.Background()
	w := newLeakRepo(t)
	rw, _ := w.check()
	w.app.update = errors.New("the app tables are down")
	rw, err := w.apply(rw.ID)
	if err != nil {
		t.Fatal(err)
	}
	app := rw.Steps[gitserver.RewriteStepApp]
	if rw.State != gitserver.RewriteSwitched || app.Finished() || app.Error == "" || !rw.Steps[gitserver.RewriteStepMarker].Finished() {
		t.Fatalf("after a failed step: %+v", rw)
	}
	if _, tried := rw.Steps[gitserver.RewriteStepFiles]; tried {
		t.Error("the old files were let go with a step left")
	}
	w.app.update = nil
	w.s.RewriteJob().Run(ctx)
	all, err := w.s.ListRewrites(ctx, w.repo)
	if err != nil || len(all) != 1 || all[0].State != gitserver.RewriteDone || all[0].Steps[gitserver.RewriteStepApp].Tries != 2 {
		t.Fatalf("after the job: %+v, %v", all, err)
	}
}

func (f *fakeRewriter) MirrorRules(_ context.Context, _ gitserver.RepoID, branches []string) (string, map[string]string, error) {
	return f.github, f.rules, nil
}

func (f *fakeRewriter) PushMirror(ctx context.Context, repo gitserver.RepoID, moves []gitserver.MirrorMove) error {
	f.pushed = append(f.pushed, moves...)
	if f.refuse != nil {
		return f.refuse
	}
	outs, err := f.push(ctx, repo, moves)
	for _, out := range outs {
		if !out.OK {
			return errors.New(out.Error)
		}
	}
	return err
}
