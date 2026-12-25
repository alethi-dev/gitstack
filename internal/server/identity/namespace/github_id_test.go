package namespace

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// EnsureOrg matches an existing org by GitHub id: the login of a renamed or
// deleted GitHub org can be taken by another account, which must not be
// handed the existing org. An org with no id on record (from before ids)
// matches nothing but local mode's id-less answers until it is linked.
// Before the fix the login alone matched.
func TestEnsureOrg_MatchesByGitHubID(t *testing.T) {
	t.Parallel()
	ons, oms := syncStores(t) // acme, no GitHub id on record
	us := fakeUsers{byHandle: map[string]*users.User{}}
	ctx := context.Background()

	if _, err := EnsureOrg(ctx, ons, oms, us, fakeRepos{}, "acme", "", 5, 42, "bob"); !errors.Is(err, ErrOrgGitHubUnrecorded) {
		t.Fatalf("pre-id org: err = %v; want ErrOrgGitHubUnrecorded", err)
	}
	if got, err := EnsureOrg(ctx, ons, oms, us, fakeRepos{}, "acme", "", 0, 42, "bob"); err != nil || got.Handle != "acme" {
		t.Fatalf("pre-id org, no id given (local mode): %+v, %v; want the org", got, err)
	}

	if err := LinkOrgGitHubID(ctx, ons, "ACME", 5, 42, false); err != nil {
		t.Fatal(err)
	}
	if err := LinkOrgGitHubID(ctx, ons, "acme", 6, 42, false); err != nil {
		t.Fatal(err)
	}
	org, _ := ons.ByHandle(ctx, "acme")
	if org.GitHubID != 5 {
		t.Fatalf("org id = %d; want 5, linked once and never changed", org.GitHubID)
	}
	if got, err := EnsureOrg(ctx, ons, oms, us, fakeRepos{}, "acme", "", 5, 42, "bob"); err != nil || got.GitHubID != 5 {
		t.Fatalf("same account: %+v, %v; want the org", got, err)
	}
	for _, id := range []int64{6, 0} {
		if _, err := EnsureOrg(ctx, ons, oms, us, fakeRepos{}, "acme", "", id, 42, "bob"); !errors.Is(err, ErrOrgGitHubMismatch) {
			t.Errorf("id %d: err = %v; want ErrOrgGitHubMismatch", id, err)
		}
	}
	if _, member := oms.Get(ctx, "acme", "bob"); member {
		t.Error("EnsureOrg made bob a member")
	}
}

func TestMatchOrgGitHubID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		stored, given int64
		want          error
	}{
		{5, 5, nil}, {0, 0, nil},
		{0, 5, ErrOrgGitHubUnrecorded},
		{5, 6, ErrOrgGitHubMismatch}, {5, 0, ErrOrgGitHubMismatch},
	} {
		if err := MatchOrgGitHubID(&registry.OrgNamespace{GitHubID: tc.stored}, tc.given); !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
			t.Errorf("stored %d, given %d: err = %v; want %v", tc.stored, tc.given, err, tc.want)
		}
	}
}

// The first GitHub id of a pre-id org is recorded only through the
// installation the org was created with, or by a site admin, and an id on
// record is never changed.
func TestLinkOrgGitHubID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		orgInstall, orgGitHubID int64
		callerInstall, githubID int64
		siteAdmin               bool
		want                    int64
	}{
		{name: "matching installation links", orgInstall: 42, callerInstall: 42, githubID: 5, want: 5},
		{name: "other installation does not", orgInstall: 42, callerInstall: 43, githubID: 5, want: 0},
		{name: "org installation 0 does not", orgInstall: 0, callerInstall: 0, githubID: 5, want: 0},
		{name: "site admin links", orgInstall: 42, callerInstall: 43, githubID: 5, siteAdmin: true, want: 5},
		{name: "a set id is never changed", orgInstall: 42, orgGitHubID: 7, callerInstall: 42, githubID: 5, siteAdmin: true, want: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ons := registry.NewOrgNamespacePostgresStore(dbtest.Open(t))
			ctx := context.Background()
			if err := ons.Add(ctx, registry.OrgNamespace{
				Handle: "acme", GitHubOwner: "acme", GitHubID: tc.orgGitHubID, InstallationID: tc.orgInstall,
				CreatedByULID: "owner1", CreatedAt: "t",
			}); err != nil {
				t.Fatal(err)
			}
			if err := LinkOrgGitHubID(ctx, ons, "acme", tc.githubID, tc.callerInstall, tc.siteAdmin); err != nil {
				t.Fatal(err)
			}
			if org, _ := ons.ByHandle(ctx, "acme"); org.GitHubID != tc.want {
				t.Fatalf("org id = %d; want %d", org.GitHubID, tc.want)
			}
		})
	}
}
