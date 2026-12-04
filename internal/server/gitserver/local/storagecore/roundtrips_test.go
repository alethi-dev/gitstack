package storagecore_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
	"github.com/alethi-dev/gitstack/internal/tally"
)

// The storage core's own round trips to Postgres and calls to the bucket,
// per request, pinned (docs/design/2026-10-24-storage-performance.md,
// "The core against the budgets"). Each request runs as the app runs
// it, with a request memo and request totals; what the push's hooks
// read on their own connection to the server is counted on the hooks'
// spans in production and not here, but the commit step, which a hook
// asks for, counts in the push that holds the write. A budget may only
// go down; raising one needs a note in the doc saying why.

// requestCount is one request's totals.
type requestCount struct {
	what       string
	pg, bucket int64
}

// counter is a smart-HTTP server for one repo that counts each request.
type counter struct {
	mu   sync.Mutex
	seen []requestCount
}

func (c *counter) take() []requestCount {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.seen
	c.seen = nil
	return out
}

// serveCounted is serve with each request run under a request memo and
// totals of its own, which c records.
func (h *harness) serveCounted(repo gitserver.RepoID, c *counter) string {
	h.t.Helper()
	inner := gitHandler(h.tr, repo, h.t.Logf)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, totals := tally.With(reqmemo.With(r.Context()))
		inner.ServeHTTP(w, r.WithContext(ctx))
		what := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/repo.git/")
		if s := r.URL.Query().Get("service"); s != "" {
			what += "?" + s
		}
		c.mu.Lock()
		c.seen = append(c.seen, requestCount{what, totals.Count(tally.Postgres), totals.Count(tally.Bucket)})
		c.mu.Unlock()
	}))
	h.t.Cleanup(srv.Close)
	return srv.URL + "/repo.git"
}

// checkCounts compares the requests' totals with want, each line
// "<request>: <round trips> pg, <calls> bucket".
func checkCounts(t *testing.T, what string, got []requestCount, want []string) {
	t.Helper()
	lines := make([]string, len(got))
	for i, r := range got {
		lines[i] = fmt.Sprintf("%s: %d pg, %d bucket", r.what, r.pg, r.bucket)
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s made:\n%s\nwant:\n%s", what, strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

func TestCoreRoundTrips(t *testing.T) {
	h := newHarness(t)
	repo := newRepo("counted")
	h.create(repo)
	var c counter
	url := h.serveCounted(repo, &c)
	work := newClient(t)
	mustClient(t, work, "push", "--quiet", url, "main")
	c.take()

	// A push of one commit to a new branch. The advertise looks for pins
	// to repair in a read view and takes no lease (2: the admission's
	// state read, which the view's sync takes, and the read of the
	// patchsets). receive-pack has no admission of its own. receive-pack takes the lease (10):
	// acquire, which returns the state its sync reads, the commit step (5:
	// the upload's record in one statement, then the commit's BEGIN with
	// the fencing lock, the compare with the sweep check, the version bump
	// with the writes, and COMMIT; its rev-list excludes the cache's refs,
	// read from the cache) with two bucket calls (the pack and its index,
	// side by side), release; then the tests' app takes
	// the write once on the push's BranchesMoved (2: acquire, release), as
	// the app's CI sweep does, and the size report reads the repo's state
	// with its packs' bytes (1).
	commitFile(t, work, "b.txt", "b\n")
	mustClient(t, work, "push", "--quiet", url, "HEAD:refs/heads/topic")
	checkCounts(t, "a push", c.take(), []string{
		"GET info/refs?git-receive-pack: 2 pg, 0 bucket",
		"POST git-receive-pack: 10 pg, 2 bucket",
	})

	// A clone of the current cache: one state read for each request (the
	// advertise and git's two rounds of negotiation), which the admission
	// makes and the view's sync takes.
	mustClient(t, t.TempDir(), "clone", "--quiet", url, "clone")
	checkCounts(t, "a clone", c.take(), []string{
		"GET info/refs?git-upload-pack: 1 pg, 0 bucket",
		"POST git-upload-pack: 1 pg, 0 bucket",
		"POST git-upload-pack: 1 pg, 0 bucket",
	})

	// Reads in one request share one check of the truth: four reads, one
	// state read.
	ctx, totals := tally.With(reqmemo.With(context.Background()))
	for range 2 {
		if _, err := h.srv.Refs(ctx, repo); err != nil {
			t.Fatal(err)
		}
		if _, err := h.srv.ResolveCommit(ctx, repo, "refs/heads/topic"); err != nil {
			t.Fatal(err)
		}
	}
	if n := totals.Count(tally.Postgres); n != 1 {
		t.Errorf("four reads in one request made %d round trips to Postgres, want 1", n)
	}
}

// A review's record is read from the review data alone: Review (what the
// land handler reads its target with) opens no read view, so it neither
// syncs the repo's cache nor fills one this server has dropped.
func TestReviewOpensNoReadView(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	repo := newRepo("reviewed")
	h.create(repo)
	url := h.serve(repo)
	work := newClient(t)
	mustClient(t, work, "push", "--quiet", url, "main")
	mustClient(t, work, "push", "--quiet", url, "HEAD:refs/heads/stacked")
	carved, err := h.stacks.CarveReview(ctx, gitserver.CarveRequest{
		Repo: repo, Branch: "stacked", Title: "stacked", DefaultBranch: "main", AuthorULID: pusherULID})
	if err != nil {
		t.Fatalf("CarveReview: %v", err)
	}
	dir := h.cacheDir(repo)
	if !h.core.Manager.Drop(repo.ID) {
		t.Fatal("the cache was not dropped")
	}
	rec, err := h.srv.Review(ctx, repo, carved.Review.ReviewID)
	if err != nil || rec.Review.BranchName != "stacked" {
		t.Fatalf("Review = %+v, %v", rec.Review, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("Review filled the cache again: %v", err)
	}
}

// The fetch gs runs after a land: a write on this server has just moved
// a branch, and each of the fetch's requests still reads the repo's state
// once, the admission's read serving the view's sync. A push stands in
// for the land here: the tests' app takes the write on every
// BranchesMoved, which a land publishes while it holds the write.
func TestFetchAfterAWriteRoundTrips(t *testing.T) {
	h := newHarness(t)
	repo := newRepo("moved")
	h.create(repo)
	var c counter
	url := h.serveCounted(repo, &c)
	work := newClient(t)
	mustClient(t, work, "push", "--quiet", url, "main")
	other := filepath.Join(t.TempDir(), "other")
	mustClient(t, t.TempDir(), "clone", "--quiet", url, other)
	moved := commitFile(t, other, "moved.txt", "moved\n")
	mustClient(t, other, "push", "--quiet", url, "HEAD:refs/heads/topic")
	c.take()

	mustClient(t, work, "fetch", "--quiet", url, "topic")
	checkCounts(t, "the fetch after a write", c.take(), []string{
		"GET info/refs?git-upload-pack: 1 pg, 0 bucket",
		"POST git-upload-pack: 1 pg, 0 bucket",
		"POST git-upload-pack: 1 pg, 0 bucket",
	})
	if got := mustClient(t, work, "rev-parse", "FETCH_HEAD"); got != moved {
		t.Fatalf("the fetch brought topic at %s, want %s", got, moved)
	}
}
