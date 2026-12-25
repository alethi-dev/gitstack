package users

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

const (
	testIssuer  = "https://sso.example"
	otherIssuer = "https://old-sso.example"
)

// oidcUser signs up handle with an identity at issuer.
func oidcUser(t *testing.T, s Store, handle, issuer, subject string) *User {
	t.Helper()
	u, err := s.Create(context.Background(), NewUser{Handle: handle, Identity: Identity{Method: MethodOIDC, Provider: issuer, Subject: subject}})
	if err != nil {
		t.Fatalf("create %s: %v", handle, err)
	}
	return u
}

func emailSources(t *testing.T, s Store, uid string) map[string]string {
	t.Helper()
	emails, err := s.Emails(context.Background(), uid)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range emails {
		out[e.Address] = e.Source
	}
	return out
}

// A provider's emails are replaced on each sign-in, under the issuer's
// source, and leave an address the user has from GitHub on GitHub's row.
func TestSetOIDCEmails(t *testing.T) {
	ctx := context.Background()
	s := NewPostgresStore(dbtest.Open(t))
	u, err := s.Create(ctx, NewGitHubUser(GitHubProfile{ID: 7, Login: "ann", VerifiedEmails: []string{"ann@gh.example"}}, "ann", ""))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetOIDCEmails(ctx, u.ULID, testIssuer, []string{"Ann@Work.example", "ann@gh.example"}); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"ann@gh.example": EmailSourceGitHub, "ann@work.example": EmailSourceOIDC(testIssuer)}
	if got := emailSources(t, s, u.ULID); !maps.Equal(got, want) {
		t.Errorf("emails = %v; want %v", got, want)
	}
	// The next sign-in's list replaces the last one's.
	if err := s.SetOIDCEmails(ctx, u.ULID, testIssuer, []string{"ann@new.example"}); err != nil {
		t.Fatal(err)
	}
	want = map[string]string{"ann@gh.example": EmailSourceGitHub, "ann@new.example": EmailSourceOIDC(testIssuer)}
	if got := emailSources(t, s, u.ULID); !maps.Equal(got, want) {
		t.Errorf("emails after the second sign-in = %v; want %v", got, want)
	}
	if iss, ok := OIDCEmailIssuer(EmailSourceOIDC(testIssuer)); !ok || iss != testIssuer {
		t.Errorf("OIDCEmailIssuer = %q, %v", iss, ok)
	}
	if _, ok := OIDCEmailIssuer(EmailSourceGitHub); ok {
		t.Error("GitHub's source reads as an OIDC issuer")
	}
}

// Unlinking the user's identity at an issuer drops that issuer's emails;
// another identity at the same issuer keeps them.
func TestRemoveOIDCIdentityDropsItsEmails(t *testing.T) {
	ctx := context.Background()
	s := NewPostgresStore(dbtest.Open(t))
	u := oidcUser(t, s, "bea", testIssuer, "sub-1")
	for _, id := range []Identity{
		{UserULID: u.ULID, Method: MethodOIDC, Provider: testIssuer, Subject: "sub-2"},
		{UserULID: u.ULID, Method: MethodPasskey, Provider: "gitstack.example", Subject: "cred"},
	} {
		if err := s.AddIdentity(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetOIDCEmails(ctx, u.ULID, testIssuer, []string{"bea@work.example"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveIdentity(ctx, u.ULID, MethodOIDC, testIssuer, "sub-1", nil); err != nil {
		t.Fatal(err)
	}
	if got := emailAddrs(t, s, u.ULID); !slices.Equal(got, []string{"bea@work.example"}) {
		t.Errorf("emails with another identity at the issuer left = %v", got)
	}
	if err := s.RemoveIdentity(ctx, u.ULID, MethodOIDC, testIssuer, "sub-2", nil); err != nil {
		t.Fatal(err)
	}
	if got := emailAddrs(t, s, u.ULID); len(got) != 0 {
		t.Errorf("emails after the last identity at the issuer went = %v; want none", got)
	}
}

// Pruning keeps only the trusted issuer's emails, or none.
func TestPruneOIDCEmails(t *testing.T) {
	ctx := context.Background()
	s := NewPostgresStore(dbtest.Open(t))
	u, err := s.Create(ctx, NewGitHubUser(GitHubProfile{ID: 8, Login: "cy", VerifiedEmails: []string{"cy@gh.example"}}, "cy", ""))
	if err != nil {
		t.Fatal(err)
	}
	_ = s.SetOIDCEmails(ctx, u.ULID, testIssuer, []string{"cy@new.example"})
	_ = s.SetOIDCEmails(ctx, u.ULID, otherIssuer, []string{"cy@old.example"})
	n, err := s.PruneOIDCEmails(ctx, testIssuer)
	if err != nil || n != 1 {
		t.Fatalf("PruneOIDCEmails(trusted) = %d, %v; want 1", n, err)
	}
	if got := emailAddrs(t, s, u.ULID); !slices.Equal(got, []string{"cy@gh.example", "cy@new.example"}) {
		t.Errorf("emails = %v", got)
	}
	if n, err := s.PruneOIDCEmails(ctx, ""); err != nil || n != 1 {
		t.Fatalf("PruneOIDCEmails(none) = %d, %v; want 1", n, err)
	}
	if got := emailAddrs(t, s, u.ULID); !slices.Equal(got, []string{"cy@gh.example"}) {
		t.Errorf("emails = %v; want GitHub's alone", got)
	}
}

// A provider that vouches for an address a GitHub-verified user holds does
// not void it for them (the plan's open question 5): the GitHub holder
// keeps it for commit matching and the provider's row is ignored. Two
// provider claims to one address void each other, as two verified holders
// always have.
func TestOIDCEmailLosesToAGitHubHolder(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	s := NewPostgresStore(sqlDB)
	maint, err := s.Create(ctx, NewGitHubUser(GitHubProfile{ID: 9, Login: "maint", Email: "lead@proj.example", VerifiedEmails: []string{"maint@proj.example"}}, "maint", ""))
	if err != nil {
		t.Fatal(err)
	}
	mallory := oidcUser(t, s, "mallory", testIssuer, "m-1")
	if err := s.SetOIDCEmails(ctx, mallory.ULID, testIssuer, []string{"maint@proj.example", "lead@proj.example", "mal@own.example"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		who   *User
		email string
		held  bool
	}{
		{maint, "maint@proj.example", false},
		{maint, "lead@proj.example", false},
		{mallory, "maint@proj.example", true},
		{mallory, "lead@proj.example", true},
		{mallory, "mal@own.example", false},
	} {
		if held, err := s.EmailHeldByOthers(ctx, tc.who.ULID, tc.email); err != nil || held != tc.held {
			t.Errorf("EmailHeldByOthers(%s, %s) = %v, %v; want %v", tc.who.Handle, tc.email, held, err, tc.held)
		}
	}
	// The chart's index leaves the provider's claim out.
	rows, err := db.New(sqlDB).ListAllUserEmails(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var mine []string
	for _, r := range rows {
		if r.UserULID == mallory.ULID {
			mine = append(mine, r.Email)
		}
	}
	if !slices.Equal(mine, []string{"mal@own.example"}) {
		t.Errorf("ListAllUserEmails for the provider user = %v; want only their own address", mine)
	}

	// Two provider claims to one address: neither keeps it.
	nia := oidcUser(t, s, "nia", testIssuer, "n-1")
	if err := s.SetOIDCEmails(ctx, nia.ULID, testIssuer, []string{"mal@own.example"}); err != nil {
		t.Fatal(err)
	}
	for _, u := range []*User{mallory, nia} {
		if held, err := s.EmailHeldByOthers(ctx, u.ULID, "mal@own.example"); err != nil || !held {
			t.Errorf("EmailHeldByOthers(%s) with two provider claims = %v, %v; want held", u.Handle, held, err)
		}
	}
}

// An issuer rewrite moves every identity at the old issuer and the emails
// it vouched for, all or nothing: a subject the new issuer has already
// refuses the whole move. A dry run counts and moves nothing.
func TestRewriteOIDCIssuer(t *testing.T) {
	ctx := context.Background()
	s := NewPostgresStore(dbtest.Open(t))
	ann := oidcUser(t, s, "ann", otherIssuer, "a-1")
	bo := oidcUser(t, s, "bo", otherIssuer, "b-1")
	if err := s.SetOIDCEmails(ctx, ann.ULID, otherIssuer, []string{"ann@acme.example"}); err != nil {
		t.Fatal(err)
	}
	dry, err := s.RewriteOIDCIssuer(ctx, otherIssuer, testIssuer, true)
	if err != nil || dry != (OIDCIssuerRewrite{Identities: 2, Users: 2}) {
		t.Fatalf("dry run = %+v, %v", dry, err)
	}
	if _, ok, _ := s.ByIdentity(ctx, MethodOIDC, otherIssuer, "a-1"); !ok {
		t.Fatal("a dry run moved an identity")
	}

	// bo signed in at the new issuer meanwhile: the move would collide.
	cy := oidcUser(t, s, "cy", testIssuer, "b-1")
	if res, err := s.RewriteOIDCIssuer(ctx, otherIssuer, testIssuer, false); !errors.Is(err, ErrIdentityTaken) || res.Collisions != 1 {
		t.Fatalf("colliding rewrite = %+v, %v; want ErrIdentityTaken with 1 collision", res, err)
	}
	if _, ok, _ := s.ByIdentity(ctx, MethodOIDC, otherIssuer, "a-1"); !ok {
		t.Fatal("a refused rewrite moved an identity")
	}
	if err := s.Delete(ctx, cy.ULID); err != nil {
		t.Fatal(err)
	}

	res, err := s.RewriteOIDCIssuer(ctx, otherIssuer, testIssuer, false)
	if err != nil || res != (OIDCIssuerRewrite{Identities: 2, Users: 2, Emails: 1}) {
		t.Fatalf("rewrite = %+v, %v", res, err)
	}
	for _, tc := range []struct {
		u   *User
		sub string
	}{{ann, "a-1"}, {bo, "b-1"}} {
		if got, ok, err := s.ByIdentity(ctx, MethodOIDC, testIssuer, tc.sub); err != nil || !ok || got.ULID != tc.u.ULID {
			t.Errorf("%s at the new issuer = %v, %v", tc.u.Handle, ok, err)
		}
	}
	if got := emailSources(t, s, ann.ULID); got["ann@acme.example"] != EmailSourceOIDC(testIssuer) {
		t.Errorf("ann's email source = %v; want the new issuer's", got)
	}
}
