package githubapp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
)

func TestGitHubProvider_ConfirmOrgMembership(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer utoken" {
			t.Errorf("want user token auth, got %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/user/memberships/orgs/member-org":
			_, _ = w.Write([]byte(`{"state":"active","role":"member","organization":{"login":"member-org","id":11}}`))
		case "/user/memberships/orgs/admin-org":
			_, _ = w.Write([]byte(`{"state":"active","role":"admin","organization":{"login":"admin-org","id":12}}`))
		case "/user/memberships/orgs/odd-role-org":
			_, _ = w.Write([]byte(`{"state":"active","role":"billing_manager","organization":{"login":"odd-role-org","id":13}}`))
		case "/user/memberships/orgs/invited-org":
			_, _ = w.Write([]byte(`{"state":"pending","role":"member"}`))
		case "/user/memberships/orgs/collab-org":
			// An outside collaborator has no org membership at all.
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		case "/user/memberships/orgs/no-perm-org":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
		case "/user/memberships/orgs/expired-org":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	defer srv.Close()
	p := &gitHubProvider{cfg: config.GitHubAppConfig{APIBaseURL: srv.URL}, httpc: srv.Client()}
	ctx := context.Background()

	for _, tc := range []struct {
		org  string
		want error
		m    OrgMembership
	}{
		{"member-org", nil, OrgMembership{Role: OrgRoleMember, OrgID: 11}},
		{"admin-org", nil, OrgMembership{Role: OrgRoleAdmin, OrgID: 12}},
		// A role GitHub may add later is never read as admin.
		{"odd-role-org", nil, OrgMembership{Role: OrgRoleMember, OrgID: 13}},
		{"invited-org", ErrNotOrgMember, OrgMembership{}},
		{"collab-org", ErrNotOrgMember, OrgMembership{}},
		{"no-perm-org", ErrOrgMembershipUnverifiable, OrgMembership{}},
		{"expired-org", ErrUserAuthorizationRequired, OrgMembership{}},
	} {
		m, err := p.ConfirmOrgMembership(ctx, "utoken", tc.org)
		if tc.want == nil && err != nil {
			t.Errorf("%s: err = %v; want confirmed", tc.org, err)
		}
		if tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v; want %v", tc.org, err, tc.want)
		}
		if m != tc.m {
			t.Errorf("%s: membership = %+v; want %+v", tc.org, m, tc.m)
		}
	}
	if _, err := p.ConfirmOrgMembership(ctx, "", "member-org"); !errors.Is(err, ErrUserAuthorizationRequired) {
		t.Errorf("no token: err = %v; want ErrUserAuthorizationRequired", err)
	}
}

// membershipStub answers ConfirmOrgMembership from a per-org table: a nil
// error confirms the membership with the org's role in roles (plain member
// when absent).
type membershipStub struct {
	Provider
	answers map[string]error
	roles   map[string]string
	asked   []string
}

func (m *membershipStub) ConfirmOrgMembership(_ context.Context, _, org string) (OrgMembership, error) {
	m.asked = append(m.asked, org)
	if err, ok := m.answers[org]; ok {
		if err != nil {
			return OrgMembership{}, err
		}
		if role := m.roles[org]; role != "" {
			return OrgMembership{Role: role}, nil
		}
		return OrgMembership{Role: OrgRoleMember}, nil
	}
	return OrgMembership{}, ErrNotOrgMember
}

// Only orgs GitHub confirms the user is an admin of come back: user-account
// installations are never asked about, a plain member's org is reported
// apart, an outside collaborator's org is dropped, and an unverifiable org
// is dropped with its error surfaced for logging.
func TestConfirmedOrgAdminInstallations(t *testing.T) {
	stub := &membershipStub{answers: map[string]error{
		"admin-org":   nil,
		"member-org":  nil,
		"collab-org":  ErrNotOrgMember,
		"no-perm-org": ErrOrgMembershipUnverifiable,
	}, roles: map[string]string{"admin-org": OrgRoleAdmin}}
	got, members, err := ConfirmedOrgAdminInstallations(context.Background(), stub, "utoken", []UserInstallation{
		{ID: 1, Account: "alice", AccountType: "User"},
		{ID: 2, Account: "admin-org", AccountType: AccountTypeOrganization},
		{ID: 6, Account: "member-org", AccountType: AccountTypeOrganization},
		{ID: 3, Account: "collab-org", AccountType: AccountTypeOrganization},
		{ID: 4, Account: "no-perm-org", AccountType: AccountTypeOrganization},
		{ID: 5, Account: "bob", AccountType: "User"},
		{ID: 0, Account: "admin-org", AccountType: AccountTypeOrganization},
	})
	if len(got) != 1 || got[0] != 2 {
		t.Fatalf("confirmed admin = %v; want [2]", got)
	}
	if len(members) != 1 || members[0] != "member-org" {
		t.Fatalf("plain member orgs = %v; want [member-org]", members)
	}
	if !errors.Is(err, ErrOrgMembershipUnverifiable) {
		t.Fatalf("err = %v; want the unverifiable org's error", err)
	}
	for _, org := range stub.asked {
		if org == "alice" || org == "bob" {
			t.Fatalf("asked GitHub about user account %q", org)
		}
	}
}
