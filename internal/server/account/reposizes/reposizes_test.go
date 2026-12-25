package reposizes

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func register(t *testing.T, reg *registry.PostgresStore, ns, name string) {
	t.Helper()
	if err := reg.Create(context.Background(), registry.Repo{
		ID:        repotest.ID(ns, name),
		Namespace: ns, Name: name, OwnerULID: "u", CreatedAt: "t",
		Visibility: registry.VisibilityPrivate, DefaultBranch: "main",
	}); err != nil {
		t.Fatal(err)
	}
}

func mustSize(t *testing.T, s *Store, ns, name string) (int64, bool) {
	t.Helper()
	n, ok, err := s.RepoSize(context.Background(), ns, name)
	if err != nil {
		t.Fatal(err)
	}
	return n, ok
}

// The latest report replaces the stored size, whatever its timestamp (a
// clock step back must not pin a stale size), and Forget drops it.
func TestRecordKeepsTheLatestReport(t *testing.T) {
	ctx := context.Background()
	s := New(dbtest.Open(t))
	t0 := time.Unix(1000, 0)

	if _, ok := mustSize(t, s, "alice", "demo"); ok {
		t.Fatal("unreported repo has a size")
	}
	if err := s.Record(ctx, "alice", "demo", 100, t0); err != nil {
		t.Fatal(err)
	}
	if err := s.Record(ctx, "alice", "demo", 50, t0.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, ok := mustSize(t, s, "alice", "demo"); !ok || n != 50 {
		t.Errorf("after a report stamped earlier: size = %d, %v; want 50", n, ok)
	}
	if err := s.Record(ctx, "alice", "demo", 70, t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, _ := mustSize(t, s, "alice", "demo"); n != 70 {
		t.Errorf("after a newer report: size = %d; want 70", n)
	}
	if err := s.Forget(ctx, "alice", "demo"); err != nil {
		t.Fatal(err)
	}
	if _, ok := mustSize(t, s, "alice", "demo"); ok {
		t.Error("forgotten repo still has a size")
	}
}

// A repo can be reported before the app registers it (an import measures
// first); the backfill lists only registered repos without a report.
func TestNamespaceSizesAndUnreported(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	s, reg := New(sqlDB), registry.NewPostgresStore(sqlDB)
	now := time.Now()
	if err := s.Record(ctx, "alice", "imported", 7, now); err != nil {
		t.Fatalf("report before registration: %v", err)
	}
	register(t, reg, "alice", "imported")
	register(t, reg, "alice", "old")
	register(t, reg, "bob", "x")
	if err := s.Record(ctx, "bob", "x", 3, now); err != nil {
		t.Fatal(err)
	}

	got, err := s.NamespaceSizes(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int64{"imported": 7}; !maps.Equal(got, want) {
		t.Errorf("NamespaceSizes(alice) = %v; want %v", got, want)
	}
	missing, err := s.Unreported(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Repo{{ID: repotest.ID("alice", "old"), Namespace: "alice", Name: "old"}}; !slices.Equal(missing, want) {
		t.Errorf("Unreported = %v; want %v", missing, want)
	}
}

// Rows follow the registry: a registry delete drops them.
func TestRowsFollowTheRegistry(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	s, reg := New(sqlDB), registry.NewPostgresStore(sqlDB)
	register(t, reg, "alice", "demo")
	if err := s.Record(ctx, "alice", "demo", 42, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := reg.Delete(ctx, "alice", "demo"); err != nil {
		t.Fatal(err)
	}
	if _, ok := mustSize(t, s, "alice", "demo"); ok {
		t.Error("deleted repo still has a size")
	}
}
