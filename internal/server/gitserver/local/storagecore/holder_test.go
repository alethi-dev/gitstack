package storagecore_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver/local/storagecore"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/oklog/ulid/v2"
)

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// The holder is the data dir's id and the deployment: a crashed process
// restarted in the same deploy gets the same holder, a new deploy's
// process another.
func TestProcessHolderPerDeployment(t *testing.T) {
	a := storagecore.ProcessHolder("host-1a2b", envOf(map[string]string{storagecore.DeploymentEnv: "dep-1"}))
	again := storagecore.ProcessHolder("host-1a2b", envOf(map[string]string{storagecore.DeploymentEnv: "dep-1"}))
	next := storagecore.ProcessHolder("host-1a2b", envOf(map[string]string{storagecore.DeploymentEnv: "dep-2"}))
	if a != again {
		t.Errorf("the same deploy gave %q then %q", a, again)
	}
	if a == next {
		t.Errorf("two deploys share the holder %q", a)
	}
	if !strings.HasPrefix(a, "host-1a2b-") {
		t.Errorf("holder %q does not start with the data dir's id", a)
	}
	// The replicas of one deploy share its id and differ in their replica
	// id; each restarted replica keeps its own.
	r1 := storagecore.ProcessHolder("host-1a2b", envOf(map[string]string{storagecore.DeploymentEnv: "dep-1", storagecore.ReplicaEnv: "r-1"}))
	r2 := storagecore.ProcessHolder("host-1a2b", envOf(map[string]string{storagecore.DeploymentEnv: "dep-1", storagecore.ReplicaEnv: "r-2"}))
	if r1 == r2 || r1 == a || r1 != storagecore.ProcessHolder("host-1a2b", envOf(map[string]string{storagecore.DeploymentEnv: "dep-1", storagecore.ReplicaEnv: "r-1"})) {
		t.Errorf("replica holders %q, %q (deploy alone %q): want distinct, stable", r1, r2, a)
	}
	// Off Railway: the boot id (or this process's id), stable within the
	// process.
	off := storagecore.ProcessHolder("host-1a2b", envOf(nil))
	if off == "host-1a2b-" || off != storagecore.ProcessHolder("host-1a2b", envOf(nil)) {
		t.Errorf("holder off Railway = %q, not stable or empty", off)
	}
	// A deployment id is kept to letters, digits and dashes.
	if got := storagecore.ProcessHolder("b", envOf(map[string]string{storagecore.DeploymentEnv: " a'b;c\n"})); got != "b-dabc" {
		t.Errorf("holder = %q, want b-dabc", got)
	}
}

// A new deploy's process frees only its own holder's leases at start, so
// the draining process's lease, and with it the writes it has in flight,
// stays live.
func TestNewDeployLeavesTheDrainingLease(t *testing.T) {
	ctx := context.Background()
	refs, err := openRefs(ctx, pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	repo := ulid.Make().String()
	if err := refs.CreateRepo(ctx, repo, "main"); err != nil {
		t.Fatal(err)
	}
	base := "host-" + ulid.Make().String()
	old := storagecore.ProcessHolder(base, envOf(map[string]string{storagecore.DeploymentEnv: "old"}))
	l, err := refs.AcquireLease(ctx, repo, old, refstore.DefaultLeaseTTL)
	if err != nil {
		t.Fatal(err)
	}
	newHarnessWith(t, storagecore.ProcessHolder(base, envOf(map[string]string{storagecore.DeploymentEnv: "new"})))
	if live, err := refs.LeaseLive(ctx, l); err != nil || !live {
		t.Fatalf("the draining process's lease after the new one's Install: live %v, %v; want live", live, err)
	}
	// A restart of the old deploy's process frees it.
	if n, err := refs.ReleaseHolderLeases(ctx, storagecore.ProcessHolder(base, envOf(map[string]string{storagecore.DeploymentEnv: "old"}))); err != nil || n != 1 {
		t.Fatalf("restart of the old deploy freed %d leases, %v; want 1", n, err)
	}
}

// A data dir's holder id is made once and read back after: a restarted
// server is the same holder.
func TestHolderIDStays(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "core")
	id, err := storagecore.HolderID(dir)
	if err != nil || id == "" {
		t.Fatalf("holder id: %q %v", id, err)
	}
	if again, err := storagecore.HolderID(dir); err != nil || again != id {
		t.Fatalf("the id changed between calls: %q, %q (%v)", id, again, err)
	}
}
