//go:build integration

package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect/buildkite/fakebuildkite"
)

// A token with the tags and branches scopes pushes over git within them:
// a new tag and a bot/* branch go through, everything else is refused,
// the pushes are in the audit log as the integration, and a branch the
// token pushes never builds on its own integration.
func TestIntegrationTokenPushes(t *testing.T) {
	repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.toml": "[ci]\nbranches = [\"bot/*\"]\ntags = [\"v*\"]\n"})
	bk := connectBuildkite(t, repo)
	var tok struct {
		FetchToken string `json:"fetch_token"`
	}
	apiPost(t, aliceToken, repoBase(repo)+"/integrations/"+bk.ID+"/fetch_token",
		map[string]any{"scopes": []string{"tags", "branches"}, "branches": []string{"bot/*"}}, &tok)

	// A stack branch, to show a token never pushes one.
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "add a")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add a")
	mustGS(t, clone, "push")

	botURL := strings.Replace(serverURL, "http://", "http://buildkite:"+tok.FetchToken+"@", 1) + "/" + repo + ".git"
	mustGitIn(t, clone, "remote", "add", "bot", botURL)
	mustGitIn(t, clone, "-c", "tag.gpgSign=false", "tag", "v2.0.0", "origin/main")
	mustGitIn(t, clone, "push", "-q", "bot", "v2.0.0")
	mustGitIn(t, clone, "checkout", "-q", "-b", "bot/gen", "origin/main")
	commitNewFile(t, clone, "gen.txt", "generated\n", "generated")
	mustGitIn(t, clone, "push", "-q", "bot", "bot/gen")
	botSHA := revParse(t, clone, "HEAD")

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"main", []string{"push", "bot", "HEAD:refs/heads/main"}, "moves only through a land"},
		{"stack branch", []string{"push", "-f", "bot", "HEAD:refs/heads/feat"}, "carries a stack"},
		{"unmatched branch", []string{"push", "bot", "HEAD:refs/heads/other"}, "only branches matching bot/*"},
		{"tag delete", []string{"push", "bot", ":refs/tags/v2.0.0"}, "only creates tags"},
	} {
		if out, err := runGitIn(clone, tc.args...); err == nil || !strings.Contains(out, tc.want) {
			t.Errorf("%s: %v\n%s", tc.name, err, out)
		}
	}

	// The tag builds; the token's own branch push does not build on its
	// integration.
	waitForBuild(t, revParse(t, clone, "v2.0.0"), "tag")
	time.Sleep(12 * time.Second) // the delivery job runs every 10s
	req, _ := http.NewRequest("GET", serverURL+fakebuildkite.Path+"/api/v2/organizations/sandbox/pipelines/ci/builds?commit="+botSHA, nil)
	req.Header.Set("Authorization", "Bearer "+fakebuildkite.SandboxToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var builds []fakeBuildRow
	_ = json.NewDecoder(res.Body).Decode(&builds)
	res.Body.Close()
	if len(builds) != 0 {
		t.Fatalf("the token's branch push built on its own integration: %+v", builds)
	}

	var audit struct {
		Entries []struct {
			Actor  string `json:"actor"`
			Action string `json:"action"`
		} `json:"audit"`
	}
	apiGet(t, rootToken, "/admin/audit", nil, &audit)
	pushes := 0
	for _, e := range audit.Entries {
		if e.Action == "integration.push" && e.Actor == "integration:"+bk.ID {
			pushes++
		}
	}
	if pushes < 2 {
		t.Fatalf("audited integration pushes = %d, want 2: %+v", pushes, audit.Entries)
	}
}
