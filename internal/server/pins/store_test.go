package pins_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/pins"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// fixture opens a migrated database holding the named repos in the alice
// namespace and returns the pin store, the registry, and each repo's id.
func fixture(t *testing.T, names ...string) (*pins.Store, *registry.PostgresStore, map[string]string) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	reg := registry.NewPostgresStore(sqlDB)
	ids := map[string]string{}
	for _, name := range names {
		id, err := registry.NewID()
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.Create(context.Background(), registry.Repo{ID: id, Namespace: "alice", Name: name, OwnerULID: "01ALICE", CreatedAt: "2026-10-01T00:00:00Z", Visibility: registry.VisibilityPrivate}); err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
		ids[name] = id
	}
	return pins.NewStore(sqlDB), reg, ids
}

func TestSetKeepsOrderAndReplaces(t *testing.T) {
	ctx := context.Background()
	st, _, ids := fixture(t, "web", "api", "cli")
	if got, err := st.List(ctx, "alice"); err != nil || len(got) != 0 {
		t.Fatalf("List before any pins = %v, %v; want empty", got, err)
	}
	want := []string{ids["cli"], ids["web"], ids["api"]}
	if err := st.Set(ctx, "alice", want, time.Now()); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if got, _ := st.List(ctx, "alice"); !slices.Equal(got, want) {
		t.Fatalf("List = %v; want %v", got, want)
	}
	want = []string{ids["api"]}
	if err := st.Set(ctx, "alice", want, time.Now()); err != nil {
		t.Fatalf("Set again: %v", err)
	}
	if got, _ := st.List(ctx, "alice"); !slices.Equal(got, want) {
		t.Fatalf("List after replace = %v; want %v", got, want)
	}
	if got, _ := st.List(ctx, "bob"); len(got) != 0 {
		t.Fatalf("another namespace's pins = %v; want none", got)
	}
	if err := st.Set(ctx, "alice", nil, time.Now()); err != nil {
		t.Fatalf("Set empty: %v", err)
	}
	if got, _ := st.List(ctx, "alice"); len(got) != 0 {
		t.Fatalf("List after clearing = %v; want empty", got)
	}
}

func TestSetRefusesBadLists(t *testing.T) {
	ctx := context.Background()
	st, _, ids := fixture(t, "a", "b", "c", "d", "e", "f", "g")
	keep := []string{ids["a"]}
	if err := st.Set(ctx, "alice", keep, time.Now()); err != nil {
		t.Fatal(err)
	}
	seven := []string{ids["a"], ids["b"], ids["c"], ids["d"], ids["e"], ids["f"], ids["g"]}
	if err := st.Set(ctx, "alice", seven, time.Now()); !errors.Is(err, pins.ErrTooMany) {
		t.Errorf("Set 7 = %v; want ErrTooMany", err)
	}
	if err := st.Set(ctx, "alice", []string{ids["b"], ids["b"]}, time.Now()); !errors.Is(err, pins.ErrDuplicate) {
		t.Errorf("Set twice = %v; want ErrDuplicate", err)
	}
	if err := st.Set(ctx, "alice", []string{""}, time.Now()); !errors.Is(err, pins.ErrDuplicate) {
		t.Errorf("Set empty id = %v; want ErrDuplicate", err)
	}
	// An id naming no repo fails the foreign key and keeps the old list.
	if err := st.Set(ctx, "alice", []string{ids["b"], "01NOSUCHREPO"}, time.Now()); err == nil {
		t.Errorf("Set unknown repo = nil; want an error")
	}
	if got, _ := st.List(ctx, "alice"); !slices.Equal(got, keep) {
		t.Fatalf("List after refused writes = %v; want %v", got, keep)
	}
}

func TestDeletingARepoDropsItsPin(t *testing.T) {
	ctx := context.Background()
	st, reg, ids := fixture(t, "web", "api")
	if err := st.Set(ctx, "alice", []string{ids["web"], ids["api"]}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := reg.Delete(ctx, "alice", "web"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got, _ := st.List(ctx, "alice"); !slices.Equal(got, []string{ids["api"]}) {
		t.Fatalf("List after delete = %v; want only api", got)
	}
	// The same name created again is a new repo with a new id: unpinned.
	id, _ := registry.NewID()
	if err := reg.Create(ctx, registry.Repo{ID: id, Namespace: "alice", Name: "web", OwnerULID: "01ALICE", CreatedAt: "2026-10-02T00:00:00Z", Visibility: registry.VisibilityPrivate}); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.List(ctx, "alice"); !slices.Equal(got, []string{ids["api"]}) {
		t.Fatalf("List after recreate = %v; want only api", got)
	}
}
