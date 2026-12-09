package registry

import (
	"context"
	"reflect"
	"slices"
	"sort"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
	"github.com/alethi-dev/gitstack/internal/tally"
)

func TestMemoizedRepoReadsOnce(t *testing.T) {
	inner := newGrantsTestStore(t)
	if err := inner.SetGitHubLink(context.Background(), "olivia", "app", GitHubLink{Owner: "o", Repo: "app", RepoID: 42, InstallationID: 1}); err != nil {
		t.Fatal(err)
	}
	s := Memoized(inner)
	ctx, totals := tally.With(reqmemo.With(context.Background()))
	// Found by its GitHub id, the repo is memoized for Get too.
	if r, ok := s.ByGitHubRepoID(ctx, 42); !ok || r.Name != "app" {
		t.Fatalf("ByGitHubRepoID = %+v, %v", r, ok)
	}
	for range 3 {
		if r, ok := s.Get(ctx, "olivia", "app"); !ok || r.ID == "" {
			t.Fatalf("Get = %+v, %v", r, ok)
		}
	}
	for range 2 {
		if _, ok := s.Get(ctx, "olivia", "missing"); ok {
			t.Fatal("Get(missing) found a repo")
		}
	}
	// The repo with its grants (one query), then the miss's read.
	if n := totals.Count(tally.Postgres); n != 2 {
		t.Fatalf("queries = %d; want 2", n)
	}
}

func TestMemoizedRepoWriteClearsAndCopies(t *testing.T) {
	s := Memoized(newGrantsTestStore(t))
	ctx := reqmemo.With(context.Background())
	first, _ := s.Get(ctx, "olivia", "app")
	first.WriteCollabs = append(first.WriteCollabs, "intruder")
	first.Visibility = VisibilityPublic
	if second, _ := s.Get(ctx, "olivia", "app"); len(second.WriteCollabs) != 0 || second.Visibility == VisibilityPublic {
		t.Fatalf("second caller sees the first caller's changes: %+v", second)
	}
	if err := s.SetGrant(ctx, "olivia", "app", "A1", RoleWrite, "O1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, "olivia", "app"); !slices.Equal(got.WriteCollabs, []string{"A1"}) {
		t.Fatalf("after SetGrant, write collabs = %v; want [A1]", got.WriteCollabs)
	}
}

func TestMemoizedRepoWithoutAMemo(t *testing.T) {
	s := Memoized(newGrantsTestStore(t))
	ctx, totals := tally.With(context.Background())
	s.Get(ctx, "olivia", "app")
	s.Get(ctx, "olivia", "app")
	if n := totals.Count(tally.Postgres); n != 2 {
		t.Fatalf("queries = %d; want 2 (two repo reads, each with its grants)", n)
	}
}

func TestMemoizedOrgMembers(t *testing.T) {
	inner, ons := newOrgMemberTestStore(t)
	mustAddOrg(t, ons, "acme")
	if err := inner.Upsert(context.Background(), OrgMember{OrgHandle: "acme", UserULID: "alice", Role: OrgRoleOwner}); err != nil {
		t.Fatal(err)
	}
	s := MemoizedOrgMembers(inner)
	ctx, totals := tally.With(reqmemo.With(context.Background()))
	m := s.MembershipsFor(ctx, "alice")
	m["acme"] = OrgRoleMember // a caller's change stays its own
	m["other"] = OrgRoleOwner
	if got := s.MembershipsFor(ctx, "alice"); len(got) != 1 || got["acme"] != OrgRoleOwner {
		t.Fatalf("second MembershipsFor = %v; want acme owner only", got)
	}
	list := s.ListByOrg(ctx, "acme")
	list[0].Role = OrgRoleMember
	if got := s.ListByOrg(ctx, "acme"); len(got) != 1 || got[0].Role != OrgRoleOwner {
		t.Fatalf("second ListByOrg = %+v; want alice as owner", got)
	}
	if n := totals.Count(tally.Postgres); n != 2 {
		t.Fatalf("queries = %d; want 2", n)
	}
	if _, err := s.Insert(ctx, OrgMember{OrgHandle: "acme", UserULID: "bob", Role: OrgRoleMember}); err != nil {
		t.Fatal(err)
	}
	if got := s.ListByOrg(ctx, "acme"); len(got) != 2 {
		t.Fatalf("after Insert, ListByOrg = %+v; want 2 members", got)
	}
}

// cloneRepo must deep-copy every field a caller could change through a
// copy; a new reference field on Repo (or GitHubLink) fails here until it
// does.
func TestCloneRepoCoversReferenceFields(t *testing.T) {
	refs := func(typ reflect.Type) []string {
		var out []string
		for i := range typ.NumField() {
			switch typ.Field(i).Type.Kind() {
			case reflect.Slice, reflect.Map, reflect.Pointer, reflect.Interface, reflect.Chan, reflect.Func:
				out = append(out, typ.Field(i).Name)
			}
		}
		sort.Strings(out)
		return out
	}
	if got, want := refs(reflect.TypeFor[Repo]()), []string{"OwnerCollabs", "ReadCollabs", "WriteCollabs"}; !slices.Equal(got, want) {
		t.Fatalf("Repo's reference fields = %v; cloneRepo copies %v", got, want)
	}
	if got := refs(reflect.TypeFor[GitHubLink]()); len(got) != 0 {
		t.Fatalf("GitHubLink has reference fields %v; cloneRepo copies none", got)
	}
}

// methodsOf is the method names of interface type T, sorted.
func methodsOf[T any]() []string {
	var out []string
	typ := reflect.TypeFor[T]()
	for i := range typ.NumMethod() {
		out = append(out, typ.Method(i).Name)
	}
	sort.Strings(out)
	return out
}

func sortedNames(groups ...[]string) []string {
	var out []string
	for _, g := range groups {
		out = append(out, g...)
	}
	sort.Strings(out)
	return out
}

// Every method of Store and OrgMemberStore is memoized, a write the
// decorator clears on, or a read that passes through: a method added to
// either fails here until it is sorted (and, if it writes, cleared on).
func TestMemoizedDecoratorsSortEveryMethod(t *testing.T) {
	repoMethods := sortedNames(
		[]string{"Get", "ByGitHubRepoID", "ByID"},
		[]string{"Create", "SetVisibility", "SetGitHubLink", "SetGitHubMirrorStatus", "SetGitHubStats",
			"SetGitHubMirrorRefStatus", "DeleteGitHubMirrorRefStatus", "Delete", "SetGrant", "RemoveGrant",
			"SetTagline", "SetIcon", "Rename", "SetArchived", "ReleaseTakenOver"},
		[]string{"List", "ListChecked", "ListByNamespace", "ListGitHubMirrorRefStatus", "Icon", "Redirect", "TakenOver", "ByIDs"},
	)
	if got := methodsOf[Store](); !slices.Equal(got, repoMethods) {
		t.Fatalf("Store's methods = %v; the memo sorts %v", got, repoMethods)
	}
	memberMethods := sortedNames(
		[]string{"MembershipsFor", "ListByOrg"},
		[]string{"Upsert", "SeedOwner", "Insert", "SetRoleGuarded", "RemoveGuarded", "Remove", "RemoveGitHubSourced"},
		[]string{"Get", "RemovalOnRecord", "OrgHandlesFor", "CountByOrg", "CountOwners", "GitHubSourced", "ListByOrgChecked"},
	)
	if got := methodsOf[OrgMemberStore](); !slices.Equal(got, memberMethods) {
		t.Fatalf("OrgMemberStore's methods = %v; the memo sorts %v", got, memberMethods)
	}
}

// fakeRepos answers Get and counts the reads; every write is a no-op.
type fakeRepos struct {
	Store
	reads int
}

func (f *fakeRepos) Get(context.Context, string, string) (*Repo, bool) {
	f.reads++
	return &Repo{Namespace: "o", Name: "r"}, true
}
func (f *fakeRepos) Create(context.Context, Repo) error                              { return nil }
func (f *fakeRepos) SetVisibility(context.Context, string, string, Visibility) error { return nil }
func (f *fakeRepos) SetGitHubLink(context.Context, string, string, GitHubLink) error { return nil }
func (f *fakeRepos) SetGitHubMirrorStatus(context.Context, string, string, string, string, string, string) error {
	return nil
}
func (f *fakeRepos) SetGitHubStats(context.Context, string, string, int, bool, string) error {
	return nil
}
func (f *fakeRepos) SetGitHubMirrorRefStatus(context.Context, string, string, string, string, string, string) error {
	return nil
}
func (f *fakeRepos) DeleteGitHubMirrorRefStatus(context.Context, string, string, string) error {
	return nil
}
func (f *fakeRepos) Delete(context.Context, string, string) error { return nil }
func (f *fakeRepos) SetGrant(context.Context, string, string, string, Role, string) error {
	return nil
}
func (f *fakeRepos) RemoveGrant(context.Context, string, string, string) (bool, error) {
	return false, nil
}

// fakeMembers answers MembershipsFor and counts the reads.
type fakeMembers struct {
	OrgMemberStore
	reads int
}

func (f *fakeMembers) MembershipsFor(context.Context, string) map[string]string {
	f.reads++
	return map[string]string{"acme": OrgRoleMember}
}
func (f *fakeMembers) Upsert(context.Context, OrgMember) error                 { return nil }
func (f *fakeMembers) SeedOwner(context.Context, string, string, string) error { return nil }
func (f *fakeMembers) Insert(context.Context, OrgMember) (bool, error)         { return true, nil }
func (f *fakeMembers) Remove(context.Context, string, string) error            { return nil }
func (f *fakeMembers) RemoveGuarded(context.Context, string, string, bool) (bool, error) {
	return true, nil
}
func (f *fakeMembers) SetRoleGuarded(context.Context, string, string, string, bool) (bool, error) {
	return true, nil
}

func TestMemoizedEveryWriteClears(t *testing.T) {
	repoWrites := map[string]func(context.Context, Store) error{
		"Create":        func(ctx context.Context, s Store) error { return s.Create(ctx, Repo{}) },
		"SetVisibility": func(ctx context.Context, s Store) error { return s.SetVisibility(ctx, "o", "r", VisibilityPublic) },
		"SetGitHubLink": func(ctx context.Context, s Store) error { return s.SetGitHubLink(ctx, "o", "r", GitHubLink{}) },
		"SetGitHubMirrorStatus": func(ctx context.Context, s Store) error {
			return s.SetGitHubMirrorStatus(ctx, "o", "r", "", "", "", "")
		},
		"SetGitHubStats": func(ctx context.Context, s Store) error { return s.SetGitHubStats(ctx, "o", "r", 1, true, "") },
		"SetGitHubMirrorRefStatus": func(ctx context.Context, s Store) error {
			return s.SetGitHubMirrorRefStatus(ctx, "o", "r", "", "", "", "")
		},
		"DeleteGitHubMirrorRefStatus": func(ctx context.Context, s Store) error {
			return s.DeleteGitHubMirrorRefStatus(ctx, "o", "r", "")
		},
		"Delete":   func(ctx context.Context, s Store) error { return s.Delete(ctx, "o", "r") },
		"SetGrant": func(ctx context.Context, s Store) error { return s.SetGrant(ctx, "o", "r", "u", RoleRead, "o") },
		"RemoveGrant": func(ctx context.Context, s Store) error {
			_, err := s.RemoveGrant(ctx, "o", "r", "u")
			return err
		},
	}
	for name, write := range repoWrites {
		f := &fakeRepos{}
		s := Memoized(f)
		ctx := reqmemo.With(context.Background())
		s.Get(ctx, "o", "r")
		if err := write(ctx, s); err != nil {
			t.Fatal(err)
		}
		s.Get(ctx, "o", "r")
		if f.reads != 2 {
			t.Errorf("%s: reads = %d; want 2 (the write cleared the memo)", name, f.reads)
		}
	}

	memberWrites := map[string]func(context.Context, OrgMemberStore) error{
		"Upsert":    func(ctx context.Context, s OrgMemberStore) error { return s.Upsert(ctx, OrgMember{}) },
		"SeedOwner": func(ctx context.Context, s OrgMemberStore) error { return s.SeedOwner(ctx, "acme", "u", "") },
		"Insert": func(ctx context.Context, s OrgMemberStore) error {
			_, err := s.Insert(ctx, OrgMember{})
			return err
		},
		"SetRoleGuarded": func(ctx context.Context, s OrgMemberStore) error {
			_, err := s.SetRoleGuarded(ctx, "acme", "u", OrgRoleAdmin, true)
			return err
		},
		"RemoveGuarded": func(ctx context.Context, s OrgMemberStore) error {
			_, err := s.RemoveGuarded(ctx, "acme", "u", true)
			return err
		},
		"Remove": func(ctx context.Context, s OrgMemberStore) error { return s.Remove(ctx, "acme", "u") },
	}
	for name, write := range memberWrites {
		f := &fakeMembers{}
		s := MemoizedOrgMembers(f)
		ctx := reqmemo.With(context.Background())
		s.MembershipsFor(ctx, "u")
		if err := write(ctx, s); err != nil {
			t.Fatal(err)
		}
		s.MembershipsFor(ctx, "u")
		if f.reads != 2 {
			t.Errorf("%s: reads = %d; want 2 (the write cleared the memo)", name, f.reads)
		}
	}
}
