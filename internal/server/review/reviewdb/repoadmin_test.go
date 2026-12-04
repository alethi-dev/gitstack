package reviewdb

import (
	"context"
	"testing"

	"github.com/oklog/ulid/v2"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

func newAdminRepo() store.Repo {
	return store.Repo{ID: ulid.Make().String(), Bare: "/nowhere"}
}

// Every repo is served from Postgres, whatever its row says; a raise
// never lowers a counter; a delete leaves no row behind.
func TestRepoAdmin(t *testing.T) {
	ctx := context.Background()
	c := Ready(testDB(t))
	repo := newAdminRepo()
	if st, err := c.State(ctx, repo); err != nil || st != (store.RepoState{}) {
		t.Fatalf("state of a repo with no row = %+v, %v; want zero", st, err)
	}
	b, err := c.Choose(ctx, repo)
	if err != nil || b == nil {
		t.Fatalf("Choose of a repo with no row = %v, %v; want Postgres", b, err)
	}
	h := store.NewHandle(b)
	if _, err := store.AllocateReviewID(ctx, h); err != nil {
		t.Fatal(err)
	}
	if st, _ := c.State(ctx, repo); st.NextReview != 1 {
		t.Errorf("state after the first write = %+v; want R1 handed out", st)
	}
	if err := c.RaiseCounters(ctx, repo, 9, 4); err != nil {
		t.Fatal(err)
	}
	if err := c.RaiseCounters(ctx, repo, 3, 2); err != nil {
		t.Fatal(err)
	}
	if st, _ := c.State(ctx, repo); st.NextReview != 9 || st.NextPush != 4 {
		t.Errorf("counters after two raises = %+v; want 9 and 4", st)
	}
	raised := newAdminRepo()
	if err := c.RaiseCounters(ctx, raised, 5, 0); err != nil {
		t.Fatal(err)
	}
	if st, _ := c.State(ctx, raised); st.NextReview != 5 {
		t.Errorf("a row made by a raise = %+v; want R5", st)
	}

	for _, r := range []store.Repo{repo, raised} {
		if err := c.DeleteRepo(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	for _, table := range []string{"review_repos", "reviews", "review_ops", "stack_descriptions", "land_journals", "ci_requests", "review_branches", "review_pushes"} {
		var k int
		if err := testDB(t).pool.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE repo_id = ANY($1)`, []string{repo.ID, raised.ID}).Scan(&k); err != nil {
			t.Fatal(err)
		}
		n += k
	}
	if n != 0 {
		t.Errorf("%d rows left after deleting both repos", n)
	}
	if _, err := c.Choose(ctx, store.Repo{Bare: "/nowhere"}); err == nil {
		t.Error("Choose of a repo with no ID was served")
	}
}
