package users

import (
	"context"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func seedBootstrapUser(t *testing.T, s Store, handle string, githubID int64, admin bool) string {
	t.Helper()
	uid, _ := ulid.New()
	if err := s.Add(context.Background(), User{
		ULID: uid, Handle: handle, DisplayName: handle,
		CreatedAt: "2026-06-12T00:00:00Z", GitHubID: githubID, IsAdmin: admin,
	}); err != nil {
		t.Fatalf("Add(%s): %v", handle, err)
	}
	return uid
}

func TestBootstrapAdminsPromotesListedAccounts(t *testing.T) {
	s := NewPostgresStore(dbtest.Open(t))
	seedBootstrapUser(t, s, "joel", 42, false)
	seedBootstrapUser(t, s, "mallory", 43, false)
	seedBootstrapUser(t, s, "root", 44, true) // already admin: not re-promoted

	promoted, err := BootstrapAdmins(context.Background(), s, AdminAccounts{GitHubIDs: []int64{42, 44, 999}})
	if err != nil {
		t.Fatalf("BootstrapAdmins: %v", err)
	}
	if len(promoted) != 1 || promoted[0] != "joel" {
		t.Fatalf("promoted = %v; want [joel]", promoted)
	}
	if u, _ := s.ByHandle(context.Background(), "joel"); !u.IsAdmin {
		t.Fatal("joel not promoted")
	}
	if u, _ := s.ByHandle(context.Background(), "mallory"); u.IsAdmin {
		t.Fatal("unlisted user promoted")
	}
}

// A handle match is not an account match: whoever holds a listed admin's
// old handle gets nothing.
func TestEnsureAdminPromotesOnlyListedAccounts(t *testing.T) {
	s := NewPostgresStore(dbtest.Open(t))
	seedBootstrapUser(t, s, "joel", 42, false)
	seedBootstrapUser(t, s, "mallory", 43, false)
	seedBootstrapUser(t, s, "dev", 0, false)

	joel, _ := s.ByHandle(context.Background(), "joel")
	next, err := EnsureAdmin(context.Background(), s, joel, AdminAccounts{GitHubIDs: []int64{42}})
	if err != nil {
		t.Fatalf("EnsureAdmin: %v", err)
	}
	if !next.IsAdmin {
		t.Fatal("listed account not promoted")
	}
	if stored, _ := s.ByHandle(context.Background(), "joel"); !stored.IsAdmin {
		t.Fatal("promotion not persisted")
	}

	for _, h := range []string{"mallory", "dev"} {
		u, _ := s.ByHandle(context.Background(), h)
		next, err = EnsureAdmin(context.Background(), s, u, AdminAccounts{GitHubIDs: []int64{42, 0}})
		if err != nil {
			t.Fatalf("EnsureAdmin(%s): %v", h, err)
		}
		if next.IsAdmin {
			t.Fatalf("unlisted user %s promoted", h)
		}
	}

	if out, err := EnsureAdmin(context.Background(), s, nil, AdminAccounts{GitHubIDs: []int64{42}}); err != nil || out != nil {
		t.Fatalf("nil user: out=%v err=%v", out, err)
	}
}

// user:<ulid> entries name accounts with no GitHub account at all, at boot
// and at sign-in; a ULID nobody holds is skipped, and an account listed
// both ways is promoted once.
func TestBootstrapAdminsByULID(t *testing.T) {
	ctx := context.Background()
	s := NewPostgresStore(dbtest.Open(t))
	passkeyOnly := seedBootstrapUser(t, s, "ana", 0, false)
	both := seedBootstrapUser(t, s, "joel", 42, false)
	seedBootstrapUser(t, s, "mallory", 0, false)
	ghost, _ := ulid.New()

	promoted, err := BootstrapAdmins(ctx, s, AdminAccounts{
		GitHubIDs: []int64{42},
		ULIDs:     []string{passkeyOnly, ghost, both},
	})
	if err != nil {
		t.Fatalf("BootstrapAdmins: %v", err)
	}
	if !slices.Equal(promoted, []string{"joel", "ana"}) {
		t.Fatalf("promoted = %v; want [joel ana]", promoted)
	}
	for h, want := range map[string]bool{"ana": true, "joel": true, "mallory": false} {
		if u, _ := s.ByHandle(ctx, h); u.IsAdmin != want {
			t.Errorf("%s admin = %v; want %v", h, u.IsAdmin, want)
		}
	}
}

func TestEnsureAdminByULID(t *testing.T) {
	ctx := context.Background()
	s := NewPostgresStore(dbtest.Open(t))
	anaID := seedBootstrapUser(t, s, "ana", 0, false)
	seedBootstrapUser(t, s, "mallory", 0, false)
	admins := AdminAccounts{ULIDs: []string{anaID}}

	ana, _ := s.ByHandle(ctx, "ana")
	next, err := EnsureAdmin(ctx, s, ana, admins)
	if err != nil || !next.IsAdmin {
		t.Fatalf("EnsureAdmin(ana) = %+v, %v; want promoted", next, err)
	}
	if stored, _ := s.ByHandle(ctx, "ana"); !stored.IsAdmin {
		t.Fatal("promotion not persisted")
	}
	mallory, _ := s.ByHandle(ctx, "mallory")
	if next, err := EnsureAdmin(ctx, s, mallory, admins); err != nil || next.IsAdmin {
		t.Fatalf("EnsureAdmin(mallory) = %+v, %v; want unchanged", next, err)
	}
}

func TestAdminAccountsLists(t *testing.T) {
	a := AdminAccounts{GitHubIDs: []int64{42}, ULIDs: []string{"01ARZ3NDEKTSV4RRFFQ69G5FAV"}}
	cases := []struct {
		name string
		u    *User
		want bool
	}{
		{"nil", nil, false},
		{"by github id", &User{ULID: "01BX5ZZKBKACTAV9WEVGEMMVRZ", GitHubID: 42}, true},
		{"by ulid", &User{ULID: "01ARZ3NDEKTSV4RRFFQ69G5FAV"}, true},
		{"neither", &User{ULID: "01BX5ZZKBKACTAV9WEVGEMMVRZ", GitHubID: 7}, false},
		{"no github account", &User{ULID: "01BX5ZZKBKACTAV9WEVGEMMVRZ"}, false},
	}
	for _, c := range cases {
		if got := a.Lists(c.u); got != c.want {
			t.Errorf("%s: Lists = %v; want %v", c.name, got, c.want)
		}
	}
	if (AdminAccounts{GitHubIDs: []int64{0}}).Lists(&User{ULID: "01BX5ZZKBKACTAV9WEVGEMMVRZ"}) {
		t.Error("a github:0 entry matched a user with no GitHub account")
	}
}
