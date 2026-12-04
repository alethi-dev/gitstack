package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os/exec"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/testdata/diffviewer"
)

// seedDiffReview builds the diff fixture, pushes its commits into the
// server's bare repo for tester/demo, and saves a review whose patchset 2
// points at the fixture's base/tip. Returns the fixture.
func seedDiffReview(t *testing.T, srv *Server) *diffviewer.Fixture {
	t.Helper()
	mustCreateRepo(t, srv, "tester", "demo")
	fx, err := diffviewer.Build(t.TempDir())
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	serverBare := registeredBare(t, srv, "tester", "demo")
	cmd := exec.Command("git", "--git-dir", fx.BareRepoPath, "push", serverBare,
		"+refs/heads/feat/fx:refs/heads/feat/fx")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("push fixture commits: %v\n%s", err, out)
	}
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	if _, err := storetest.SaveReview(context.Background(), serverBare, &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat/fx",
		BaseBranch: "main", PositionInStack: 1, AuthorULID: tester.ULID,
		Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-22T10:00:00Z",
		Patchsets: []store.Patchset{
			{Num: 2, BaseSHA: fx.BaseSHA, TipSHA: fx.Patchset2TipSHA, BaseTreeSHA: fx.BaseTreeSHA},
		},
	}, ""); err != nil {
		t.Fatal(err)
	}
	return fx
}

func TestReviewDiff_AddedFile(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	seedDiffReview(t, srv)

	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/diff?file=added.txt&patchset=2")
	defer res.Body.Close()
	if res.StatusCode != 200 {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("status %d: %s", res.StatusCode, body)
	}
	if ct := res.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content-type %q", ct)
	}
	if res.Header.Get("ETag") == "" {
		t.Fatal("missing ETag")
	}
	var fd uiserver.FileDiff
	if err := json.NewDecoder(res.Body).Decode(&fd); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if fd.Path != "added.txt" || fd.Status != "added" {
		t.Fatalf("path=%q status=%q", fd.Path, fd.Status)
	}
	if fd.TipSHA == "" || len(fd.Hunks) == 0 {
		t.Fatalf("unexpected payload: %+v", fd)
	}
}

func TestReviewDiff_ETag304(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	seedDiffReview(t, srv)
	url := ts.URL + "/api/v1/repos/tester/demo/reviews/R1/diff?file=modified.go&patchset=2"

	first := authedGet(t, url)
	first.Body.Close()
	etag := first.Header.Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag")
	}
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("If-None-Match", etag)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNotModified {
		t.Fatalf("status %d, want 304", res.StatusCode)
	}
}

func TestReviewDiff_UnknownPatchset(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	seedDiffReview(t, srv)
	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/diff?file=added.txt&patchset=9")
	defer res.Body.Close()
	if res.StatusCode != 404 {
		t.Fatalf("status %d, want 404", res.StatusCode)
	}
}

func TestReviewDiff_UnknownBase(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	seedDiffReview(t, srv)
	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/diff?file=added.txt&patchset=2&base=nope")
	defer res.Body.Close()
	if res.StatusCode != 400 {
		t.Fatalf("status %d, want 400", res.StatusCode)
	}
}

func TestReviewDiff_MissingFileParam(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	seedDiffReview(t, srv)
	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/diff?patchset=2")
	defer res.Body.Close()
	if res.StatusCode != 400 {
		t.Fatalf("status %d, want 400", res.StatusCode)
	}
}
