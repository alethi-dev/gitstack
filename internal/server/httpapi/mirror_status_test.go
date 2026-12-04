package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// GET /mirror/status returns the per-ref mirror outcomes so a failing ref is
// visible even after successes on other refs (#151), with credentials
// redacted from stored errors.
func TestMirrorStatusEndpoint(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "mirrored")
	if err := srv.repos.SetGitHubLink(context.Background(), "tester", "mirrored", registry.GitHubLink{
		Owner: "tester", Repo: "mirrored", InstallationID: 7, MirrorEnabled: true,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	if err := srv.repos.SetGitHubMirrorRefStatus(context.Background(), "tester", "mirrored", "refs/heads/main",
		"aaa", "2026-07-14T02:00:00Z",
		"git push mirror https://x-access-token:ghs_SECRET@github.com/t/m.git: rejected"); err != nil {
		t.Fatalf("SetGitHubMirrorRefStatus: %v", err)
	}
	if err := srv.repos.SetGitHubMirrorRefStatus(context.Background(), "tester", "mirrored", "refs/heads/feature",
		"bbb", "2026-07-14T02:01:00Z", ""); err != nil {
		t.Fatalf("SetGitHubMirrorRefStatus: %v", err)
	}
	if err := srv.repos.SetGitHubMirrorRefStatus(context.Background(), "tester", "mirrored", "refs/heads/release",
		"ccc", "2026-07-14T02:02:00Z", "remote: error: GH006: Protected branch update failed for refs/heads/release."); err != nil {
		t.Fatalf("SetGitHubMirrorRefStatus: %v", err)
	}

	req, _ := http.NewRequest("GET", ts.URL+"/api/v1/repos/tester/mirrored/mirror/status", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("status = %d; want 200", res.StatusCode)
	}
	var out struct {
		GitHubMirror map[string]any `json:"github_mirror"`
		Refs         []struct {
			Ref       string `json:"ref"`
			SHA       string `json:"sha"`
			At        string `json:"at"`
			Error     string `json:"error"`
			Protected bool   `json:"protected"`
			Hint      string `json:"hint"`
		} `json:"refs"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.GitHubMirror == nil {
		t.Error("github_mirror missing from response")
	}
	if len(out.Refs) != 3 {
		t.Fatalf("refs = %+v; want 3 rows", out.Refs)
	}
	if r := out.Refs[2]; r.Ref != "refs/heads/release" || !r.Protected || !strings.Contains(r.Hint, "branch protection on release") {
		t.Errorf("release row = %+v; want flagged protected with a hint", r)
	}
	if out.Refs[1].Protected || out.Refs[1].Hint != "" {
		t.Errorf("main row = %+v; an ordinary failure is not protected", out.Refs[1])
	}
	if out.Refs[0].Ref != "refs/heads/feature" || out.Refs[0].Error != "" {
		t.Errorf("feature row = %+v; want ok", out.Refs[0])
	}
	if out.Refs[1].Ref != "refs/heads/main" || out.Refs[1].Error == "" {
		t.Errorf("main row = %+v; want the recorded failure", out.Refs[1])
	}
	if strings.Contains(out.Refs[1].Error, "ghs_SECRET") {
		t.Errorf("error leaked credentials: %q", out.Refs[1].Error)
	}
}

// A repo without a configured mirror answers 400, mirroring /mirror/retry.
func TestMirrorStatusNotConfigured(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "plain")
	req, _ := http.NewRequest("GET", ts.URL+"/api/v1/repos/tester/plain/mirror/status", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d; want 400", res.StatusCode)
	}
}
