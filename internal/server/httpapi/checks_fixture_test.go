package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/automerge"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// ciCheckPolicy requires the ci check.
var ciCheckPolicy = star(`check("ci")`)

// githubTestRepo links tester/demo, which must exist, to GitHub through
// the local provider, whose Actions calls write to the returned actions
// dir. GitHub's copy of feat is at sha ("" for
// none).
func githubTestRepo(t *testing.T, srv *Server, sha string) (*registry.Repo, string) {
	t.Helper()
	root := t.TempDir()
	prov, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.repos.SetGitHubLink(context.Background(), "tester", "demo", registry.GitHubLink{
		Owner: "tester", Repo: "demo", InstallationID: 1, MirrorEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	srv.WithGitHubApp(prov, githubapp.NewPendingStore(timeNow), nil)
	if sha != "" {
		setGitHubFeat(t, srv, sha)
	}
	rec, ok := srv.repos.Get(context.Background(), "tester", "demo")
	if !ok {
		t.Fatal("no repo")
	}
	return rec, filepath.Join(root, "tester", "demo.actions")
}

// setGitHubFeat records a successful mirror push of feat at sha.
func setGitHubFeat(t *testing.T, srv *Server, sha string) {
	t.Helper()
	if err := srv.repos.SetGitHubMirrorRefStatus(context.Background(), "tester", "demo", "refs/heads/feat", sha, time.Now().UTC().Format(time.RFC3339), ""); err != nil {
		t.Fatal(err)
	}
}

type checksLandFixture struct {
	ts      *httptest.Server
	srv     *Server
	gh      githubinbound.Store
	am      *automerge.Store
	bare    string
	tip     string
	actions string
}

// seedChecksLand builds tester/demo with policy (the .gitstack files) on
// main and one review, R1, on feat. R1's tip is feat's head, and GitHub's
// copy of feat is at it.
func seedChecksLand(t *testing.T, policy string) checksLandFixture {
	t.Helper()
	ts, srv, gh, am := newAutomergeServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	policyBase := commitPolicy(t, bare, base, policy)
	mustUpdateRef(t, bare, "refs/heads/main", policyBase)
	tip := commitFile(t, bare, policyBase, "a.txt", "a\n")
	r := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, policyBase, tip)
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		t.Fatal(err)
	}
	mustUpdateRef(t, bare, "refs/heads/feat", tip)
	writeServerManifest(t, bare, &manifest.Manifest{Branch: "feat", BranchTip: tip, Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}}})
	_, actions := githubTestRepo(t, srv, tip)
	return checksLandFixture{ts: ts, srv: srv, gh: gh, am: am, bare: bare, tip: tip, actions: actions}
}

// landErr is a refusal's code, message and details.
type landErr struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
}

func postLand(t *testing.T, f checksLandFixture, body string) (int, landErr) {
	t.Helper()
	res := doAuthPOST(t, f.ts, "/api/v1/repos/tester/demo/reviews/R1/land", body, "test-token")
	defer res.Body.Close()
	var env struct {
		Error landErr `json:"error"`
	}
	if res.StatusCode != http.StatusOK {
		if err := json.NewDecoder(res.Body).Decode(&env); err != nil {
			t.Fatal(err)
		}
	}
	return res.StatusCode, env.Error
}
