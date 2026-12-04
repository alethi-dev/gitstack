//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// A token with the comment scope posts a review-wide comment, which the
// review shows as the integration with a bot label; a token without the
// scope, or a person on this route, is refused.
func TestIntegrationTokenComments(t *testing.T) {
	repo, clone := newRepoAndClone(t)
	bk := connectBuildkite(t, repo)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "a.txt", "a\n", "add a")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~1..HEAD", "add a")
	mustGS(t, clone, "push")

	path := repoBase(repo) + "/reviews/R1/integration_comments"
	body := map[string]string{"body": "Build 7 passed: https://buildkite.com/sandbox/ci/builds/7"}
	if status, _ := apiCallRaw(t, "POST", bk.FetchToken, path, body); status != 403 {
		t.Fatalf("a fetch-only token = %d, want 403", status)
	}
	if status, _ := apiCallRaw(t, "POST", aliceToken, path, body); status != 403 {
		t.Fatalf("a person = %d, want 403", status)
	}
	var tok struct {
		FetchToken string `json:"fetch_token"`
	}
	apiPost(t, aliceToken, repoBase(repo)+"/integrations/"+bk.ID+"/fetch_token", map[string]any{"scopes": []string{"comment"}}, &tok)
	if status, out := apiCallRaw(t, "POST", tok.FetchToken, path, body); status != 201 {
		t.Fatalf("a comment token = %d %s\n%s", status, out, serverProcess.tail())
	}
	raw := apiGet(t, aliceToken, repoBase(repo)+"/reviews/R1", nil, nil)
	for _, want := range []string{`"handle":"Buildkite sandbox/ci"`, `"bot":true`, "Build 7 passed"} {
		if !strings.Contains(raw, want) {
			t.Errorf("review missing %s", want)
		}
	}
}
