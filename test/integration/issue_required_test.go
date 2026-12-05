//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// TestRequireFixesOwnerBypass drives [issues] require_fixes through the
// real CLI and server: a writer's stack that names no issue is refused
// issue_required, and gs stack and the review bar's capabilities say so;
// the repo's owner, under the owner bypass (the default), may land it anyway,
// and gs stack, the review bar and the land agree.
func TestRequireFixesOwnerBypass(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndCloneWith(t, map[string]string{
		".gitstack/policy.toml": "[issues]\nrequire_fixes = true\n",
	})
	setRemoteForUser(t, clone, repo, "bob")
	configureGitUser(t, clone, "bob")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-needs-issue")
	commitNewFileAs(t, "bob", clone, "a.txt", "a\n", "A")
	mustGSAs(t, "bob", clone, "push")
	reviewCreateAs(t, "bob", clone, "HEAD~1..HEAD", "needs an issue")

	// bob, a writer: blocked everywhere.
	stack := mustGSAs(t, "bob", clone, "stack")
	for _, want := range []string{"needs a linked issue (the landing policy requires --fixes)", "next: gs stack fixes add <ref>"} {
		if !strings.Contains(stack, want) {
			t.Errorf("gs stack as bob lacks %q:\n%s", want, stack)
		}
	}
	if out := mustSubmitFailAs(t, "bob", clone, "R1", "--squash"); !strings.Contains(out, "issue_required") {
		t.Errorf("bob's submit was not refused issue_required:\n%s", out)
	}
	type caps struct {
		IssueRequired bool `json:"issue_required"`
		Capabilities  struct {
			CanLand       bool    `json:"can_land"`
			LandBlockedBy *string `json:"land_blocked_by"`
		} `json:"capabilities"`
	}
	var asBob caps
	apiGet(t, bobToken, repoBase(repo)+"/reviews/R1", nil, &asBob)
	if !asBob.IssueRequired || asBob.Capabilities.CanLand || asBob.Capabilities.LandBlockedBy == nil || *asBob.Capabilities.LandBlockedBy != "issue_required" {
		t.Errorf("bob's review bar = %+v, want blocked issue_required", asBob)
	}

	// alice, the owner: the same stack, landable past the rule.
	var manifest struct {
		IssueRequired bool `json:"issue_required"`
		IssueBypass   bool `json:"issue_bypass"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/branches/feat-needs-issue/manifest", nil, &manifest)
	if !manifest.IssueRequired || !manifest.IssueBypass {
		t.Errorf("manifest as alice = %+v, want issue_required with issue_bypass", manifest)
	}
	var asAlice caps
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/R1", nil, &asAlice)
	if !asAlice.IssueRequired || !asAlice.Capabilities.CanLand {
		t.Errorf("alice's review bar = %+v, want issue_required and can_land", asAlice)
	}
	apiPost(t, aliceToken, repoBase(repo)+"/reviews/R1/land", map[string]any{"merge_kind": "squash"}, nil)
	if got := landedMergeKind(t, repo, "R1"); got != "squash" {
		t.Errorf("R1 landed as %q, want squash", got)
	}
}
