package users

import (
	"context"
	"reflect"
	"slices"
	"sort"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
	"github.com/alethi-dev/gitstack/internal/tally"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// memoFixture is a memoized Postgres store holding alice, and a request
// context whose queries are counted.
func memoFixture(t *testing.T) (Store, User, context.Context, *tally.Totals) {
	t.Helper()
	inner := NewPostgresStore(dbtest.Open(t))
	uid, _ := ulid.New()
	alice := User{ULID: uid, Handle: "alice", DisplayName: "Alice", CreatedAt: "2026-11-01T00:00:00Z",
		GitHubInstallations: []int64{7}}
	if err := inner.Add(context.Background(), alice); err != nil {
		t.Fatal(err)
	}
	ctx, totals := tally.With(reqmemo.With(context.Background()))
	return Memoized(inner), alice, ctx, totals
}

func TestMemoizedReadsOnce(t *testing.T) {
	s, alice, ctx, totals := memoFixture(t)
	for range 3 {
		if u, ok := s.ByULID(ctx, alice.ULID); !ok || u.Handle != "alice" {
			t.Fatalf("ByULID = %+v, %v", u, ok)
		}
	}
	// Read by ULID, the user is memoized by handle too, in any case.
	if u, ok := s.ByHandle(ctx, "ALICE"); !ok || u.ULID != alice.ULID {
		t.Fatalf("ByHandle = %+v, %v", u, ok)
	}
	if n := totals.Count(tally.Postgres); n != 1 {
		t.Fatalf("queries = %d; want 1", n)
	}
	// A miss is memoized like a hit.
	for range 2 {
		if _, ok := s.ByHandle(ctx, "nobody"); ok {
			t.Fatal("ByHandle(nobody) found someone")
		}
	}
	if n := totals.Count(tally.Postgres); n != 2 {
		t.Fatalf("queries = %d; want 2 (one more for the miss)", n)
	}
}

func TestMemoizedWriteClears(t *testing.T) {
	s, alice, ctx, _ := memoFixture(t)
	u, _ := s.ByULID(ctx, alice.ULID)
	u.DisplayName = "Alice Renamed"
	if err := s.Update(ctx, *u); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ByULID(ctx, alice.ULID); got.DisplayName != "Alice Renamed" {
		t.Fatalf("after Update, ByULID display name = %q; want the new one", got.DisplayName)
	}
	if got, _ := s.ByHandle(ctx, "alice"); got.DisplayName != "Alice Renamed" {
		t.Fatalf("after Update, ByHandle display name = %q; want the new one", got.DisplayName)
	}
}

// What one caller changes on its user, the next caller does not see.
func TestMemoizedCopiesAreIsolated(t *testing.T) {
	s, alice, ctx, _ := memoFixture(t)
	first, _ := s.ByULID(ctx, alice.ULID)
	first.OrgMemberships = map[string]string{"acme": "owner"}
	first.GitHubInstallations[0] = 99
	first.IsAdmin = true
	second, _ := s.ByULID(ctx, alice.ULID)
	if second.OrgMemberships != nil || second.GitHubInstallations[0] != 7 || second.IsAdmin {
		t.Fatalf("second caller sees the first caller's changes: %+v", second)
	}
	second.OrgMemberships = map[string]string{"other": "member"}
	if third, _ := s.ByHandle(ctx, "alice"); third.OrgMemberships != nil {
		t.Fatalf("third caller sees the second caller's memberships: %v", third.OrgMemberships)
	}
}

func TestMemoizedWithoutAMemo(t *testing.T) {
	s, alice, _, _ := memoFixture(t)
	ctx, totals := tally.With(context.Background())
	s.ByULID(ctx, alice.ULID)
	s.ByULID(ctx, alice.ULID)
	if n := totals.Count(tally.Postgres); n != 2 {
		t.Fatalf("queries = %d; want 2 (no memo, no memoizing)", n)
	}
}

// cloneUser must deep-copy every field a caller could change through a
// copy. A new slice, map or pointer field on User fails here until
// cloneUser copies it and the list below names it.
func TestCloneUserCoversReferenceFields(t *testing.T) {
	copied := []string{"GitHubInstallations", "OrgMemberships"}
	var refs []string
	typ := reflect.TypeFor[User]()
	for i := range typ.NumField() {
		switch typ.Field(i).Type.Kind() {
		case reflect.Slice, reflect.Map, reflect.Pointer, reflect.Interface, reflect.Chan, reflect.Func:
			refs = append(refs, typ.Field(i).Name)
		}
	}
	sort.Strings(refs)
	if !slices.Equal(refs, copied) {
		t.Fatalf("User's reference fields = %v; cloneUser copies %v", refs, copied)
	}
}

// fakeStore answers ByULID and counts the reads; every write is a no-op.
// Methods it does not define panic through the nil embedded Store.
type fakeStore struct {
	Store
	reads int
}

func (f *fakeStore) ByULID(context.Context, string) (*User, bool) {
	f.reads++
	return &User{ULID: "u", Handle: "u"}, true
}
func (f *fakeStore) Add(context.Context, User) error                          { return nil }
func (f *fakeStore) Update(context.Context, User) error                       { return nil }
func (f *fakeStore) Delete(context.Context, string) error                     { return nil }
func (f *fakeStore) SetChangelogSeenAt(context.Context, string, string) error { return nil }
func (f *fakeStore) SetCommitIdentity(context.Context, string, string, string) error {
	return nil
}
func (f *fakeStore) SetGitHubPRQueue(context.Context, string, PRQueueMode) error {
	return nil
}
func (f *fakeStore) SetPostAsSelf(context.Context, string, bool) error             { return nil }
func (f *fakeStore) SetGitHubInstallations(context.Context, string, []int64) error { return nil }
func (f *fakeStore) SetGitHubAppTokens(context.Context, string, GitHubAppTokens) error {
	return nil
}
func (f *fakeStore) SetAccess(context.Context, string, AccessChange) (*User, error) {
	return nil, nil
}
func (f *fakeStore) SetGitHubAccount(context.Context, string, GitHubAccount) (bool, error) {
	return false, nil
}
func (f *fakeStore) LinkGitHub(context.Context, string, GitHubAccount) (bool, error) {
	return false, nil
}
func (f *fakeStore) SetGitHubEmails(context.Context, string, int64, string, []string) error {
	return nil
}
func (f *fakeStore) RefreshGitHub(context.Context, GitHubProfile) (*User, error)   { return nil, nil }
func (f *fakeStore) Create(context.Context, NewUser) (*User, error)                { return nil, nil }
func (f *fakeStore) SetOIDCEmails(context.Context, string, string, []string) error { return nil }
func (f *fakeStore) PruneOIDCEmails(context.Context, string) (int64, error)        { return 0, nil }
func (f *fakeStore) RewriteOIDCIssuer(context.Context, string, string, bool) (OIDCIssuerRewrite, error) {
	return OIDCIssuerRewrite{}, nil
}
func (f *fakeStore) AddIdentity(context.Context, Identity) error { return nil }
func (f *fakeStore) RemoveIdentity(context.Context, string, string, string, string, Works) error {
	return nil
}
func (f *fakeStore) TouchIdentity(context.Context, string, string, string) error { return nil }
func (f *fakeStore) SetIdentityCredential(context.Context, string, string, string, string, string) error {
	return nil
}
func (f *fakeStore) RenameIdentity(context.Context, string, string, string, string, string) error {
	return nil
}

// Every write method clears the memo, and every method of Store is either
// memoized, a write, or a read that passes through: a method added to
// Store fails here until it is sorted.
func TestMemoizedEveryWriteClears(t *testing.T) {
	writes := map[string]func(context.Context, Store) error{
		"Add":                func(ctx context.Context, s Store) error { return s.Add(ctx, User{}) },
		"Update":             func(ctx context.Context, s Store) error { return s.Update(ctx, User{}) },
		"Delete":             func(ctx context.Context, s Store) error { return s.Delete(ctx, "u") },
		"SetChangelogSeenAt": func(ctx context.Context, s Store) error { return s.SetChangelogSeenAt(ctx, "u", "t") },
		"SetGitHubPRQueue": func(ctx context.Context, s Store) error {
			return s.SetGitHubPRQueue(ctx, "u", PRQueueUntilApproved)
		},
		"SetCommitIdentity": func(ctx context.Context, s Store) error {
			return s.SetCommitIdentity(ctx, "u", "", "")
		},
		"SetPostAsSelf": func(ctx context.Context, s Store) error {
			return s.SetPostAsSelf(ctx, "u", true)
		},
		"SetGitHubInstallations": func(ctx context.Context, s Store) error {
			return s.SetGitHubInstallations(ctx, "u", nil)
		},
		"SetGitHubAppTokens": func(ctx context.Context, s Store) error {
			return s.SetGitHubAppTokens(ctx, "u", GitHubAppTokens{})
		},
		"SetAccess": func(ctx context.Context, s Store) error {
			_, err := s.SetAccess(ctx, "u", AccessChange{})
			return err
		},
		"RefreshGitHub": func(ctx context.Context, s Store) error {
			_, err := s.RefreshGitHub(ctx, GitHubProfile{})
			return err
		},
		"SetGitHubAccount": func(ctx context.Context, s Store) error {
			_, err := s.SetGitHubAccount(ctx, "u", GitHubAccount{})
			return err
		},
		"SetGitHubEmails": func(ctx context.Context, s Store) error {
			return s.SetGitHubEmails(ctx, "u", 1, "", nil)
		},
		"LinkGitHub": func(ctx context.Context, s Store) error {
			_, err := s.LinkGitHub(ctx, "u", GitHubAccount{})
			return err
		},
		"Create": func(ctx context.Context, s Store) error {
			_, err := s.Create(ctx, NewUser{})
			return err
		},
		"AddIdentity": func(ctx context.Context, s Store) error { return s.AddIdentity(ctx, Identity{}) },
		"RemoveIdentity": func(ctx context.Context, s Store) error {
			return s.RemoveIdentity(ctx, "u", MethodGitHub, "", "1", nil)
		},
		"TouchIdentity": func(ctx context.Context, s Store) error {
			return s.TouchIdentity(ctx, MethodGitHub, "", "1")
		},
		"SetIdentityCredential": func(ctx context.Context, s Store) error {
			return s.SetIdentityCredential(ctx, "u", MethodPasskey, "gitstack.example", "c", "{}")
		},
		"RenameIdentity": func(ctx context.Context, s Store) error {
			return s.RenameIdentity(ctx, "u", MethodPasskey, "gitstack.example", "c", "Laptop")
		},
		"SetOIDCEmails": func(ctx context.Context, s Store) error {
			return s.SetOIDCEmails(ctx, "u", "https://sso.example", []string{"u@sso.example"})
		},
		"PruneOIDCEmails": func(ctx context.Context, s Store) error {
			_, err := s.PruneOIDCEmails(ctx, "")
			return err
		},
		"RewriteOIDCIssuer": func(ctx context.Context, s Store) error {
			_, err := s.RewriteOIDCIssuer(ctx, "https://old.example", "https://sso.example", false)
			return err
		},
	}
	memoized := []string{"ByULID", "ByHandle"}
	passThrough := []string{"ByULIDs", "ByEmail", "ByGitHubID", "ByIdentity", "Identities", "All", "Emails", "EmailHeldByOthers"}
	var sorted []string
	sorted = append(append(sorted, memoized...), passThrough...)
	for name := range writes {
		sorted = append(sorted, name)
	}
	var methods []string
	typ := reflect.TypeFor[Store]()
	for i := range typ.NumMethod() {
		methods = append(methods, typ.Method(i).Name)
	}
	sort.Strings(sorted)
	if !slices.Equal(methods, sorted) {
		t.Fatalf("Store's methods = %v; the memo sorts %v", methods, sorted)
	}

	for name, write := range writes {
		f := &fakeStore{}
		s := Memoized(f)
		ctx := reqmemo.With(context.Background())
		s.ByULID(ctx, "u")
		if err := write(ctx, s); err != nil {
			t.Fatal(err)
		}
		s.ByULID(ctx, "u")
		if f.reads != 2 {
			t.Errorf("%s: reads = %d; want 2 (the write cleared the memo)", name, f.reads)
		}
	}
}
