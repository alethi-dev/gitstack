package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/tally"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// These tests pin that a page of reviews costs a fixed number of queries,
// however many reviews it lists and however many people they name
// (docs/design/2026-10-24-storage-performance.md, The retake with app
// queries counted): the reviews list, the branch manifest and the review
// read resolve their users in one read and their records in one read.

// batchQueries is the queries one request makes: on the app tables and on
// review data's.
type batchQueries struct{ app, pg int }

func (q batchQueries) total() int { return q.app + q.pg }

func (q batchQueries) String() string {
	return fmt.Sprintf("%d (%d app, %d review data)", q.total(), q.app, q.pg)
}

// countBatch splits a request's Postgres round trips (totals) into review
// data's statements (pg) and the rest, the app tables'.
func countBatch(totals *tally.Totals, pg []string) batchQueries {
	return batchQueries{app: int(totals.Count(tally.Postgres)) - len(pg), pg: len(pg)}
}

// batchCount serves GET path (under /api/v1/repos/alice/demo/) as alice
// and counts its queries. The request must answer 200.
func batchCount(t *testing.T, c *charRepo, path string) batchQueries {
	t.Helper()
	ctx, totals := tally.With(context.Background())
	ctx, pg := reviewdbtest.CountQueries(ctx)
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/repos/alice/demo/"+path, nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	rec := httptest.NewRecorder()
	c.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body.String())
	}
	return countBatch(totals, pg())
}

// batchUsers adds n users, handles prefix0 on, to c's server and returns
// their ULIDs.
func batchUsers(t *testing.T, c *charRepo, prefix string, n int) []string {
	t.Helper()
	out := make([]string, n)
	for i := range out {
		uid, _ := ulid.New()
		if err := c.srv.users.Add(context.Background(), users.User{ULID: uid, Handle: fmt.Sprintf("%s%d", prefix, i),
			DisplayName: fmt.Sprintf("Person %d", i), CreatedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
			t.Fatal(err)
		}
		out[i] = uid
	}
	return out
}

// batchStack is alice/demo with an n-review stack on feat by bob, each
// review naming people of its own: two requested reviewers and the pusher
// of its patchset. Main requires a check, and the server reads checks
// from the app database.
func batchStack(t *testing.T, n int) *charRepo {
	t.Helper()
	c, _ := newWriteRepo(t)
	gh := githubinbound.NewSQLiteStore(c.db)
	c.srv.ghInbound = gh
	c.srv.checks = ghCheckReader{gh}
	c.charStack(t, c.bob.ULID, n, "[checks]\nrequired = [\"build\"]\n")
	people := batchUsers(t, c, "person", 3*n)
	for i := range n {
		c.mutate(t, fmt.Sprintf("R%d", i+1), func(r *store.Review) {
			r.ReviewerULIDs = []string{people[3*i], people[3*i+1]}
			r.Patchsets[len(r.Patchsets)-1].PushedByULID = people[3*i+2]
		})
	}
	return c
}

// checkBatchCount fails unless small and large made the same queries.
func checkBatchCount(t *testing.T, what string, small, large batchQueries) {
	t.Helper()
	t.Logf("%s: %s small, %s large", what, small, large)
	if small != large {
		t.Errorf("%s made %s for the small case and %s for the large: a query per row", what, small, large)
	}
}

func TestBatchLoadsReviewsList(t *testing.T) {
	t.Parallel()
	checkBatchCount(t, "the reviews list of 2 and 6 reviews",
		batchCount(t, batchStack(t, 2), "reviews"), batchCount(t, batchStack(t, 6), "reviews"))
}

func TestBatchLoadsBranchManifest(t *testing.T) {
	t.Parallel()
	for _, q := range []string{"", "?signals=1"} {
		checkBatchCount(t, "the manifest"+q+" of 2 and 6 reviews",
			batchCount(t, batchStack(t, 2), "branches/feat/manifest"+q), batchCount(t, batchStack(t, 6), "branches/feat/manifest"+q))
	}
}

// TestBatchLoadsReviewRead reads R1 with 1 requested reviewer and with 5.
func TestBatchLoadsReviewRead(t *testing.T) {
	t.Parallel()
	read := func(reviewers int) batchQueries {
		c := batchStack(t, 2)
		people := batchUsers(t, c, "reviewer", reviewers)
		c.mutate(t, "R1", func(r *store.Review) {
			r.ReviewerULIDs = strings.Fields(strings.Join(people, " "))
		})
		return batchCount(t, c, "reviews/R1")
	}
	checkBatchCount(t, "the review read with 1 and 5 reviewers", read(1), read(5))
}

// batchPost is batchCount for a POST with body.
func batchPost(t *testing.T, c *charRepo, path, body string) batchQueries {
	t.Helper()
	ctx, totals := tally.With(context.Background())
	ctx, pg := reviewdbtest.CountQueries(ctx)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/repos/alice/demo/"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST %s = %d %s", path, rec.Code, rec.Body.String())
	}
	return countBatch(totals, pg())
}

// TestBatchLoadsLandStack lands a 2-review and a 6-review stack: the 4
// more reviews cost 4 more queries, the save of each one's record, and
// the bookkeeping after the land (the chart's counts) is written after
// it answers.
func TestBatchLoadsLandStack(t *testing.T) {
	t.Parallel()
	land := func(n int) batchQueries {
		c, _ := newWriteRepo(t)
		c.charStack(t, c.bob.ULID, n, "")
		q := batchPost(t, c, "reviews/land_stack", `{"branch":"feat"}`)
		c.srv.activity.Wait()
		return q
	}
	small, large := land(2), land(6)
	t.Logf("land_stack: %s for 2 reviews, %s for 6", small, large)
	if large.total()-small.total() != 4 {
		t.Errorf("land_stack made %s for 2 reviews and %s for 6; want 4 more, one save a review", small, large)
	}
}
