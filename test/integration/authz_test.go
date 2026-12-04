//go:build integration

package integration_test

import (
	"fmt"
	"os/exec"
	"testing"
)

// TestAuthzStrangerCannotClone verifies that a user with no access to
// alice's repo can't clone it via smart HTTP.
func TestAuthzStrangerCannotClone(t *testing.T) {
	t.Parallel()
	repo, _ := newRepoAndClone(t)

	urlBase := serverURL[len("http://"):]
	cloneURL := fmt.Sprintf("http://eve:%s@%s/%s.git", eveToken, urlBase, repo)
	out, err := exec.Command("git", "clone", "-q", cloneURL, t.TempDir()).CombinedOutput()
	if err == nil {
		t.Fatalf("clone should have failed for stranger; out=%s", out)
	}
}

// TestAuthzReadCollabCanClone verifies that adding a user as a read-collab
// lets them clone via smart HTTP.
func TestAuthzReadCollabCanClone(t *testing.T) {
	t.Parallel()
	repo, _ := newRepoAndClone(t)
	grantCollab(t, repo, daveULID, "read")

	urlBase := serverURL[len("http://"):]
	cloneURL := fmt.Sprintf("http://dave:%s@%s/%s.git", daveToken, urlBase, repo)
	if out, err := exec.Command("git", "clone", "-q", cloneURL, t.TempDir()).CombinedOutput(); err != nil {
		t.Fatalf("read-collab clone failed: %v\n%s", err, out)
	}
}

// TestAuthzReadCollabCannotPush verifies that a read-only collaborator gets
// rejected when they try to push.
func TestAuthzReadCollabCannotPush(t *testing.T) {
	t.Parallel()
	repo, _ := newRepoAndClone(t)
	grantCollab(t, repo, daveULID, "read")

	clone := t.TempDir()
	urlBase := serverURL[len("http://"):]
	cloneURL := fmt.Sprintf("http://dave:%s@%s/%s.git", daveToken, urlBase, repo)
	if out, err := exec.Command("git", "clone", "-q", cloneURL, clone).CombinedOutput(); err != nil {
		t.Fatalf("read-collab clone failed: %v\n%s", err, out)
	}
	mustGitIn(t, clone, "config", "user.email", "dave@gitstack.test")
	mustGitIn(t, clone, "config", "user.name", "dave")
	// Add an empty commit and try to push.
	mustGitIn(t, clone, "commit", "--allow-empty", "-m", "should be rejected")
	out, err := exec.Command("git", "-C", clone, "push", "origin", "HEAD:refs/heads/main").CombinedOutput()
	if err == nil {
		t.Fatalf("push should have failed for read-only collab; out=%s", out)
	}
}
