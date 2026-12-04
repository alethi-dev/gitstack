package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// linkTestGitHub links tester/demo to a fresh bare "GitHub" repo served by
// the local-mode provider and returns that repo's path. The mirror stays
// unwired: pull and prune talk to GitHub themselves.
func linkTestGitHub(t *testing.T, srv *Server) string {
	t.Helper()
	ghRoot := t.TempDir()
	gh := filepath.Join(ghRoot, "tester", "demo.git")
	if err := os.MkdirAll(filepath.Dir(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	must(t, exec.Command("git", "init", "--bare", "--initial-branch=main", gh))
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.repos.SetGitHubLink(context.Background(), "tester", "demo", registry.GitHubLink{
		Owner: "tester", Repo: "demo", RepoID: 9, InstallationID: 1, MirrorEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)
	return gh
}

// refTip reads ref in bare, "" when it does not exist.
func refTip(t *testing.T, bare, ref string) string {
	t.Helper()
	out, err := newGitCmd(bare, "rev-parse", "--verify", "--quiet", ref).Output()
	if err != nil {
		return ""
	}
	return string(out[:len(out)-1])
}

func postJSON(t *testing.T, url, body string, out any) int {
	t.Helper()
	res := authedPost(t, url, body)
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode == 200 {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
	}
	return res.StatusCode
}

// TestRepoPullReportsAndApplies pins the repair pull's per-branch report and
// its writes: a dry run changes nothing, a real run fast-forwards, creates,
// and forces only the branches named in force, leaving a divergent one alone.
func TestRepoPullReportsAndApplies(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base, c1, c2, _ := seedTwoCommits(t, bare)
	gh := linkTestGitHub(t, srv)
	// Forge: main=base, div=c1, keep=c1, ahead=c2. GitHub: main=c1, new=c2,
	// div=other, keep=other2, ahead=c1.
	must(t, newGitCmd(bare, "update-ref", "refs/heads/div", c1))
	must(t, newGitCmd(bare, "update-ref", "refs/heads/keep", c1))
	must(t, newGitCmd(bare, "update-ref", "refs/heads/ahead", c2))
	must(t, newGitCmd(bare, "push", gh, c1+":refs/heads/main", c2+":refs/heads/new", c1+":refs/heads/ahead"))
	other := commitFile(t, gh, base, "other.txt", "other\n")
	other2 := commitFile(t, gh, base, "other2.txt", "other2\n")
	must(t, newGitCmd(gh, "update-ref", "refs/heads/div", other))
	must(t, newGitCmd(gh, "update-ref", "refs/heads/keep", other2))

	type report struct {
		DryRun  bool `json:"dry_run"`
		Actions []struct {
			Branch string `json:"branch"`
			Local  string `json:"local"`
			GitHub string `json:"github"`
			Action string `json:"action"`
		} `json:"actions"`
	}
	url := ts.URL + "/api/v1/repos/tester/demo/pull"
	var dry report
	if code := postJSON(t, url, `{"dry_run":true,"force":["div"]}`, &dry); code != 200 {
		t.Fatalf("dry run status %d", code)
	}
	if !dry.DryRun {
		t.Error("dry_run = false; want true")
	}
	got := map[string]string{}
	for _, a := range dry.Actions {
		got[a.Branch] = a.Action + " " + a.Local + " " + a.GitHub
	}
	want := map[string]string{
		"ahead": "local-ahead " + c2 + " " + c1,
		"div":   "forced " + c1 + " " + other,
		"keep":  "skipped-divergent " + c1 + " " + other2,
		"main":  "pull-ff " + base + " " + c1,
		"new":   "created  " + c2,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dry-run actions = %v; want %v", got, want)
	}
	if tip := refTip(t, bare, "refs/heads/main"); tip != base {
		t.Fatalf("dry run moved main to %s", tip)
	}

	var real report
	if code := postJSON(t, url, `{"force":["div"]}`, &real); code != 200 {
		t.Fatalf("pull status %d", code)
	}
	for ref, want := range map[string]string{
		"refs/heads/main": c1, "refs/heads/new": c2, "refs/heads/div": other,
		"refs/heads/keep": c1, "refs/heads/ahead": c2,
	} {
		if got := refTip(t, bare, ref); got != want {
			t.Errorf("%s = %s; want %s", ref, got, want)
		}
	}
	// The tracking namespace the pull fetches into is cleaned up.
	out, _ := newGitCmd(bare, "for-each-ref", "refs/gitstack/github-incoming/").Output()
	if len(out) != 0 {
		t.Errorf("incoming refs left behind: %s", out)
	}
}

// TestRepoPullRefusesUnlinkedRepo pins the refusal for a repo with no link.
func TestRepoPullRefusesUnlinkedRepo(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/pull", `{}`)
	res.Body.Close()
	if res.StatusCode != 400 {
		t.Fatalf("status %d; want 400", res.StatusCode)
	}
}

// TestRepoPruneMergedProtectsAndDeletes pins prune-merged's report and
// writes: a merged branch is deleted on both sides (only on apply), a
// branch with an open review and one matching a keep glob are protected,
// and an unmerged branch is kept.
func TestRepoPruneMergedProtectsAndDeletes(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base, c1, c2, _ := seedTwoCommits(t, bare)
	gh := linkTestGitHub(t, srv)
	must(t, newGitCmd(bare, "update-ref", "refs/heads/main", c1))
	for _, b := range []string{"merged", "reviewed", "keep/x"} {
		must(t, newGitCmd(bare, "update-ref", "refs/heads/"+b, base))
	}
	must(t, newGitCmd(bare, "update-ref", "refs/heads/unmerged", c2))
	must(t, newGitCmd(bare, "push", gh, c1+":refs/heads/main", base+":refs/heads/merged"))
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "reviewed", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", BaseSHA: base, TipSHA: base}},
	})

	type report struct {
		DryRun  bool                    `json:"dry_run"`
		Actions []githubapp.PruneAction `json:"actions"`
	}
	url := ts.URL + "/api/v1/repos/tester/demo/prune-merged"
	var dry report
	if code := postJSON(t, url, `{"keep":["keep/*"]}`, &dry); code != 200 {
		t.Fatalf("dry run status %d", code)
	}
	want := []githubapp.PruneAction{
		{Branch: "keep/x", Protected: true, Action: githubapp.PruneKeptProtected},
		{Branch: "main", OnGitHub: true, Protected: true, Action: githubapp.PruneKeptProtected},
		{Branch: "merged", Merged: true, OnGitHub: true, MergedBy: githubapp.MergedByAncestor, Action: githubapp.PruneDeleted},
		{Branch: "reviewed", Protected: true, Action: githubapp.PruneKeptProtected},
		{Branch: "unmerged", Action: githubapp.PruneKeptNotMerged},
	}
	if !dry.DryRun || !reflect.DeepEqual(dry.Actions, want) {
		t.Fatalf("dry run = %+v; want dry_run and %+v", dry, want)
	}
	if refTip(t, bare, "refs/heads/merged") == "" || refTip(t, gh, "refs/heads/merged") == "" {
		t.Fatal("dry run deleted a branch")
	}

	var applied report
	if code := postJSON(t, url, `{"keep":["keep/*"],"apply":true}`, &applied); code != 200 {
		t.Fatalf("apply status %d", code)
	}
	if applied.DryRun || !reflect.DeepEqual(applied.Actions, want) {
		t.Fatalf("apply = %+v; want %+v", applied, want)
	}
	if refTip(t, bare, "refs/heads/merged") != "" || refTip(t, gh, "refs/heads/merged") != "" {
		t.Fatal("merged branch survived the prune")
	}
	for _, b := range []string{"keep/x", "reviewed", "unmerged", "main"} {
		if refTip(t, bare, "refs/heads/"+b) == "" {
			t.Errorf("%s was deleted", b)
		}
	}
}
