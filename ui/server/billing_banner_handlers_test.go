package server_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// TestRepoHome_ReadOnlyBanner proves the repo-home read-only banner renders
// for the repo's owner with the contact link, the concrete (no placeholder)
// export command matching the page's own clone URL, and the delete
// guidance -- and is entirely absent for a visitor who cannot act, even
// though the namespace is over quota for everyone.
func TestRepoHome_ReadOnlyBanner(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *uiserver.Options) {
		o.NamespaceReadOnlyReason = func(context.Context, string) *billing.ReadOnlyReason {
			// Storage: the freeze a web-only user cannot diagnose from any
			// list the console already shows, so it is the one the banner
			// most has to name (#229).
			return &billing.ReadOnlyReason{Limit: billing.LimitStorage, Used: 3 << 30, Max: 2 << 30}
		}
	})
	ownerULID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: ownerULID, Handle: "joel", CreatedAt: "2026-07-17T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add owner: %v", err)
	}
	outsiderULID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: outsiderULID, Handle: "mallory", CreatedAt: "2026-07-17T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add outsider: %v", err)
	}
	testutil.MustRegisterRepo(t, opts, "joel", "site", ownerULID)
	// The registry helper defaults to private visibility; make the repo
	// public so the outsider's request reaches handleRepoHome at all --
	// banner visibility, not repo readability, is what this test pins (the
	// design's own carve-out keeps read access working on a read-only
	// namespace regardless).
	if err := opts.Repos.SetVisibility(context.Background(), "joel", "site", registry.VisibilityPublic); err != nil {
		t.Fatalf("SetVisibility: %v", err)
	}

	ownerSID := "sid-joel"
	opts.Sessions.Put(context.Background(), ownerSID, sessions.Session{UserULID: ownerULID, CSRFToken: "csrf-joel", ExpiresAt: time.Now().Add(time.Hour)})
	outsiderSID := "sid-mallory"
	opts.Sessions.Put(context.Background(), outsiderSID, sessions.Session{UserULID: outsiderULID, CSRFToken: "csrf-mallory", ExpiresAt: time.Now().Add(time.Hour)})

	ownerResp, ownerBody := getWithSession(t, hs.URL, "/joel/site", ownerSID)
	if ownerResp.StatusCode != http.StatusOK {
		t.Fatalf("owner status = %d; want 200, body=%s", ownerResp.StatusCode, ownerBody)
	}
	if !containsAll(ownerBody,
		`data-testid="readonly-banner"`,
		"This namespace is over its plan storage quota, so repos are read only.",
		"Storage used: 3.0 GiB of 2.0 GiB (1.0 GiB over)",
		`href="mailto:dev@alethi.dev"`,
		`data-readonly-contact`,
		"git clone --mirror",
		"/joel/site.git",
		"Open a repo and use Danger zone to delete it.",
	) {
		t.Errorf("owner should see the read-only banner with export/delete guidance: %s", ownerBody)
	}
	if containsAll(ownerBody, "<repo>") {
		t.Errorf("repo page's export command should be concrete, not a placeholder: %s", ownerBody)
	}

	outsiderResp, outsiderBody := getWithSession(t, hs.URL, "/joel/site", outsiderSID)
	if outsiderResp.StatusCode != http.StatusOK {
		t.Fatalf("outsider status = %d; want 200, body=%s", outsiderResp.StatusCode, outsiderBody)
	}
	if containsAll(outsiderBody, `data-testid="readonly-banner"`) {
		t.Errorf("a viewer who cannot act should see no read-only banner: %s", outsiderBody)
	}
}

// TestNamespaceHome_BannerVisibilityByRole exercises the full org-role
// matrix on the namespace home page: org owner/admin/site-admin can act on
// an over-quota org namespace's read-only banner; a plain org member and an
// anonymous visitor see nothing.
func TestNamespaceHome_BannerVisibilityByRole(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *uiserver.Options) {
		o.NamespaceReadOnlyReason = func(_ context.Context, ns string) *billing.ReadOnlyReason {
			if ns != "acme" {
				return nil
			}
			// Storage: since #223 it is the only overage that can freeze a
			// namespace, so it is the only reason this seam can ever be
			// handed. A member or repo count over its cap refuses the add or
			// the create and renders no banner at all.
			return &billing.ReadOnlyReason{Limit: billing.LimitStorage, Used: 5 << 30, Max: 2 << 30}
		}
	})

	addUser := func(handle string, admin bool) (string, string) {
		t.Helper()
		uid, _ := ulid.New()
		if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: handle, IsAdmin: admin, CreatedAt: "2026-07-17T00:00:00Z"}); err != nil {
			t.Fatalf("Users.Add(%s): %v", handle, err)
		}
		sid := "sid-" + handle
		opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: uid, CSRFToken: "csrf-" + handle, ExpiresAt: time.Now().Add(time.Hour)})
		return uid, sid
	}

	ownerUID, ownerSID := addUser("olivia", false)
	_, adminSID := addUser("adam", false)
	_, memberSID := addUser("mia", false)
	_, rootSID := addUser("root", true)
	_, outsiderSID := addUser("outsider", false)

	if err := opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{
		Handle: "acme", GitHubOwner: "acme", DisplayName: "Acme Inc",
		CreatedByULID: ownerUID, CreatedAt: "2026-07-17T00:00:00Z",
	}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}
	if err := opts.OrgMembers.SeedOwner(context.Background(), "acme", ownerUID, "2026-07-17T00:00:00Z"); err != nil {
		t.Fatalf("SeedOwner: %v", err)
	}
	adminUID := mustULIDForSession(t, opts, adminSID)
	memberUID := mustULIDForSession(t, opts, memberSID)
	if err := opts.OrgMembers.Upsert(context.Background(), registry.OrgMember{OrgHandle: "acme", UserULID: adminUID, Role: registry.OrgRoleAdmin, CreatedAt: "2026-07-17T00:00:00Z"}); err != nil {
		t.Fatalf("Upsert admin: %v", err)
	}
	if err := opts.OrgMembers.Upsert(context.Background(), registry.OrgMember{OrgHandle: "acme", UserULID: memberUID, Role: registry.OrgRoleMember, CreatedAt: "2026-07-17T00:00:00Z"}); err != nil {
		t.Fatalf("Upsert member: %v", err)
	}

	cases := []struct {
		name    string
		sid     string
		wantSee bool
	}{
		{"org owner sees banner", ownerSID, true},
		{"org admin sees banner", adminSID, true},
		{"site admin sees banner", rootSID, true},
		{"plain org member sees nothing", memberSID, false},
		{"unaffiliated user sees nothing", outsiderSID, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := getWithSession(t, hs.URL, "/acme", tc.sid)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d; want 200, body=%s", resp.StatusCode, body)
			}
			got := containsAll(body, `data-testid="readonly-banner"`)
			if got != tc.wantSee {
				t.Errorf("banner present = %v, want %v\nbody: %s", got, tc.wantSee, body)
			}
			// "<repo>" is HTML-escaped by the template (it's a literal text
			// node, not markup), so the rendered source carries the entity
			// form.
			if tc.wantSee && !containsAll(body, "acme/&lt;repo&gt;.git", `href="mailto:dev@alethi.dev"`) {
				t.Errorf("banner missing expected placeholder export command / contact link: %s", body)
			}
			// The freeze this namespace is under must be named on the page,
			// not summarized as "over its plan limits".
			if tc.wantSee && !containsAll(body,
				"This namespace is over its plan storage quota, so repos are read only.",
				"Storage used: 5.0 GiB of 2.0 GiB (3.0 GiB over)",
			) {
				t.Errorf("banner does not name the storage quota and overage: %s", body)
			}
		})
	}

	// Anonymous: no session at all.
	t.Run("anonymous sees nothing", func(t *testing.T) {
		resp, body := getWithSession(t, hs.URL, "/acme", "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d; want 200, body=%s", resp.StatusCode, body)
		}
		if containsAll(body, `data-testid="readonly-banner"`) {
			t.Errorf("anonymous visitor should see no banner: %s", body)
		}
	})
}

func mustULIDForSession(t *testing.T, opts uiserver.Options, sid string) string {
	t.Helper()
	sess, ok := opts.Sessions.Get(context.Background(), sid)
	if !ok {
		t.Fatalf("session %s not found", sid)
	}
	return sess.UserULID
}
