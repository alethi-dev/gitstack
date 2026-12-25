package registry

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

func newOrgNSTestStore(t *testing.T) *OrgNamespacePostgresStore {
	t.Helper()
	return NewOrgNamespacePostgresStore(dbtest.Open(t))
}

func TestOrgNamespaceStore_AddAndByHandle(t *testing.T) {
	s := newOrgNSTestStore(t)
	in := OrgNamespace{
		Handle: "alethi-dev", GitHubOwner: "alethi-dev", GitHubID: 7,
		InstallationID: 42, DisplayName: "alethi-dev", AvatarURL: "http://a",
		CreatedByULID: "importer", CreatedAt: "2026-06-17T00:00:00Z",
	}
	if err := s.Add(context.Background(), in); err != nil {
		t.Fatalf("add: %v", err)
	}
	got, ok := s.ByHandle(context.Background(), "alethi-dev")
	if !ok {
		t.Fatal("ByHandle did not find the org namespace")
	}
	if got.InstallationID != 42 || got.GitHubOwner != "alethi-dev" || got.CreatedByULID != "importer" {
		t.Fatalf("round trip mismatch: %+v", got)
	}
}

func TestOrgNamespaceStore_ByHandleMissing(t *testing.T) {
	s := newOrgNSTestStore(t)
	if _, ok := s.ByHandle(context.Background(), "nope"); ok {
		t.Fatal("ByHandle should report not-found for an unknown handle")
	}
}

func TestOrgNamespaceStore_All(t *testing.T) {
	s := newOrgNSTestStore(t)
	_ = s.Add(context.Background(), OrgNamespace{Handle: "b-org", GitHubOwner: "b-org", CreatedByULID: "x"})
	_ = s.Add(context.Background(), OrgNamespace{Handle: "a-org", GitHubOwner: "a-org", CreatedByULID: "x"})
	all := s.All(context.Background())
	if len(all) != 2 || all[0].Handle != "a-org" {
		t.Fatalf("All() should return both ordered by handle, got %+v", all)
	}
}

// FillGitHubProfile fills an unset avatar and id once and never overwrites
// a set one.
func TestOrgNamespaceStore_FillGitHubProfile(t *testing.T) {
	s := newOrgNSTestStore(t)
	if err := s.Add(context.Background(), OrgNamespace{Handle: "acme", GitHubOwner: "acme", CreatedByULID: "u", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if changed, err := s.FillGitHubProfile(context.Background(), "ACME", "https://a/1", 5); err != nil || !changed {
		t.Fatalf("first fill: %v %v; want a change", changed, err)
	}
	if changed, err := s.FillGitHubProfile(context.Background(), "acme", "https://a/2", 6); err != nil || changed {
		t.Fatalf("second fill: %v %v; want nothing to change", changed, err)
	}
	got, _ := s.ByHandle(context.Background(), "acme")
	if got.AvatarURL != "https://a/1" || got.GitHubID != 5 {
		t.Fatalf("org = %+v; want the first fill kept", got)
	}
}

// SetGitHubOwner records an org's renamed GitHub login, only while the
// GitHub id it is given is the org's own and set: an org with no id on
// record, or another org's id, changes nothing.
func TestOrgNamespaceStore_SetGitHubOwner(t *testing.T) {
	s := newOrgNSTestStore(t)
	ctx := context.Background()
	for _, n := range []OrgNamespace{
		{Handle: "acme", GitHubOwner: "acme", GitHubID: 100, CreatedByULID: "u", CreatedAt: "t"},
		{Handle: "old", GitHubOwner: "old", CreatedByULID: "u", CreatedAt: "t"},
	} {
		if err := s.Add(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.SetGitHubOwner(ctx, "acme", "acme-elsewhere", 200))
	must(s.SetGitHubOwner(ctx, "old", "old-inc", 0))
	if got, _ := s.ByHandle(ctx, "acme"); got.GitHubOwner != "acme" {
		t.Fatalf("acme's login = %q after another org's id; want it kept", got.GitHubOwner)
	}
	if got, _ := s.ByHandle(ctx, "old"); got.GitHubOwner != "old" {
		t.Fatalf("old's login = %q with no id on record; want it kept", got.GitHubOwner)
	}
	must(s.SetGitHubOwner(ctx, "ACME", "acme-inc", 100))
	if got, _ := s.ByHandle(ctx, "acme"); got.GitHubOwner != "acme-inc" || got.Handle != "acme" {
		t.Fatalf("acme = %+v; want login acme-inc under the same handle", got)
	}
}
