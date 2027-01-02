package reviewdb

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// markApplied marks a rewrite applied, and changes no review.
func markApplied(t *testing.T, db *DB, id string) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(),
		`UPDATE repo_rewrites SET state = 'switched', applied_at = clock_timestamp(), applied_by = 'someone' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
}

func newRewrite(commits map[string]string, removed ...string) store.NewRewrite {
	to := map[string]store.NewCommit{}
	for old, sha := range commits {
		to[old] = store.NewCommit{SHA: sha, Tree: strings.Repeat("e", 40)}
	}
	return store.NewRewrite{
		Rewrite: store.Rewrite{ID: ulid.Make().String(), OldStore: "old", NewStore: "new", CreatedBy: "owner",
			Refs: map[string]string{"refs/heads/main": "m"}, Report: json.RawMessage(`{"commits": 2}`)},
		Commits: to, RemovedBlobs: removed,
	}
}

// A rewrite's map and removed files count from the moment it is applied,
// only for its own repo, and stop when it is cancelled; one may wait at a
// time.
func TestRewriteRecords(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	c := Ready(db)
	repo, other := newAdminRepo(), newAdminRepo()
	a, b, x, y := randomSHA(t), randomSHA(t), randomSHA(t), randomSHA(t)
	file, kept := randomSHA(t), randomSHA(t)
	ask := func(repo store.Repo) (map[string]string, []string) {
		t.Helper()
		commits, err := c.RewrittenCommits(ctx, repo, []string{a, x, y})
		if err != nil {
			t.Fatal(err)
		}
		files, err := c.RemovedBlobs(ctx, repo, []string{file, kept})
		if err != nil {
			t.Fatal(err)
		}
		return commits, files
	}

	dropped := newRewrite(map[string]string{a: b}, file)
	if err := c.RecordRewrite(ctx, repo, dropped); err != nil {
		t.Fatal(err)
	}
	if err := c.RecordRewrite(ctx, repo, newRewrite(nil)); !errors.Is(err, store.ErrRewriteWaiting) {
		t.Fatalf("a second waiting rewrite: %v", err)
	}
	if commits, files := ask(repo); len(commits) != 0 || len(files) != 0 {
		t.Fatalf("a rewrite nobody confirmed counts: %v %v", commits, files)
	}
	if err := c.CancelRewrite(ctx, repo, dropped.ID); err != nil {
		t.Fatal(err)
	}
	if err := c.CancelRewrite(ctx, repo, dropped.ID); !errors.Is(err, store.ErrNoRewrite) {
		t.Fatalf("cancel twice: %v", err)
	}

	rw := newRewrite(map[string]string{a: b, x: y}, file)
	rw.RemovedPaths = map[string]string{file: "config/key"}
	if err := c.RecordRewrite(ctx, repo, rw); err != nil {
		t.Fatal(err)
	}
	markApplied(t, db, rw.ID)
	if commits, files := ask(repo); !maps.Equal(commits, map[string]string{a: b, x: y}) || !slices.Equal(files, []string{file}) {
		t.Fatalf("an applied rewrite: %v %v", commits, files)
	}
	if commits, files := ask(other); len(commits) != 0 || len(files) != 0 {
		t.Fatalf("another repo's answers: %v %v", commits, files)
	}
	if err := c.CancelRewrite(ctx, repo, rw.ID); !errors.Is(err, store.ErrNoRewrite) {
		t.Fatalf("cancel an applied rewrite: %v", err)
	}
	if got, err := c.RemovedFiles(ctx, other, []string{file}); err != nil || len(got) != 0 {
		t.Fatalf("another repo's owner sees the file: %+v, %v", got, err)
	}
	want := store.RemovedFile{SHA: file, Path: "config/key", RewriteID: rw.ID}
	if got, err := c.RemovedFiles(ctx, repo, []string{file, kept}); err != nil || len(got) != 1 || got[0] != want {
		t.Fatalf("the removed file: %+v, %v", got, err)
	}
	if got, err := c.AllowedFiles(ctx, repo, rw.ID); err != nil || len(got) != 0 {
		t.Fatalf("allowed before anyone did: %+v, %v", got, err)
	}
	if held, err := c.AllowBlobs(ctx, other, []string{file}, "owner"); err != nil || held {
		t.Fatalf("another repo's owner allows the file: %v, %v", held, err)
	}
	if held, err := c.AllowBlobs(ctx, repo, []string{kept, file}, "owner"); err != nil || !held {
		t.Fatalf("allow the file: %v, %v", held, err)
	}
	if held, err := c.AllowBlobs(ctx, repo, []string{file}, "another"); err != nil || held {
		t.Fatalf("allow the file twice: %v, %v", held, err)
	}
	for name, ask := range map[string]func() ([]store.RemovedFile, error){
		"removed": func() ([]store.RemovedFile, error) { return c.RemovedFiles(ctx, repo, []string{file}) },
		"allowed": func() ([]store.RemovedFile, error) { return c.AllowedFiles(ctx, repo, rw.ID) },
	} {
		if got, err := ask(); err != nil || len(got) != 1 || got[0].Path != want.Path || got[0].AllowedBy != "owner" || got[0].AllowedAt.IsZero() {
			t.Fatalf("%s files once it is allowed: %+v, %v", name, got, err)
		}
	}
	if commits, files := ask(repo); len(commits) != 2 || len(files) != 0 {
		t.Fatalf("with the file allowed: %v %v", commits, files)
	}

	all, err := c.Rewrites(ctx, repo)
	if err != nil || len(all) != 2 || all[0].ID != rw.ID || all[1].State != store.RewriteCancelled {
		t.Fatalf("the repo's rewrites: %+v, %v", all, err)
	}
	if got := all[0]; got.State != store.RewriteSwitched || got.AppliedAt.IsZero() || got.AppliedBy != "someone" ||
		got.CreatedBy != "owner" || got.OldStore != "old" || got.NewStore != "new" || got.Refs["refs/heads/main"] != "m" ||
		string(got.Report) != `{"commits": 2}` {
		t.Fatalf("the rewrite reads back as %+v", got)
	}

	if err := c.DeleteRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := db.pool.QueryRow(ctx,
		`SELECT (SELECT count(*) FROM repo_rewrites WHERE repo_id = $1) +
		        (SELECT count(*) FROM repo_rewritten_commits WHERE rewrite_id = ANY($2)) +
		        (SELECT count(*) FROM repo_removed_blobs WHERE rewrite_id = ANY($2))`,
		repo.ID, []string{rw.ID, dropped.ID}).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d rows left after the repo's delete, %v", left, err)
	}
}

// An id from before several rewrites gives the newest commit, and one a
// later rewrite brought back is current again.
func TestRewrittenCommitsFollowEveryRewrite(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	c := Ready(db)
	repo := newAdminRepo()
	a1, a2, a3, b1, b2 := randomSHA(t), randomSHA(t), randomSHA(t), randomSHA(t), randomSHA(t)
	for _, m := range []map[string]string{{a1: a2, b1: b2}, {a2: a3, b2: b1}} {
		rw := newRewrite(m)
		if err := c.RecordRewrite(ctx, repo, rw); err != nil {
			t.Fatal(err)
		}
		markApplied(t, db, rw.ID)
	}
	for prefix, want := range map[string]string{a1[:12]: a1, a3[:12]: "", b1: b1, "": ""} {
		if got, err := c.RewrittenByPrefix(ctx, repo, prefix); err != nil || got != want {
			t.Errorf("the commit %q was: %q, %v; want %q", prefix, got, err, want)
		}
	}
	got, err := c.RewrittenCommits(ctx, repo, []string{a1, a2, a3, b1, b2})
	if want := map[string]string{a1: a3, a2: a3, b2: b1}; err != nil || !maps.Equal(got, want) {
		t.Fatalf("got %v, %v; want %v", got, err, want)
	}
}

// The rewrite that changed a patchset's diff reads back with the record,
// and a save keeps it.
func TestPatchsetKeepsItsRewrite(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	repo := newAdminRepo()
	b, err := Ready(db).Choose(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	h := store.NewHandle(b)
	if err := store.Apply(ctx, h, func(w store.Writer) error {
		_, err := w.SaveReview(ctx, &store.Review{ReviewID: "R1", Repo: "app", BranchName: "f", BaseBranch: "main", PositionInStack: 1,
			AuthorULID: ulid.Make().String(), Title: "t", Status: store.StatusOpen, CreatedAt: "2026-12-26T10:00:00Z",
			DefaultMergeKind: store.MergeKindSquash, Patchsets: []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial,
				TipSHA: randomSHA(t), CommitSHAs: []string{randomSHA(t)}, CreatedAt: "2026-12-26T10:00:00Z"}}}, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE review_patchsets SET rewrite_id = 'W1' WHERE repo_id = $1`, repo.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Mutate(ctx, h, "R1", func(r *store.Review) error { r.Title = "new"; return nil }); err != nil {
		t.Fatal(err)
	}
	rev, _, err := h.LoadReview(ctx, "R1")
	if err != nil || rev.Title != "new" || rev.Patchsets[0].RewriteID != "W1" {
		t.Fatalf("after a save: %+v, %v", rev, err)
	}
}

// Applying a rewrite replaces every old commit in the repo's records,
// patchsets and comment anchors, keeps the ones that did not change, marks
// only the patchsets whose diff changed, and leaves other repos alone.
func TestApplyRewrite(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	c := Ready(db)
	repo, other := newAdminRepo(), newAdminRepo()
	base, a, b, a2, b2 := randomSHA(t), randomSHA(t), randomSHA(t), randomSHA(t), randomSHA(t)
	author := ulid.Make().String()
	open := func(repo store.Repo) *store.Handle {
		t.Helper()
		be, err := c.Choose(ctx, repo)
		if err != nil {
			t.Fatal(err)
		}
		return store.NewHandle(be)
	}
	anchored := func(id, sha string) json.RawMessage {
		return json.RawMessage(`{"op":"comment_created","op_id":"` + id + `","comment_id":"` + id + `","body":"see ` + a +
			`","created_at":"2026-12-26T10:00:00Z","anchor":{"kind":"line","commit_sha":"` + sha + `","file":"f","start_line":1,"end_line":1}}`)
	}
	seed := func(repo store.Repo) {
		t.Helper()
		if err := store.Apply(ctx, open(repo), func(w store.Writer) error {
			if _, err := w.SaveReview(ctx, &store.Review{ReviewID: "R1", Repo: "app", BranchName: "f", BaseBranch: "main", PositionInStack: 1,
				AuthorULID: author, Title: "t", Status: store.StatusLanded, CreatedAt: "2026-12-26T10:00:00Z", LandedAt: "2026-12-26T11:00:00Z",
				DefaultMergeKind: store.MergeKindSquash, LandedCommitSHA: b, LandedBaseSHA: a, Patchsets: []store.Patchset{
					{Num: 1, Kind: store.PatchsetKindInitial, TipSHA: a, TipTreeSHA: randomSHA(t), BaseSHA: base, BaseTreeSHA: base,
						CommitSHAs: []string{a}, CreatedAt: "2026-12-26T10:00:00Z"},
					{Num: 2, Kind: store.PatchsetKindForcePush, TipSHA: b, BaseSHA: base, OldTipSHA: a, CommitSHAs: []string{base, b, a},
						CreatedAt: "2026-12-26T10:01:00Z"},
				}}, ""); err != nil {
				return err
			}
			return w.AppendOps(ctx, store.OpBundle{ReviewID: "R1", AuthorULID: author, Ops: []json.RawMessage{
				anchored("01HZZZZZZZZZZZZZZZZZZZZZZ1", a), anchored("01HZZZZZZZZZZZZZZZZZZZZZZ2", base)}})
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed(repo)
	seed(other)
	load := func(repo store.Repo) (*store.Review, string) {
		t.Helper()
		rev, v, err := open(repo).LoadReview(ctx, "R1")
		if err != nil {
			t.Fatal(err)
		}
		return rev, v
	}
	untouched, v0 := load(repo)
	apply := func(id string, after error) error {
		return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
			if err := c.ApplyRewrite(ctx, tx, repo, store.ApplyRewrite{ID: id, By: author, Reason: "why"}); err != nil {
				return err
			}
			return after
		})
	}

	rw := newRewrite(map[string]string{a: a2, b: b2})
	rw.Patchsets = []store.PatchsetKey{{Review: 1, Patchset: 2}}
	if err := c.RecordRewrite(ctx, repo, rw); err != nil {
		t.Fatal(err)
	}
	// Nothing of it stays when the transaction it is part of fails, or
	// while a land is not finished.
	if err := apply(rw.ID, errNoSuchReview); !errors.Is(err, errNoSuchReview) {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO land_journals (repo_id, ulid, body, created) VALUES ($1, 'J', '{}', now())`, repo.ID); err != nil {
		t.Fatal(err)
	}
	if err := apply(rw.ID, nil); !errors.Is(err, store.ErrLandUnfinished) {
		t.Fatalf("with a land unfinished: %v", err)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM land_journals WHERE repo_id = $1`, repo.ID); err != nil {
		t.Fatal(err)
	}
	if rev, v := load(repo); v != v0 || rev.LandedCommitSHA != untouched.LandedCommitSHA {
		t.Fatalf("a rewrite that failed changed %+v", rev)
	}

	if err := apply(rw.ID, nil); err != nil {
		t.Fatal(err)
	}
	rev, v := load(repo)
	tree := strings.Repeat("e", 40)
	if v == v0 || rev.LandedCommitSHA != b2 || rev.LandedBaseSHA != a2 {
		t.Errorf("the record: version %s (was %s), %+v", v, v0, rev)
	}
	p1, p2 := rev.Patchsets[0], rev.Patchsets[1]
	if p1.TipSHA != a2 || p1.TipTreeSHA != tree || p1.BaseSHA != base || p1.BaseTreeSHA != base || !slices.Equal(p1.CommitSHAs, []string{a2}) || p1.RewriteID != "" {
		t.Errorf("patchset 1: %+v", p1)
	}
	if p2.TipSHA != b2 || p2.TipTreeSHA != "" || p2.OldTipSHA != a2 || !slices.Equal(p2.CommitSHAs, []string{base, b2, a2}) || p2.RewriteID != rw.ID {
		t.Errorf("patchset 2: %+v", p2)
	}
	var tip string
	var anchors, bodies []string
	if err := db.pool.QueryRow(ctx, `SELECT tip_sha FROM reviews WHERE repo_id = $1`, repo.ID).Scan(&tip); err != nil || tip != b2 {
		t.Errorf("the review's tip column: %s, %v", tip, err)
	}
	if err := db.pool.QueryRow(ctx,
		`SELECT array_agg(body#>>'{anchor,commit_sha}' ORDER BY seq), array_agg(body->>'body' ORDER BY seq) FROM review_ops WHERE repo_id = $1`,
		repo.ID).Scan(&anchors, &bodies); err != nil || !slices.Equal(anchors, []string{a2, base}) || bodies[0] != "see "+a {
		t.Errorf("comment anchors %v, text %v, %v", anchors, bodies, err)
	}
	if rev, _ := load(other); rev.LandedCommitSHA != b || rev.Patchsets[0].TipSHA != a {
		t.Errorf("another repo with the same commits changed: %+v", rev)
	}
	if all, err := c.Rewrites(ctx, repo); err != nil || all[0].State != store.RewriteSwitched || all[0].AppliedBy != author || all[0].Reason != "why" {
		t.Errorf("the rewrite's record: %+v, %v", all, err)
	}
	var undo string
	if err := db.pool.QueryRow(ctx, `SELECT undo::text FROM repo_rewrites WHERE id = $1`, rw.ID).Scan(&undo); err != nil || strings.Count(undo, a) < 5 || strings.Contains(undo, a2) {
		t.Errorf("the values kept for an undo: %s, %v", undo, err)
	}
	if err := apply(rw.ID, nil); !errors.Is(err, store.ErrNoRewrite) {
		t.Errorf("apply twice: %v", err)
	}
}

// The rows a repair drops are kept with the last rewrite in force, and a
// repo that was never rewritten keeps none.
func TestSaveDropped(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	c := Ready(db)
	repo, other := newAdminRepo(), newAdminRepo()
	rw, waits := newRewrite(nil), newRewrite(nil)
	if err := c.RecordRewrite(ctx, repo, rw); err != nil {
		t.Fatal(err)
	}
	markApplied(t, db, rw.ID)
	if err := c.RecordRewrite(ctx, repo, waits); err != nil {
		t.Fatal(err)
	}
	for _, r := range []store.Repo{repo, repo, other} {
		if err := c.SaveDropped(ctx, r, json.RawMessage(`[{"review_id":"R1"}]`)); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range map[string]int{rw.ID: 2, waits.ID: 0} {
		var n int
		if err := db.pool.QueryRow(ctx, `SELECT jsonb_array_length(dropped) FROM repo_rewrites WHERE id = $1`, id).Scan(&n); err != nil || n != want {
			t.Errorf("%s keeps %d rows, want %d (%v)", id, n, want, err)
		}
	}
}
