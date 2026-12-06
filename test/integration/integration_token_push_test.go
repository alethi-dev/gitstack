//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// A token with the tags and branches scopes pushes over git within them:
// a new tag and a bot/* branch go through, everything else is refused,
// and the pushes are in the audit log as the integration.
func TestIntegrationTokenPushes(t *testing.T) {
	repo, clone := newRepoAndCloneWith(t, map[string]string{})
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
