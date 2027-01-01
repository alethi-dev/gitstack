package reviewdb

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/oklog/ulid/v2"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// apply marks a rewrite applied, as the switch does.
func applyRewrite(t *testing.T, db *DB, id string) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(),
		`UPDATE repo_rewrites SET state = 'switched', applied_at = clock_timestamp(), applied_by = 'someone' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
}

func newRewrite(commits map[string]string, removed ...string) store.NewRewrite {
	return store.NewRewrite{
		Rewrite: store.Rewrite{ID: ulid.Make().String(), OldStore: "old", NewStore: "new", CreatedBy: "owner",
			Refs: map[string]string{"refs/heads/main": "m"}, Report: json.RawMessage(`{"commits": 2}`)},
		Commits: commits, RemovedBlobs: removed,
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
	if err := c.RecordRewrite(ctx, repo, rw); err != nil {
		t.Fatal(err)
	}
	applyRewrite(t, db, rw.ID)
	if commits, files := ask(repo); !maps.Equal(commits, map[string]string{a: b, x: y}) || !slices.Equal(files, []string{file}) {
		t.Fatalf("an applied rewrite: %v %v", commits, files)
	}
	if commits, files := ask(other); len(commits) != 0 || len(files) != 0 {
		t.Fatalf("another repo's answers: %v %v", commits, files)
	}
	if err := c.CancelRewrite(ctx, repo, rw.ID); !errors.Is(err, store.ErrNoRewrite) {
		t.Fatalf("cancel an applied rewrite: %v", err)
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
		applyRewrite(t, db, rw.ID)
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
