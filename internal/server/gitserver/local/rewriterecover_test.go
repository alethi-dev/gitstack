package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
)

const operator = "01HY0000000000000000000OP1"

// records is every review of the repo as a page reads it, and the
// comment's commit.
func (w *leakRepo) records() string {
	w.t.Helper()
	ctx := context.Background()
	var out []any
	for _, id := range []string{"R1", "R2", "R3", "R4"} {
		rec, err := w.s.Review(ctx, w.repo, id)
		if err != nil {
			w.t.Fatal(err)
		}
		out = append(out, rec.Review)
	}
	h, err := store.Open(ctx, store.Repo{ID: w.repo.ID, Bare: coreDir(w.t, w.bare)})
	if err != nil {
		w.t.Fatal(err)
	}
	defer h.Close()
	ops, err := h.ReviewOps(ctx, "R2")
	if err != nil {
		w.t.Fatal(err)
	}
	b, err := json.Marshal(append(out, ops))
	if err != nil {
		w.t.Fatal(err)
	}
	return string(b)
}

func (w *leakRepo) serves(sha, content string) {
	w.t.Helper()
	b, err := w.s.File(context.Background(), w.repo, sha, "config")
	if content == "" {
		if err == nil {
			w.t.Errorf("config at %s: %q, %v; want an error", sha, b.Content, err)
		}
		return
	}
	if err != nil || string(b.Content) != content+"\n" {
		w.t.Errorf("config at %s: %q, %v; want %q", sha, b.Content, err, content)
	}
}

// An undo puts back every ref and every record as it was, and the repo can
// be rewritten again after it.
func TestUndoRewrite(t *testing.T) {
	ctx := context.Background()
	w := newLeakRepo(t)
	refs, records := w.truth(), w.records()
	rw, commits := w.check()
	if _, err := w.s.UndoRewrite(ctx, w.repo, rw.ID, operator); err == nil {
		t.Fatal("undid a rewrite that was not applied")
	}
	if _, err := w.apply(rw.ID); err != nil {
		t.Fatal(err)
	}
	if w.records() == records {
		t.Fatal("the rewrite changed no record, so an undo proves nothing")
	}
	w.serves(commits[w.commits[2]], blanked)

	w.app.commit = errors.New("the audit log is down")
	if _, err := w.s.UndoRewrite(ctx, w.repo, rw.ID, operator); !errors.Is(err, w.app.commit) {
		t.Fatalf("an undo with the audit failing: %v", err)
	}
	w.app.commit = nil
	w.serves(commits[w.commits[2]], blanked)

	un, err := w.s.UndoRewrite(ctx, w.repo, rw.ID, operator)
	if err != nil {
		t.Fatal(err)
	}
	if un.State != gitserver.RewriteUndone || un.UndoneBy != operator || un.UndoneAt.IsZero() {
		t.Errorf("after the undo: %+v", un)
	}
	if got := w.truth(); !maps.Equal(got, refs) {
		t.Errorf("refs after the undo:\n%v\nwant\n%v", got, refs)
	}
	if got := w.records(); got != records {
		t.Errorf("records after the undo:\n%s\nwant\n%s", got, records)
	}
	w.serves(w.commits[2], leaked)
	w.serves(commits[w.commits[2]], "")
	if now, err := w.s.CurrentRev(ctx, w.repo, w.commits[2]); err != nil || now != "" {
		t.Errorf("an old commit still leads to %q, %v", now, err)
	}
	last := w.app.updated[len(w.app.updated)-1]
	if last.Commits[commits[w.commits[2]]] != w.commits[2] || last.Files == nil {
		t.Errorf("the app was told %+v", last)
	}
	if a := w.app.applied[len(w.app.applied)-1]; !a.Undone || a.NewTip != w.commits[4] {
		t.Errorf("the audit got %+v", a)
	}
	if again, err := w.s.UndoRewrite(ctx, w.repo, rw.ID, operator); err != nil || again.State != gitserver.RewriteUndone {
		t.Errorf("undo again: %+v, %v", again, err)
	}

	next, _ := w.check()
	if done, err := w.apply(next.ID); err != nil || done.State != gitserver.RewriteDone {
		t.Fatalf("a rewrite after an undo: %+v, %v", done, err)
	}
	w.serves(w.commits[2], "")
}

// A comment made on the new history is on the old one after an undo.
func TestUndoRewriteKeepsNewComments(t *testing.T) {
	ctx := context.Background()
	w := newLeakRepo(t)
	rw, commits := w.check()
	if _, err := w.apply(rw.ID); err != nil {
		t.Fatal(err)
	}
	h, err := store.Open(ctx, store.Repo{ID: w.repo.ID, Bare: coreDir(t, w.bare)})
	if err != nil {
		t.Fatal(err)
	}
	op := json.RawMessage(`{"op":"comment_created","op_id":"01HY0000000000000000000P02","comment_id":"01HY0000000000000000000C02","author":"` + owner +
		`","body":"after","created_at":"2026-05-21T10:30:00Z","anchor":{"kind":"line","commit_sha":"` + commits[w.commits[3]] + `","file":"config","start_line":1,"end_line":1}}`)
	err = store.Apply(ctx, h, func(wr store.Writer) error {
		return wr.AppendOps(ctx, store.OpBundle{ReviewID: "R3", AuthorULID: owner, Ops: []json.RawMessage{op}, At: time.Now()})
	})
	h.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.UndoRewrite(ctx, w.repo, rw.ID, operator); err != nil {
		t.Fatal(err)
	}
	if h, err = store.Open(ctx, store.Repo{ID: w.repo.ID, Bare: coreDir(t, w.bare)}); err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	got, err := h.ReviewOps(ctx, "R3")
	if b, _ := json.Marshal(got); err != nil || !strings.Contains(string(b), "after") || !strings.Contains(string(b), w.commits[3]) || strings.Contains(string(b), commits[w.commits[3]]) {
		t.Errorf("the comment after the undo: %s, %v", b, err)
	}
}

// Work done since a rewrite is never thrown away by an undo.
func TestUndoRewriteAfterAPush(t *testing.T) {
	ctx := context.Background()
	w := newLeakRepo(t)
	rw, commits := w.check()
	if _, err := w.apply(rw.ID); err != nil {
		t.Fatal(err)
	}
	wl, err := lockRepo(ctx, w.repo, w.bare)
	if err != nil {
		t.Fatal(err)
	}
	bareGit(t, wl.Dir(), "update-ref", "refs/heads/new", commits[w.commits[4]])
	if err := wl.End(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = w.s.UndoRewrite(ctx, w.repo, rw.ID, operator)
	wantRewriteRefusal(t, err, gitserver.RewriteRefsMoved)
}

func TestUndoRewriteWithoutTheOldFiles(t *testing.T) {
	ctx := context.Background()
	w := newLeakRepo(t)
	rw, _ := w.check()
	if _, err := w.s.ApplyRewrite(ctx, gitserver.ApplyRewriteRequest{Repo: w.repo, ID: rw.ID, ActorULID: owner, DeleteNow: true}); err != nil {
		t.Fatal(err)
	}
	if err := testCore.Refs.Purge(ctx, w.repo.ID, 0); err != nil {
		t.Fatal(err)
	}
	_, err := w.s.UndoRewrite(ctx, w.repo, rw.ID, operator)
	wantRewriteRefusal(t, err, gitserver.RewriteFilesGone)
}

func TestSkipRewriteStep(t *testing.T) {
	ctx := context.Background()
	w := newLeakRepo(t)
	rw, _ := w.check()
	w.app.update = errors.New("the app tables are down")
	if _, err := w.apply(rw.ID); err != nil {
		t.Fatal(err)
	}
	_, err := w.s.SkipRewriteStep(ctx, w.repo, rw.ID, gitserver.RewriteStepMarker, operator)
	wantRewriteRefusal(t, err, gitserver.RewriteStepRequired)
	got, err := w.s.SkipRewriteStep(ctx, w.repo, rw.ID, gitserver.RewriteStepApp, operator)
	if err != nil {
		t.Fatal(err)
	}
	if st := got.Steps[gitserver.RewriteStepApp]; got.State != gitserver.RewriteDone || st.SkippedBy != operator || !st.Finished() {
		t.Errorf("after the skip: %+v", got)
	}
	_, err = w.s.SkipRewriteStep(ctx, w.repo, rw.ID, gitserver.RewriteStepApp, operator)
	wantRewriteRefusal(t, err, gitserver.RewriteNotFound)
}

// A database restored to before a rewrite serves nothing of the repo, not
// even the old history, until the rewrite is applied again.
func TestRecoverRewrite(t *testing.T) {
	ctx := context.Background()
	w := newLeakRepo(t)
	_, err := w.s.RecoverRewrite(ctx, w.repo, operator)
	wantRewriteRefusal(t, err, gitserver.RewriteNotFound)
	rw, commits := w.check()
	if _, err := w.apply(rw.ID); err != nil {
		t.Fatal(err)
	}
	refs, records := w.truth(), w.records()

	// An undo without its marks leaves the database as it was before the
	// rewrite, and the bucket as it is after it.
	on, err := testCore.Refs.StoreOf(ctx, w.repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.UndoRewrite(ctx, w.repo, rw.ID, operator); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"repos/" + w.repo.ID + "/restored-" + rw.ID + ".json", "repos/" + on + "/left-" + rw.ID + ".json"} {
		if err := testCore.Objects.Delete(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	testCore.Manager.Drop(w.repo.ID)
	audit, err := repocache.Audit(ctx, testCore.Refs, testCore.Objects)
	if err != nil || audit.Replaced[w.repo.ID] != rw.ID {
		t.Errorf("the audit: replaced %v, %v", audit.Replaced, err)
	}
	if b, err := w.s.File(ctx, w.repo, w.commits[2], "config"); err == nil {
		t.Fatalf("the restored database serves %q", b.Content)
	}

	got, err := w.s.RecoverRewrite(ctx, w.repo, operator)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != rw.ID || got.State != gitserver.RewriteDone || got.AppliedBy != owner || got.Reason != "a key leaked" {
		t.Errorf("after the recovery: %+v", got)
	}
	if got := w.truth(); !maps.Equal(got, refs) {
		t.Errorf("refs after the recovery:\n%v\nwant\n%v", got, refs)
	}
	if got := w.records(); got != records {
		t.Errorf("records after the recovery:\n%s\nwant\n%s", got, records)
	}
	w.serves(w.commits[2], "")
	w.serves(commits[w.commits[2]], blanked)
	if a := w.app.applied[len(w.app.applied)-1]; !a.Recovered || a.ActorULID != operator {
		t.Errorf("the audit got %+v", a)
	}
}

// A patchset that names a removed commit, as a restore of the review data
// alone would leave it, is set to the new commit and not dropped.
func TestRepairFollowsARewrite(t *testing.T) {
	ctx := context.Background()
	w := newLeakRepo(t)
	rw, commits := w.check()
	if _, err := w.apply(rw.ID); err != nil {
		t.Fatal(err)
	}
	want := w.records()
	wl, err := lockRepo(ctx, w.repo, w.bare)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wl.End(ctx) }()
	h, err := store.Open(ctx, store.Repo{ID: w.repo.ID, Bare: wl.Dir()})
	if err != nil {
		t.Fatal(err)
	}
	tree := ""
	err = store.Mutate(ctx, h, "R3", func(r *store.Review) error {
		ps := &r.Patchsets[0]
		tree = ps.TipTreeSHA
		ps.TipSHA, ps.BaseSHA, ps.CommitSHAs, ps.TipTreeSHA = w.commits[3], w.commits[2], []string{w.commits[3]}, w.tree(w.commits[3])
		r.Patchsets = append(r.Patchsets, store.Patchset{Num: 2, Kind: store.PatchsetKindInitial, TipSHA: strings.Repeat("ab", 20), BaseSHA: w.commits[0], CreatedAt: "2026-05-20T10:00:00Z"})
		return nil
	})
	h.Close()
	if err != nil {
		t.Fatal(err)
	}
	rep, err := socket.ReconcileRepoPushStateIn(ctx, wl, w.repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rep.Repaired.Followed, []string{"R3/1"}) || !slices.Equal(rep.Repaired.Rows, []string{"R3/2"}) || len(rep.Repaired.Refs) != 0 {
		t.Errorf("the repair: %+v", rep.Repaired)
	}
	rec, err := w.s.Review(ctx, w.repo, "R3")
	if err != nil {
		t.Fatal(err)
	}
	if ps := rec.Review.Patchsets; len(ps) != 1 || ps[0].TipSHA != commits[w.commits[3]] || ps[0].BaseSHA != commits[w.commits[2]] ||
		ps[0].TipTreeSHA != tree || !slices.Equal(ps[0].CommitSHAs, []string{commits[w.commits[3]]}) {
		t.Errorf("R3 after the repair: %+v", ps)
	}
	if got := w.records(); got != want {
		t.Errorf("records after the repair:\n%s\nwant\n%s", got, want)
	}
}

// The restored database may still have the rewrite waiting. Nothing takes
// its store away for that.
func TestARewriteTheDatabaseForgotIsNotCancelled(t *testing.T) {
	ctx := context.Background()
	w := newLeakRepo(t)
	rw, _ := w.check()
	mark := []byte("{}")
	if err := testCore.Objects.Put(ctx, "repos/"+w.repo.ID+"/replaced-"+rw.ID+".json", bytes.NewReader(mark), int64(len(mark)), objstore.SumOf(mark)); err != nil {
		t.Fatal(err)
	}
	wantRewriteRefusal(t, w.s.CancelRewrite(ctx, w.repo, rw.ID), gitserver.RewriteBusy)
	all, err := w.s.ListRewrites(ctx, w.repo)
	if err != nil || !slices.ContainsFunc(all, func(r gitserver.Rewrite) bool { return r.ID == rw.ID && r.State == gitserver.RewriteVerified }) {
		t.Errorf("after a refused cancel: %+v, %v", all, err)
	}
}
