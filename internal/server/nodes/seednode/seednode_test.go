// Package seednode exercises the seednode's core behavior: seeding runs
// when SeedDemo=true and is skipped when SeedDemo=false.
//
// Booting the full graft graph in a unit test is impractical (it needs a real
// TCP port, a configured GitHub OAuth, etc.) so we exercise seedIfEnabled —
// the production helper that the node's Run body delegates to — directly.
package seednode

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	gitservernode "github.com/alethi-dev/gitstack/internal/server/nodes/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// TestSeedNodeWithSeedDemoTrue verifies that when SeedDemo=true the seednode
// logic registers demo/acme-pay in the repo registry.
func TestSeedNodeWithSeedDemoTrue(t *testing.T) {
	onCore(t)
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	repoRoot := t.TempDir()

	cfg := config.Config{
		SeedDemo: true,
		RepoRoot: repoRoot,
	}

	if err := seedIfEnabled(ctx, cfg, sqlDB, gitservernode.Output{Lifecycle: local.New(repoRoot), ReviewWrites: local.New(repoRoot)}); err != nil {
		t.Fatalf("seedIfEnabled: %v", err)
	}

	rs := registry.NewPostgresStore(sqlDB)
	if _, ok := rs.Get(ctx, demoseed.Namespace, demoseed.Name); !ok {
		t.Errorf("SeedDemo=true: expected %s/%s registered after seed", demoseed.Namespace, demoseed.Name)
	}
}

// TestSeedNodeWithSeedDemoFalse verifies that when SeedDemo=false the seednode
// logic does NOT register demo/acme-pay — even when a usable DB and repo root
// are present. This catches a regression where the guard is accidentally removed.
func TestSeedNodeWithSeedDemoFalse(t *testing.T) {
	onCore(t)
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	repoRoot := t.TempDir()

	cfg := config.Config{
		SeedDemo: false,
		RepoRoot: repoRoot,
	}

	if err := seedIfEnabled(ctx, cfg, sqlDB, gitservernode.Output{Lifecycle: local.New(repoRoot), ReviewWrites: local.New(repoRoot)}); err != nil {
		t.Fatalf("seedIfEnabled: %v", err)
	}

	rs := registry.NewPostgresStore(sqlDB)
	if _, ok := rs.Get(ctx, demoseed.Namespace, demoseed.Name); ok {
		t.Errorf("SeedDemo=false: expected %s/%s NOT registered, but it was", demoseed.Namespace, demoseed.Name)
	}
}

// TestSeedNodeIdempotent verifies that running the seed logic twice leaves
// exactly one demo/acme-pay registry entry.
func TestSeedNodeIdempotent(t *testing.T) {
	onCore(t)
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	repoRoot := t.TempDir()

	cfg := config.Config{
		SeedDemo: true,
		RepoRoot: repoRoot,
	}

	for i := range 2 {
		if err := seedIfEnabled(ctx, cfg, sqlDB, gitservernode.Output{Lifecycle: local.New(repoRoot), ReviewWrites: local.New(repoRoot)}); err != nil {
			t.Fatalf("seedIfEnabled call %d: %v", i+1, err)
		}
	}

	rs := registry.NewPostgresStore(sqlDB)
	count := 0
	for _, r := range rs.List(ctx) {
		if r.Namespace == demoseed.Namespace && r.Name == demoseed.Name {
			count++
		}
	}
	if count != 1 {
		t.Errorf("expected exactly 1 %s/%s entry after two seeds, got %d", demoseed.Namespace, demoseed.Name, count)
	}
}
