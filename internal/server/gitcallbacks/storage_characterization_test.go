package gitcallbacks

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/account/reposizes"
	"github.com/alethi-dev/gitstack/internal/server/account/storage"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/diskusage"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// diskMeasurer measures the repos laid out under a root, as the git side
// does.
type diskMeasurer string

func (root diskMeasurer) RepoDiskBytes(_ context.Context, ns, name string) int64 {
	return diskusage.RepoBytes(repotest.Path(string(root), ns, name))
}

// pushGateFixture is the push hook's plan gate over a real registry, plan
// store and repo root: alice's namespace holds one repo, demo, inflated to
// demoBytes of apparent size.
type pushGateFixture struct {
	cb    *Callbacks
	root  string
	reg   registry.Store
	sizes *reposizes.Store
	db    *sql.DB
}

func newPushGateFixture(t *testing.T, demoBytes int64) pushGateFixture {
	t.Helper()
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	if err := us.Add(ctx, users.User{ULID: "01J000000000000000000000A1", Handle: "alice", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	reg := registry.NewPostgresStore(sqlDB)
	root := t.TempDir()
	if err := repotest.CreateWithOptions(root, "alice", "demo", repo.CreateOptions{Seed: true}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Create(ctx, registry.Repo{
		ID:        repotest.ID("alice", "demo"),
		Namespace: "alice", Name: "demo", OwnerULID: "01J000000000000000000000A1",
		CreatedAt: "t", Visibility: registry.VisibilityPrivate, DefaultBranch: "main",
	}); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(repotest.Path(root, "alice", "demo"), "gitstack-storage-fixture.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(demoBytes); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	ps := plans.New(sqlDB)
	if err := ps.Set(ctx, "alice", plans.TierFree); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{RepoRoot: root, PublicURL: "https://gitstack.example"}
	cfg.Plans.Enforce = true
	cb := New(cfg, Deps{Repos: reg, Users: us, Resolver: billing.NewResolver(billing.NewStore(sqlDB), false), Measure: diskMeasurer(root)})
	return pushGateFixture{cb: cb, root: root, reg: reg, sizes: reposizes.New(sqlDB), db: sqlDB}
}

// The push hook's freeze refusal quotes the pool usage a fresh walk gives,
// with its machine tag and wording intact.
func TestStorageCharacterization_PushHookRefusalExact(t *testing.T) {
	fx := newPushGateFixture(t, 3<<30)
	used := diskusage.RepoBytes(repotest.Path(fx.root, "alice", "demo"))
	pool := plans.For(plans.TierFree).MaxStorageBytes

	v, err := fx.cb.AuthorizePush(context.Background(), gitserver.PushAuthorization{Repo: repotest.RepoID("alice", "demo")})
	if err != nil {
		t.Fatal(err)
	}
	want := "gs-plan-readonly: this namespace is over its plan storage quota and is read-only.\n" +
		"Storage used: " + billing.FormatBytes(used) + " of " + billing.FormatBytes(pool) +
		" (" + billing.FormatBytes(used-pool) + " over).\n" +
		"email dev@alethi.dev to raise the limit, or export or delete repos to get under it\n"
	if v.Allow || v.Code != "plan_readonly" || v.Message != want {
		t.Errorf("verdict = %+v; want plan_readonly refusal\n%q", v, want)
	}
}

// Under the pool the hook allows, and a namespace whose repos cannot be
// listed is let through (fail open).
func TestStorageCharacterization_PushHookAllowsAndFailsOpen(t *testing.T) {
	fx := newPushGateFixture(t, 100<<20)
	req := gitserver.PushAuthorization{Repo: repotest.RepoID("alice", "demo")}
	if v, err := fx.cb.AuthorizePush(context.Background(), req); err != nil || !v.Allow {
		t.Errorf("under the pool: verdict = %+v err = %v; want allow", v, err)
	}

	over := newPushGateFixture(t, 3<<30)
	over.cb.d.Repos = brokenList{over.reg}
	if v, err := over.cb.AuthorizePush(context.Background(), req); err != nil || !v.Allow {
		t.Errorf("registry failure: verdict = %+v err = %v; want allow (fail open)", v, err)
	}
}

type brokenList struct{ registry.Store }

func (brokenList) ListByNamespace(context.Context, string) ([]registry.Repo, error) {
	return nil, os.ErrPermission
}

// With reported sizes wired, the hook's freeze reads the report the git
// side published, gives the same refusal, and a removal report unfreezes.
func TestPushHookReadsReportedSizes(t *testing.T) {
	ctx := context.Background()
	fx := newPushGateFixture(t, 3<<30)
	fx.cb.d.Sizes = fx.sizes
	id := repotest.RepoID("alice", "demo")
	used := diskusage.RepoBytes(repotest.Path(fx.root, "alice", "demo"))
	if err := fx.cb.Publish(ctx, gitserver.RepoSize{EventHeader: gitserver.EventHeader{Repo: id, At: time.Now()}, Bytes: used}); err != nil {
		t.Fatal(err)
	}
	if n, ok, _ := fx.sizes.RepoSize(ctx, "alice", "demo"); !ok || n != used {
		t.Fatalf("recorded %d, %v; want %d", n, ok, used)
	}
	// The disk no longer matters once the repo is reported.
	if err := os.Remove(filepath.Join(repotest.Path(fx.root, "alice", "demo"), "gitstack-storage-fixture.bin")); err != nil {
		t.Fatal(err)
	}
	pool := plans.For(plans.TierFree).MaxStorageBytes
	want := "gs-plan-readonly: this namespace is over its plan storage quota and is read-only.\n" +
		"Storage used: " + billing.FormatBytes(used) + " of " + billing.FormatBytes(pool) +
		" (" + billing.FormatBytes(used-pool) + " over).\n" +
		"email dev@alethi.dev to raise the limit, or export or delete repos to get under it\n"
	v, err := fx.cb.AuthorizePush(ctx, gitserver.PushAuthorization{Repo: id})
	if err != nil || v.Allow || v.Message != want {
		t.Fatalf("verdict = %+v, %v; want\n%q", v, err, want)
	}

	if err := fx.cb.Publish(ctx, gitserver.RepoSize{EventHeader: gitserver.EventHeader{Repo: id, At: time.Now()}, Deleted: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := fx.sizes.RepoSize(ctx, "alice", "demo"); ok {
		t.Fatal("a removal report left the size behind")
	}
	// Unreported again: the hook measures the (now small) repo on disk.
	fx.cb.storageCache = storage.NewCache()
	if v, err := fx.cb.AuthorizePush(ctx, gitserver.PushAuthorization{Repo: id}); err != nil || !v.Allow {
		t.Errorf("after removal: verdict = %+v, %v; want allow", v, err)
	}
}
