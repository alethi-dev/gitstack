package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

type failingChecksStore struct {
	githubinbound.Store
	err error
}

func (s failingChecksStore) ChecksForCommits(context.Context, string, string, []string) (map[string][]githubinbound.Check, error) {
	return nil, s.err
}

func TestAggregateReviewBasicShape(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat",
		BaseBranch: "main", PositionInStack: 1, AuthorULID: tester.ULID,
		Title: "first", Status: store.StatusOpen,
		DefaultMergeKind: "squash", CreatedAt: "2026-05-22T10:00:00Z",
	}, ""); err != nil {
		t.Fatal(err)
	}
	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1")
	if res.StatusCode != 200 {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("status %d: %s", res.StatusCode, body)
	}
	etag := res.Header.Get("ETag")
	if etag == "" {
		t.Fatalf("missing ETag header")
	}
	var out map[string]any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out["review_id"] != "R1" {
		t.Errorf("review_id = %v", out["review_id"])
	}
	author, _ := out["author"].(map[string]any)
	if author["ulid"] != tester.ULID || author["handle"] != "tester" {
		t.Errorf("author = %v", author)
	}
	for _, k := range []string{"patchsets", "comments", "lgtms", "re_review_requests", "capabilities", "reviewers"} {
		if _, ok := out[k]; !ok {
			t.Errorf("missing top-level key %q", k)
		}
	}
}

func TestAggregateReviewETag304(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat",
		BaseBranch: "main", PositionInStack: 1, AuthorULID: tester.ULID,
		Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-22T10:00:00Z",
	}, ""); err != nil {
		t.Fatal(err)
	}
	first := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1")
	first.Body.Close()
	etag := first.Header.Get("ETag")
	if etag == "" {
		t.Fatalf("missing ETag")
	}
	req, _ := http.NewRequest("GET", ts.URL+"/api/v1/repos/tester/demo/reviews/R1", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("If-None-Match", etag)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNotModified {
		t.Fatalf("status = %d; want 304", res.StatusCode)
	}
}

func TestAggregateReviewETagTracksChecksWithoutMutatingCache(t *testing.T) {
	t.Parallel()
	ts, srv, checks, _ := newAutomergeServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	requireChecksForRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base, _, _, _ := seedTwoCommits(t, bare)
	policyBase := commitChecksPolicy(t, bare, base, `["build"]`)
	tip := commitFile(t, bare, policyBase, "feature.txt", "feature\n")
	mustUpdateRef(t, bare, "refs/heads/main", policyBase)
	mustUpdateRef(t, bare, "refs/heads/feat", tip)

	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	rev := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, policyBase, tip)
	rev.AuthorULID = tester.ULID
	if _, err := storetest.SaveReview(context.Background(), bare, rev, ""); err != nil {
		t.Fatal(err)
	}
	writeTestManifest(t, bare, "feat", tip, "R1")

	if err := checks.UpsertCheck(context.Background(), githubinbound.Check{
		Namespace: "tester", Name: "demo", CommitSHA: tip, CheckName: "build",
		Kind: "check_run", Status: "in_progress", UpdatedAt: "2026-07-18T10:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	pending := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1")
	if pending.StatusCode != http.StatusOK {
		t.Fatalf("pending status = %d", pending.StatusCode)
	}
	pendingETag := pending.Header.Get("ETag")
	assertCanLand(t, pending, false, "checks_pending")

	if err := checks.UpsertCheck(context.Background(), githubinbound.Check{
		Namespace: "tester", Name: "demo", CommitSHA: tip, CheckName: "build",
		Kind: "check_run", Status: "completed", Conclusion: "success", UpdatedAt: "2026-07-18T10:01:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	success := authedGetWithETag(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1", pendingETag)
	if success.StatusCode != http.StatusOK {
		t.Fatalf("success transition status = %d; want 200", success.StatusCode)
	}
	successETag := success.Header.Get("ETag")
	if successETag == pendingETag {
		t.Fatal("ETag did not change across pending to success")
	}
	assertCanLand(t, success, true, "")

	unchanged := authedGetWithETag(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1", successETag)
	unchanged.Body.Close()
	if unchanged.StatusCode != http.StatusNotModified {
		t.Fatalf("unchanged status = %d; want 304", unchanged.StatusCode)
	}

	failing := failingChecksStore{Store: checks, err: errors.New("db down")}
	srv.ghInbound = failing
	srv.checks = ghCheckReader{failing}
	failed := authedGetWithETag(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1", successETag)
	failed.Body.Close()
	if failed.StatusCode != http.StatusInternalServerError {
		t.Fatalf("matching ETag hid check read error: status = %d; want 500", failed.StatusCode)
	}
}

func authedGetWithETag(t *testing.T, url, etag string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("If-None-Match", etag)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func assertCanLand(t *testing.T, res *http.Response, want bool, blocker string) {
	t.Helper()
	defer res.Body.Close()
	var out struct {
		Capabilities struct {
			CanLand       bool    `json:"can_land"`
			LandBlockedBy *string `json:"land_blocked_by"`
		} `json:"capabilities"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Capabilities.CanLand != want {
		t.Fatalf("can_land = %v; want %v", out.Capabilities.CanLand, want)
	}
	gotBlocker := ""
	if out.Capabilities.LandBlockedBy != nil {
		gotBlocker = *out.Capabilities.LandBlockedBy
	}
	if gotBlocker != blocker {
		t.Fatalf("land_blocked_by = %q; want %q", gotBlocker, blocker)
	}
}

func commitChecksPolicy(t *testing.T, bare, parent, required string) string {
	t.Helper()
	hashObject := newGitCmd(bare, "hash-object", "-w", "--stdin")
	hashObject.Stdin = strings.NewReader("enabled = true\nrequired = " + required + "\n")
	blob, err := hashObject.Output()
	if err != nil {
		t.Fatal(err)
	}
	var checksEntries []string
	if existing, err := newGitCmd(bare, "ls-tree", parent+":.gitstack").Output(); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(existing)), "\n") {
			parts := strings.SplitN(line, "\t", 2)
			if len(parts) == 2 && parts[1] != "checks.toml" {
				checksEntries = append(checksEntries, line)
			}
		}
	}
	checksEntries = append(checksEntries, "100644 blob "+strings.TrimSpace(string(blob))+"\tchecks.toml")
	checksTreeCmd := newGitCmd(bare, "mktree")
	checksTreeCmd.Stdin = strings.NewReader(strings.Join(checksEntries, "\n") + "\n")
	checksTree, err := checksTreeCmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var rootEntries []string
	if existing, err := newGitCmd(bare, "ls-tree", parent).Output(); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(existing)), "\n") {
			parts := strings.SplitN(line, "\t", 2)
			if len(parts) == 2 && parts[1] != ".gitstack" {
				rootEntries = append(rootEntries, line)
			}
		}
	}
	rootEntries = append(rootEntries, "040000 tree "+strings.TrimSpace(string(checksTree))+"\t.gitstack")
	rootTreeCmd := newGitCmd(bare, "mktree")
	rootTreeCmd.Stdin = strings.NewReader(strings.Join(rootEntries, "\n") + "\n")
	rootTree, err := rootTreeCmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	commit := newGitCmd(bare, "commit-tree", strings.TrimSpace(string(rootTree)), "-p", parent, "-m", "checks policy")
	commit.Env = append(commit.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x")
	out, err := commit.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func writeTestManifest(t *testing.T, bare, branch, tip, reviewID string) {
	t.Helper()
	body, err := manifest.MarshalBlob(&manifest.Manifest{
		Branch: branch, BranchTip: tip,
		Reviews: []manifest.ManifestRow{{ReviewID: reviewID, TipSHA: tip}},
	})
	if err != nil {
		t.Fatal(err)
	}
	hash := newGitCmd(bare, "hash-object", "-w", "--stdin")
	hash.Stdin = strings.NewReader(string(body))
	out, err := hash.Output()
	if err != nil {
		t.Fatal(err)
	}
	mustUpdateRef(t, bare, "refs/gitstack/branches/"+branch+"/manifest", strings.TrimSpace(string(out)))
}

func TestAggregateReviewCanceledRequestIsNotServerError(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat",
		BaseBranch: "main", PositionInStack: 1, AuthorULID: tester.ULID,
		Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-22T10:00:00Z",
	}, ""); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest("GET", "/api/v1/repos/tester/demo/reviews/R1", nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != statusClientClosedRequest {
		t.Fatalf("status = %d; want %d; body=%s", rec.Code, statusClientClosedRequest, rec.Body.String())
	}
}

func TestAggregateReviewFilterRejectsInvalid(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "feat",
		BaseBranch: "main", PositionInStack: 1, AuthorULID: tester.ULID,
		Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-22T10:00:00Z",
	}, ""); err != nil {
		t.Fatal(err)
	}
	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1?filter=bogus")
	if res.StatusCode != 400 {
		t.Fatalf("status = %d; want 400", res.StatusCode)
	}
}
