//go:build integration

package integration_test

import (
	"os"
	"strings"
	"testing"
)

// TestAdminUserDeleteLifecycle drives user deletion end to end against the
// real server: a user who owns repos cannot be deleted, the explicit
// ?repos=delete cascade removes the repos everywhere (registry AND storage)
// before the account, and a later registrant of the freed handle starts
// from a clean namespace with no access to anything the old account had.
func TestAdminUserDeleteLifecycle(t *testing.T) {
	// 1. Mint the victim through the admin API; the response carries their
	// one-time plaintext token.
	var created struct {
		Token string `json:"token"`
		ULID  string `json:"ulid"`
	}
	apiPost(t, rootToken, "/users",
		map[string]any{"handle": "victim", "display_name": "Victim", "email": "victim@gitstack.test"},
		&created)
	if created.Token == "" {
		t.Fatal("no token minted for victim")
	}

	// 2. The victim creates a repo under their own namespace.
	apiPost(t, created.Token, "/repos", map[string]any{"namespace": "victim", "name": "solo"}, nil)
	id := serverRepoID(t, suiteDataDir(), "victim", "solo")
	if row := truthRepo(t, suiteDataDir(), id); !row.DeletedAt.IsZero() {
		t.Fatalf("repo deleted in the truth right after create: %+v", row)
	}
	bare := serverBare(t, suiteServer(), "victim", "solo")
	if _, err := os.Stat(bare); err != nil {
		t.Fatalf("repo cache missing after a read: %v", err)
	}

	// 3. Plain delete is refused while the namespace holds repos.
	status, body := apiCallRaw(t, "DELETE", rootToken, "/admin/users/victim", nil)
	if status != 409 || !strings.Contains(body, "owns_repos") || !strings.Contains(body, "victim/solo") {
		t.Fatalf("delete with repos = %d %s; want 409 owns_repos naming victim/solo", status, body)
	}
	if status, _ := apiCallRaw(t, "GET", rootToken, "/admin/users/victim", nil); status != 200 {
		t.Fatalf("victim vanished after refused delete: %d", status)
	}

	// 4. The explicit cascade removes repos first, then the account.
	if status, body := apiCallRaw(t, "DELETE", rootToken, "/admin/users/victim?repos=delete", nil); status != 200 {
		t.Fatalf("cascade delete = %d %s; want 200", status, body)
	}
	if status, _ := apiCallRaw(t, "GET", rootToken, "/admin/users/victim", nil); status != 404 {
		t.Fatalf("victim still present after cascade delete: %d", status)
	}
	if status, _ := apiCallRaw(t, "GET", rootToken, "/repos/victim/solo/", nil); status != 404 {
		t.Fatalf("victim/solo still in the registry after cascade delete: %d", status)
	}
	if row := truthRepo(t, suiteDataDir(), id); row.DeletedAt.IsZero() {
		t.Fatalf("repo still live in the truth after the cascade: %+v", row)
	}
	if _, err := os.Stat(bare); !os.IsNotExist(err) {
		t.Fatalf("repo cache survived the cascade: stat err = %v", err)
	}
	// The deleted user's credentials are revoked, not just orphaned.
	if status, _ := apiCallRaw(t, "GET", created.Token, "/me", nil); status != 401 {
		t.Fatalf("victim token still valid after delete: %d", status)
	}

	// 5. The freed handle can be re-registered — and starts clean.
	var second struct {
		Token string `json:"token"`
		ULID  string `json:"ulid"`
	}
	apiPost(t, rootToken, "/users",
		map[string]any{"handle": "victim", "display_name": "Second Victim", "email": "victim2@gitstack.test"},
		&second)
	if second.Token == "" || second.ULID == created.ULID {
		t.Fatalf("re-registration broken: token=%q ulid=%q (old %q)", second.Token, second.ULID, created.ULID)
	}
	// Nothing carried over: the namespace is empty and the old repo name is
	// free for a fresh, unrelated repo.
	if status, _ := apiCallRaw(t, "GET", second.Token, "/repos/victim/solo/", nil); status == 200 {
		t.Fatal("freed-handle claimant reached a repo that should be gone")
	}
	apiPost(t, second.Token, "/repos", map[string]any{"namespace": "victim", "name": "solo"}, nil)
	if status, _ := apiCallRaw(t, "GET", second.Token, "/repos/victim/solo/", nil); status != 200 {
		t.Fatalf("fresh repo under re-registered handle not reachable: %d", status)
	}
}
