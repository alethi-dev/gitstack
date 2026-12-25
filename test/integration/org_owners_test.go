//go:build integration

package integration_test

import (
	"context"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// newOrgRepoAndCloneWith makes an org whose owner is alice, with carol an
// org admin and bob and dave plain members, and no repo grants at all. It
// creates the public repo <org>/app, seeds main with files, and clones it
// for bob, who writes there as an org member. It returns the repo and the
// clone.
func newOrgRepoAndCloneWith(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	org := fmt.Sprintf("itorg%d", repoCounter.Add(1))
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339)
	sqlDB := openServerDB(t, suiteDataDir())
	if err := registry.NewOrgNamespacePostgresStore(sqlDB).Add(ctx, registry.OrgNamespace{Handle: org, CreatedByULID: aliceULID, CreatedAt: now}); err != nil {
		t.Fatalf("add org %s: %v", org, err)
	}
	members := registry.NewOrgMemberPostgresStore(sqlDB)
	for _, m := range []struct{ ulid, role string }{
		{aliceULID, registry.OrgRoleOwner}, {carolULID, registry.OrgRoleAdmin},
		{bobULID, registry.OrgRoleMember}, {daveULID, registry.OrgRoleMember},
	} {
		if _, err := members.Insert(ctx, registry.OrgMember{OrgHandle: org, UserULID: m.ulid, Role: m.role, CreatedAt: now}); err != nil {
			t.Fatalf("add %s to %s: %v", m.ulid, org, err)
		}
	}
	repo := org + "/app"
	if out, err := runGS("", "repo", "create", repo, "--visibility", "public"); err != nil {
		t.Fatalf("gs repo create %s: %v\n%s", repo, err, out)
	}

	work := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = work
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", "--initial-branch=main")
	configureGitUser(t, work, "alice")
	writeFile(t, work, ".gitstack-base", "base for "+repo+"\n")
	git("add", "-f", ".gitstack-base")
	for path, body := range files {
		writeFile(t, work, path, body)
		git("add", "-f", path)
	}
	git("commit", "-q", "-m", "bootstrap main")
	git("push", "-q", serverURL+"/"+repo+".git", "HEAD:refs/heads/main")

	clone := t.TempDir()
	if out, err := exec.Command("git", "clone", "-q", serverURL+"/"+repo+".git", clone).CombinedOutput(); err != nil {
		t.Fatalf("git clone: %v\n%s", err, out)
	}
	setRemoteForUser(t, clone, repo, "bob")
	configureGitUser(t, clone, "bob")
	return repo, clone
}

// TestOrgAdminIsRepoOwner: on an org's repo an org admin is a repo owner.
// A plain member's LGTM on a change to policy.star is refused, an org
// admin's counts as the owner's and lets the member land it, and an org
// admin lands a member's review the policy has not approved (the owner
// bypass), which a plain member may not.
func TestOrgAdminIsRepoOwner(t *testing.T) {
	t.Parallel()
	repo, clone := newOrgRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": starOf("lgtms(1)")})

	mustGitIn(t, clone, "checkout", "-q", "-b", "policy-two")
	writeFile(t, clone, ".gitstack/policy.star", starOf("lgtms(1)")+"# reviewed by an owner\n")
	mustGSAs(t, "bob", clone, "add", ".gitstack/policy.star")
	mustGSAs(t, "bob", clone, "commit", "-m", "policy: note")
	reviewCreateAs(t, "bob", clone, "HEAD~1..HEAD", "policy: note")

	if status, body := apiCallRaw(t, http.MethodPost, daveToken, repoBase(repo)+"/reviews/R1/submit", map[string]any{"verdict": "lgtm"}); status != http.StatusForbidden || !strings.Contains(body, "owners_approval_required") {
		t.Fatalf("a plain member's LGTM on a policy change = %d %s; want 403 owners_approval_required", status, body)
	}
	out := mustSubmitFailAs(t, "bob", clone, "R1")
	if !strings.Contains(out, "owners_approval_required") {
		t.Fatalf("submit with no owner's LGTM lacks owners_approval_required:\n%s", out)
	}
	lgtmAs(t, carolToken, repo, "R1")
	mustGSAs(t, "bob", clone, "submit", "R1")

	mustGitIn(t, clone, "fetch", "-q", "origin")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-unapproved", "origin/main")
	commitNewFileAs(t, "bob", clone, "b.txt", "b\n", "add b")
	reviewCreateAs(t, "bob", clone, "HEAD~1..HEAD", "add b")
	if status, body := apiCallRaw(t, http.MethodPost, daveToken, repoBase(repo)+"/reviews/R2/land", map[string]any{}); status != http.StatusForbidden {
		t.Fatalf("a plain member landing another member's review = %d %s; want 403", status, body)
	}
	if status, body := apiCallRaw(t, http.MethodPost, carolToken, repoBase(repo)+"/reviews/R2/land", map[string]any{}); status != http.StatusOK {
		t.Fatalf("an org admin landing a member's unapproved review = %d %s; want 200 (owner bypass)", status, body)
	}
}
