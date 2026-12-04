package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func TestHandleMeIncludesGitHubLogin(t *testing.T) {
	t.Parallel()
	// Reuse the aliceUser fixture (handle "alice", token=aliceToken).
	uid, _ := ulid.New()
	u := users.User{
		ULID: uid, Handle: "alice", DisplayName: "Alice",
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
		GitHubID:    42,
		GitHubLogin: "alice",
	}
	ts, _ := newServerWithUsers(t, []users.User{u})
	req, _ := http.NewRequest("GET", ts.URL+"/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(res.Body).Decode(&body)
	if body["github_login"] != "alice" {
		t.Errorf("github_login = %v; want alice", body["github_login"])
	}
}

func TestMeReturnsHandleWithoutAdminStatus(t *testing.T) {
	t.Parallel()
	uid, _ := ulid.New()
	u := users.User{
		ULID: uid, Handle: "alice", DisplayName: "Alice",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		IsAdmin:   true,
	}
	ts, _ := newServerWithUsers(t, []users.User{u})
	req, _ := http.NewRequest("GET", ts.URL+"/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var got map[string]any
	if err := json.NewDecoder(res.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got["handle"] != "alice" {
		t.Errorf("me payload = %+v", got)
	}
	if _, ok := got["is_admin"]; ok {
		t.Errorf("me payload exposes is_admin: %+v", got)
	}
}

// /me carries the author of the commits the server writes for the user:
// the default, then their choice.
func TestMeCommitIdentity(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.DisplayName = "Alice A"
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	srv.cfg.PublicURL = "https://gitstack.example:8443"
	me := func() map[string]any {
		t.Helper()
		res := doAuthGET(t, ts, "/api/v1/me", aliceToken)
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET /me = %d", res.StatusCode)
		}
		var out map[string]any
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := me(); got["commit_name"] != "Alice A" || got["commit_email"] != alice.Handle+"@users.noreply.gitstack.example" {
		t.Errorf("default = %v <%v>", got["commit_name"], got["commit_email"])
	}
	if err := srv.users.SetCommitIdentity(t.Context(), alice.ULID, "A. A.", alice.Handle+"@users.noreply.old.example"); err != nil {
		t.Fatal(err)
	}
	if got := me(); got["commit_name"] != "A. A." || got["commit_email"] != alice.Handle+"@users.noreply.gitstack.example" {
		t.Errorf("chosen = %v <%v>; want the name and the noreply on this host", got["commit_name"], got["commit_email"])
	}
}
