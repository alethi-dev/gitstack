package server_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// TestHandleNamespace_ImportPanelsForOrgManagers verifies the GitHub
// import/create panels render on an org namespace home for org owners, org
// admins, and site admins, and never for plain members, outsiders, or
// anonymous visitors (who see the same panel-free page).
func TestHandleNamespace_ImportPanelsForOrgManagers(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(opts *uiserver.Options) {
		opts.GitHubAppEnabled = true
	})

	addUser := func(handle string, admin bool) (uid, sid string) {
		t.Helper()
		uid, _ = ulid.New()
		if err := opts.Users.Add(context.Background(), users.User{
			ULID: uid, Handle: handle, IsAdmin: admin, CreatedAt: "2026-07-10T00:00:00Z",
		}); err != nil {
			t.Fatalf("Users.Add(%s): %v", handle, err)
		}
		sid = randID(t)
		opts.Sessions.Put(context.Background(), sid, sessions.Session{
			UserULID: uid, CSRFToken: "csrf-" + handle, ExpiresAt: time.Now().Add(time.Hour),
		})
		return uid, sid
	}

	ownerID, ownerSID := addUser("olivia", false)
	adminID, adminSID := addUser("adam", false)
	memberID, memberSID := addUser("mia", false)
	_, outsiderSID := addUser("outsider", false)
	_, rootSID := addUser("root", true)

	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", DisplayName: "Acme Inc",
		CreatedByULID: ownerID, CreatedAt: "2026-07-10T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}
	if err := opts.OrgMembers.SeedOwner(context.Background(), "acme", ownerID, "2026-07-10T00:00:00Z"); err != nil {
		t.Fatalf("SeedOwner: %v", err)
	}
	for uid, role := range map[string]string{adminID: registry.OrgRoleAdmin, memberID: registry.OrgRoleMember} {
		if err := opts.OrgMembers.Upsert(context.Background(), registry.OrgMember{
			OrgHandle: "acme", UserULID: uid, Role: role, CreatedAt: "2026-07-10T00:00:00Z",
		}); err != nil {
			t.Fatalf("OrgMembers.Upsert: %v", err)
		}
	}

	fetch := func(sid string) string {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, hs.URL+"/acme", nil)
		if sid != "" {
			req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET /acme: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /acme = %d", resp.StatusCode)
		}
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}

	const importCard = `id="github-import-card"`
	const createCard = `id="github-create-card"`
	for name, sid := range map[string]string{"owner": ownerSID, "org admin": adminSID, "site admin": rootSID} {
		html := fetch(sid)
		if !strings.Contains(html, importCard) {
			t.Errorf("%s view missing import panel", name)
		}
		if !strings.Contains(html, createCard) {
			t.Errorf("%s view missing create panel", name)
		}
	}
	for name, sid := range map[string]string{"member": memberSID, "outsider": outsiderSID, "anonymous": ""} {
		html := fetch(sid)
		if strings.Contains(html, importCard) {
			t.Errorf("%s view leaks import panel", name)
		}
		if strings.Contains(html, createCard) {
			t.Errorf("%s view leaks create panel", name)
		}
	}
}
