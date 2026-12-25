package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// TestReviewRoutesMalformedIDIsClientError pins, for the JSON API, that every
// /reviews/{review_id} route answers a malformed id with a 400 JSON error
// envelope carrying a pinned code (invalid_review, or bad_request on the
// /reviewers routes), never a 5xx. The GitHub-backed routes are wired (inbound
// store, write-back, materializer) so their id handling is reached rather than
// the feature-disabled 503.
func TestReviewRoutesMalformedIDIsClientError(t *testing.T) {
	t.Parallel()
	ts, _ := newReviewIDServer(t)

	routes := []struct{ method, suffix, body, code string }{
		{"GET", "", "", "invalid_review"},
		{"GET", "/diff?file=a.txt&patchset=1", "", "invalid_review"},
		{"POST", "/submit", `{}`, "invalid_review"},
		{"POST", "/land", `{}`, "invalid_review"},
		{"POST", "/ci", `{}`, "invalid_review"},
		{"POST", "/abandon", `{}`, "invalid_review"},
		{"POST", "/rebase", `{"onto":"main"}`, "invalid_review"},
		{"POST", "/split", `{"at_commit_sha":"0000000000000000000000000000000000000000","new_title":"x"}`, "invalid_review"},
		{"POST", "/retitle", `{"new_title":"x"}`, "invalid_review"},
		{"POST", "/ready", `{"ready":true}`, "invalid_review"},
		{"POST", "/reviewers", `{"reviewer_ulid":"01HV0000000000000000000001"}`, "bad_request"},
		{"DELETE", "/reviewers/01HV0000000000000000000001", "", "bad_request"},
		{"POST", "/pr/comment", `{"body":"x"}`, "invalid_review"},
		{"POST", "/pr/close", `{}`, "invalid_review"},
		{"POST", "/eject", `{}`, "invalid_review"},
	}
	for _, id := range []string{"3", "R-1"} {
		for _, rt := range routes {
			path := "/api/v1/repos/root/site/reviews/" + id + rt.suffix
			status, code, raw := doReviewIDRequest(t, ts, rt.method, path, rt.body)
			if status != http.StatusBadRequest {
				t.Errorf("%s %s status = %d, want 400\n%s", rt.method, path, status, raw)
				continue
			}
			if code != rt.code {
				t.Errorf("%s %s error code = %q, want %q\n%s", rt.method, path, code, rt.code, raw)
			}
		}
	}
}

// TestReviewRoutesUnknownIDIsNotFound pins the well-formed-but-unknown case on
// the routes whose store calls don't notice a missing review on their own:
// eject (the materializer no-ops on a missing review).
func TestReviewRoutesUnknownIDIsNotFound(t *testing.T) {
	t.Parallel()
	ts, _ := newReviewIDServer(t)
	for _, rt := range []struct{ suffix, body string }{
		{"/eject", `{}`},
	} {
		path := "/api/v1/repos/root/site/reviews/R999" + rt.suffix
		status, code, raw := doReviewIDRequest(t, ts, "POST", path, rt.body)
		if status != http.StatusNotFound || code != "unknown_review_id" {
			t.Errorf("POST %s = %d %q, want 404 %q\n%s", path, status, code, "unknown_review_id", raw)
		}
	}
}

// newReviewIDServer builds a server with root/site created and the
// GitHub-backed routes wired (inbound store, write-back, materializer) so
// their id handling is reached rather than the feature-disabled 503.
func newReviewIDServer(t *testing.T) (*httptest.Server, *githubinbound.PostgresStore) {
	t.Helper()
	srv, ts, gstore := newPRWriteBackServer(t, &fakePRProvider{})
	mustCreateRepo(t, srv, "root", "site")
	if err := srv.repos.SetGitHubLink(context.Background(), "root", "site", registry.GitHubLink{
		Owner: "root", Repo: "site", RepoID: 4242, InstallationID: 9, AllowSquashMerge: true,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	remoteOf := func(context.Context, string, string) (string, error) { return "", nil }
	cb := gitcallbacks.NewPullRequests(gstore, remoteOf)
	srv.WithGitHubMaterializer(local.NewPullRequests(srv.cfg.RepoRoot, "00000000000000000000SYSTEM", cb), cb)
	return ts, gstore
}

// doReviewIDRequest sends an authenticated JSON request and returns the
// status, the error envelope's code (empty when the body isn't one), and the
// raw body.
func doReviewIDRequest(t *testing.T, ts *httptest.Server, method, path, reqBody string) (int, string, []byte) {
	t.Helper()
	var body io.Reader
	if reqBody != "" {
		body = strings.NewReader(reqBody)
	}
	req, _ := http.NewRequest(method, ts.URL+path, body)
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &env)
	return res.StatusCode, env.Error.Code, raw
}
