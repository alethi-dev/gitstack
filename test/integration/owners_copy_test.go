//go:build integration

package integration_test

import (
	"fmt"
	"os/exec"
	"testing"
)

// TestGrantAndRevocationAreImmediate runs repo grants end to end on the
// real server: bob and carol are writers from newRepoAndClone, and a grant
// or revocation through the collaborators API takes effect for git as soon
// as the call returns.
func TestGrantAndRevocationAreImmediate(t *testing.T) {
	t.Parallel()
	repo, _ := newRepoAndClone(t)
	urlBase := serverURL[len("http://"):]
	cloneURL := fmt.Sprintf("http://dave:%s@%s/%s.git", daveToken, urlBase, repo)
	daveClones := func() bool {
		return exec.Command("git", "clone", "-q", cloneURL, t.TempDir()).Run() == nil
	}
	reads := func(token string) int {
		code, _ := apiCallRaw(t, "GET", token, "/repos/"+repo+"/reviews", nil)
		return code
	}
	var res struct {
		Status string `json:"status"`
	}
	if got := reads(bobToken); got != 200 {
		t.Fatalf("bob reads %s: %d; want 200 from his write grant", repo, got)
	}
	if daveClones() {
		t.Fatal("dave cloned before any grant")
	}

	apiPost(t, aliceToken, "/repos/"+repo+"/collaborators", map[string]any{"ulid": daveULID, "role": "read"}, &res)
	if res.Status != "granted" {
		t.Fatalf("grant = %+v", res)
	}
	if !daveClones() {
		t.Fatal("dave could not clone right after his grant")
	}

	apiCall(t, "DELETE", aliceToken, "/repos/"+repo+"/collaborators/"+daveULID, nil, &res)
	if res.Status != "removed" {
		t.Fatalf("revocation = %+v", res)
	}
	if daveClones() {
		t.Fatal("dave cloned right after his revocation")
	}
	if got := reads(bobToken); got != 200 {
		t.Fatalf("bob reads %s after both changes: %d; want 200", repo, got)
	}
}
