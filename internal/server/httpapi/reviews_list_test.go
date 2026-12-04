package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

func authedGet(t *testing.T, url string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Authorization", "Bearer test-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// seedReview writes a Review record into a bare repo at <root>/<ns>/<name>.git.
func seedReview(t *testing.T, root, ns, name string, rev *store.Review) {
	t.Helper()
	bare := repotest.Path(root, ns, name)
	if _, err := storetest.SaveReview(context.Background(), bare, rev, ""); err != nil {
		t.Fatalf("seed review: %v", err)
	}
}

func TestReviewsListHappyPath(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat",
		BaseBranch: "main", PositionInStack: 1, AuthorULID: "01HPABCDEFGHJKMNPQRSTVWXYZ",
		Title: "demo", Status: store.StatusOpen,
		CreatedAt: "2026-05-17T10:00:00Z", DefaultMergeKind: store.MergeKindSquash,
	})
	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/reviews")
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("status %d: %s", res.StatusCode, b)
	}
	var out struct {
		Reviews []store.Review `json:"reviews"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if len(out.Reviews) != 1 || out.Reviews[0].ReviewID != "R1" {
		t.Errorf("reviews = %+v", out.Reviews)
	}
}

func TestReviewsListUnknownRepoIs404(t *testing.T) {
	t.Parallel()
	ts, _ := newTestServer(t)
	res := authedGet(t, ts.URL+"/api/v1/repos/tester/missing/reviews")
	if res.StatusCode != 404 {
		t.Errorf("status %d", res.StatusCode)
	}
}

func TestReviewsGetUnknownReview(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R99")
	if res.StatusCode != 404 {
		t.Errorf("status %d", res.StatusCode)
	}
}

func TestReviewsGetInvalidID(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/reviews/Q1")
	if res.StatusCode != 400 {
		t.Errorf("status %d", res.StatusCode)
	}
}

func TestBranchesManifestGetBranchNotFound(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/branches/missing/manifest")
	if res.StatusCode != 404 {
		t.Errorf("status %d", res.StatusCode)
	}
}
