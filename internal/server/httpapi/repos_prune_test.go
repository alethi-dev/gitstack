package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

func TestMergedPullRequestsByBranch(t *testing.T) {
	t.Parallel()
	got := mergedPullRequestsByBranch([]githubinbound.PullRequest{
		{Number: 123, HeadRef: "fix/ghosts", Merged: true, State: "closed"},
		{Number: 120, HeadRef: "fix/ghosts", State: "closed"}, // closed unmerged
		{Number: 125, HeadRef: "feat/sync", Merged: true, State: "closed"},
		{Number: 130, HeadRef: "feat/open", State: "open"},
		{Number: 131, Merged: true, State: "closed"}, // no head ref
	})
	want := map[string][]int{"fix/ghosts": {123}, "feat/sync": {125}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mergedPullRequestsByBranch = %v; want %v", got, want)
	}
}

// newPruneFixture links tester/linked to a local fake GitHub and gives both
// sides a main holding policyBody as .gitstack/policy.toml, plus "staging"
// and "feature" at main's parent: merged, so prunable unless kept.
func newPruneFixture(t *testing.T, policyBody string) (*Server, func(apply bool) (*http.Response, []byte)) {
	t.Helper()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "linked")
	if err := srv.repos.SetGitHubLink(context.Background(), "tester", "linked", registry.GitHubLink{
		Owner: "tester", Repo: "linked", InstallationID: 1, MirrorEnabled: true,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	ghRoot := t.TempDir()
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: ghRoot})
	if err != nil {
		t.Fatal(err)
	}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)

	bare := registeredBare(t, srv, "tester", "linked")
	gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/staging", Files: map[string]string{"README.md": "hi\n"}, Message: "base"},
		gittest.Commit{Ref: "refs/heads/main", Parent: ":1", Files: map[string]string{".gitstack/policy.toml": policyBody}, Message: "policy"},
	)
	branchSyncGitCapture(t, bare, "update-ref", "refs/heads/feature", "refs/heads/staging")
	gh := filepath.Join(ghRoot, "tester", "linked.git")
	branchSyncMustGit(t, "init", "--bare", "--initial-branch=main", gh)
	branchSyncMustGit(t, "--git-dir", bare, "push", gh, "refs/heads/*:refs/heads/*")

	return srv, func(apply bool) (*http.Response, []byte) {
		body := `{"apply":false,"keep":[]}`
		if apply {
			body = `{"apply":true,"keep":[]}`
		}
		res := doAuthPOST(t, ts, "/api/v1/repos/tester/linked/prune-merged", body, "test-token")
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res, b
	}
}

// Branches matching the [prune] keep globs on main survive a prune on both
// sides and report kept-policy; everything else merged still goes.
func TestRepoPruneHonorsPolicyKeep(t *testing.T) {
	t.Parallel()
	srv, prune := newPruneFixture(t, "[prune]\nkeep = [\"stag*\"]\n")
	for _, apply := range []bool{false, true} {
		res, body := prune(apply)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("apply=%v status = %d; body=%s", apply, res.StatusCode, body)
		}
		var got repoPruneResponse
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		actions := map[string]string{}
		for _, a := range got.Actions {
			actions[a.Branch] = a.Action
		}
		if actions["staging"] != githubapp.PruneKeptPolicy || actions["feature"] != githubapp.PruneDeleted {
			t.Fatalf("apply=%v actions = %v; want staging kept-policy, feature deleted", apply, actions)
		}
	}
	bare := registeredBare(t, srv, "tester", "linked")
	if _, ok := branchSyncLocalRef(t, bare, "staging"); !ok {
		t.Fatal("policy-kept staging was deleted")
	}
	if _, ok := branchSyncLocalRef(t, bare, "feature"); ok {
		t.Fatal("merged feature survived the prune")
	}
}

// An invalid policy.toml refuses the prune outright: the keep list it was
// meant to hold is unknown, and deleting a branch can't be undone.
func TestRepoPruneRefusesInvalidPolicy(t *testing.T) {
	t.Parallel()
	srv, prune := newPruneFixture(t, "[prune]\nkeep = [\"release/[\"]\n")
	res, body := prune(true)
	if res.StatusCode != http.StatusConflict || !strings.Contains(string(body), "policy_invalid") {
		t.Fatalf("status = %d, body = %s; want 409 policy_invalid", res.StatusCode, body)
	}
	bare := registeredBare(t, srv, "tester", "linked")
	for _, b := range []string{"staging", "feature"} {
		if _, ok := branchSyncLocalRef(t, bare, b); !ok {
			t.Fatalf("%s was deleted despite the refusal", b)
		}
	}
}
