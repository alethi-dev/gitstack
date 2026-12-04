package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// GET /mirror/status must report what the forge actually has next to the
// persisted push outcomes (issue #243): a forge_sha per row, plus rows for
// branches that exist on the forge but were never pushed — previously those
// were invisible, so a branch the mirror never received still read as "ok".
func TestMirrorStatusReportsForgeTips(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "mirrored")
	bare := registeredBare(t, srv, "tester", "mirrored")
	mainTip := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", mainTip)
	featTip := commitFile(t, bare, mainTip, "f.txt", "f\n")
	mustUpdateRef(t, bare, "refs/heads/feature", featTip)
	// A pull request's branch is never mirrored, so it has no row: not as
	// never pushed, and not for a failure left from before that rule.
	mustUpdateRef(t, bare, "refs/heads/gh-pr/7", featTip)

	if err := srv.repos.SetGitHubLink(context.Background(), "tester", "mirrored", registry.GitHubLink{
		Owner: "tester", Repo: "mirrored", InstallationID: 7, MirrorEnabled: true,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	// main was mirrored once at an older SHA (stale), feature never at all,
	// and refs/heads/gone has a leftover row for a branch no longer on the
	// forge.
	if err := srv.repos.SetGitHubMirrorRefStatus(context.Background(), "tester", "mirrored", "refs/heads/main",
		"aaa", "2026-07-14T02:00:00Z", ""); err != nil {
		t.Fatalf("SetGitHubMirrorRefStatus: %v", err)
	}
	if err := srv.repos.SetGitHubMirrorRefStatus(context.Background(), "tester", "mirrored", "refs/heads/gone",
		"bbb", "2026-07-14T02:01:00Z", "push failed"); err != nil {
		t.Fatalf("SetGitHubMirrorRefStatus: %v", err)
	}
	if err := srv.repos.SetGitHubMirrorRefStatus(context.Background(), "tester", "mirrored", "refs/heads/gh-pr/8",
		"ccc", "2026-07-14T02:02:00Z", "push failed"); err != nil {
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
		Refs []struct {
			Ref      string `json:"ref"`
			SHA      string `json:"sha"`
			At       string `json:"at"`
			Error    string `json:"error"`
			ForgeSHA string `json:"forge_sha"`
		} `json:"refs"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	rows := map[string]struct {
		SHA, Error, ForgeSHA string
	}{}
	for _, r := range out.Refs {
		rows[r.Ref] = struct{ SHA, Error, ForgeSHA string }{r.SHA, r.Error, r.ForgeSHA}
	}
	if len(out.Refs) != 3 {
		t.Fatalf("refs = %+v; want 3 rows (main, feature, gone)", out.Refs)
	}
	if got := rows["refs/heads/main"]; got.SHA != "aaa" || got.ForgeSHA != mainTip {
		t.Errorf("main row = %+v; want sha aaa (unchanged) and forge_sha %s", got, mainTip)
	}
	if got, ok := rows["refs/heads/feature"]; !ok {
		t.Error("never-pushed branch feature has no row; it must be visible")
	} else if got.SHA != "" || got.ForgeSHA != featTip {
		t.Errorf("feature row = %+v; want empty sha (never pushed) and forge_sha %s", got, featTip)
	}
	if got := rows["refs/heads/gone"]; got.Error == "" || got.ForgeSHA != "" {
		t.Errorf("gone row = %+v; want the recorded failure and no forge_sha (branch absent)", got)
	}
	// Deterministic ordering: rows sorted by ref.
	for i := 1; i < len(out.Refs); i++ {
		if out.Refs[i-1].Ref >= out.Refs[i].Ref {
			t.Errorf("rows not sorted by ref: %s before %s", out.Refs[i-1].Ref, out.Refs[i].Ref)
		}
	}
}
