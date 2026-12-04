//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// A push to a GitHub-managed branch is refused at the push hook: GitHub owns
// it, and GitStack only follows it.
func TestPushToGitHubManagedBranchRefused(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndCloneWith(t, map[string]string{
		".gitstack/policy.toml": "[mirror]\ngithub_managed = [\"production\"]\n",
	})
	mustGitIn(t, clone, "checkout", "-q", "-b", "production")
	commitNewFile(t, clone, "p.txt", "p\n", "deploy tweak")
	out, err := runGS(clone, "push")
	if err == nil {
		t.Fatalf("push to a GitHub-managed branch succeeded:\n%s", out)
	}
	if !strings.Contains(out, "production is managed on GitHub") {
		t.Fatalf("push refusal does not explain the managed branch:\n%s", out)
	}

}
