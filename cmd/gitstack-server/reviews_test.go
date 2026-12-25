package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	hookcli "github.com/alethi-dev/gitstack/internal/server/hooks/cli"
	"github.com/alethi-dev/gitstack/internal/server/nodes/storagenode"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// TestMain doubles the test binary as gitstack-server's hook command: the
// receive stubs exec the binary that wrote them (stubs.InstallBareStubs)
// as "<binary> hook pre-receive" or "hook post-receive".
func TestMain(m *testing.M) {
	os.Unsetenv("GITSTACK_SERVER_BIN")
	if len(os.Args) >= 3 && os.Args[1] == "hook" {
		ctx := context.Background()
		os.Exit(hookcli.Run(ctx, hookcli.WithKind(os.Args[2])))
	}
	code := pgtest.Run(func(string) int { return dbtest.Run(m.Run) })
	if serverBin != "" {
		_ = os.RemoveAll(filepath.Dir(serverBin))
	}
	os.Exit(code)
}

// raise-counters over the registered repos, as the subcommand runs it: it
// raises past the app's own review numbers, and refuses a repo nobody
// registered.
func TestReviewsRepair(t *testing.T) {
	core := onCore(t)
	ctx := context.Background()
	root := t.TempDir()
	sqlDB := dbtest.Open(t)
	reg := registry.NewPostgresStore(sqlDB)
	if err := reg.Create(ctx, registry.Repo{ID: repotest.ID("acme", "web"), Namespace: "acme", Name: "web",
		OwnerULID: "01HV0000000000000000000OWN", CreatedAt: "2026-10-20T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := repotest.Create(root, "acme", "web"); err != nil {
		t.Fatal(err)
	}
	storeOnCore(t, core, repotest.Path(root, "acme", "web"))
	if _, err := sqlDB.Exec(`INSERT INTO gh_pull_requests (namespace, name, number, review_id) VALUES ('acme', 'web', 1, 'R40')`); err != nil {
		t.Fatal(err)
	}
	rdb, err := reviewdb.Open(ctx, pgtest.Fresh(t))
	if err != nil {
		t.Fatal(err)
	}
	defer rdb.Close()
	conn := reviewdb.Ready(rdb)
	defer store.UseChooser(conn.Choose)()
	defer store.UseRepoAdmin(conn)()

	var out bytes.Buffer
	if err := raiseCounters(ctx, sqlDB, root, []string{"acme/web"}, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "acme/web: counters raised to R40 and P0\n" {
		t.Errorf("raise-counters:\n%s", out.String())
	}
	if err := raiseCounters(ctx, sqlDB, root, []string{"acme/nope"}, &out); err == nil {
		t.Error("an unknown repo was accepted")
	}
}

// Under the storage core raise-counters reads each repo from the truth,
// under its lease, in a cache synced to Postgres and the bucket: a pin
// the truth holds raises the counter, the volume is never read or
// written, and the lease is free once it is done.
func TestReviewsRepairUnderTheCore(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir() // the volume: stays empty
	cfg := &config.Config{RepoRoot: root,
		Storage: config.StorageConfig{DatabaseURL: pgtest.Fresh(t),
			ObjStore: "file://" + t.TempDir(), Scratch: t.TempDir(), CacheBudgetBytes: 1 << 30}}
	core, done, err := storagenode.InstallForTool(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if err := repolock.Exists(context.Background(), repolock.Repo{ID: "01KNOREPO0000000000000000", Bare: "/nowhere.git"}); errors.Is(err, repolock.ErrNoBackend) {
		t.Fatal("the tool installed no storage core")
	}

	sqlDB := dbtest.Open(t)
	reg := registry.NewPostgresStore(sqlDB)
	repo := gitserver.RepoIDFor(repotest.ID("acme", "web"), "acme", "web")
	if err := reg.Create(ctx, registry.Repo{ID: repo.ID, Namespace: "acme", Name: "web",
		OwnerULID: "01HV0000000000000000000OWN", CreatedAt: "2026-11-08T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	// The repo exists in the truth only, with a patchset pin of R12 that
	// a write under the core put there.
	if err := local.New(root).CreateRepo(ctx, gitserver.CreateRepoRequest{Repo: repo, Seed: true}); err != nil {
		t.Fatal(err)
	}
	wl, err := repolock.Acquire(ctx, repolock.Repo{ID: repo.ID})
	if err != nil {
		t.Fatal(err)
	}
	wctx := wl.Context(ctx)
	main, err := gitcmd.Command(wctx, gitcmd.Options{GitDir: wl.Dir()}, "rev-parse", "refs/heads/main").Output()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := gitcmd.Command(wctx, gitcmd.Options{GitDir: wl.Dir()}, "update-ref",
		"refs/gitstack/reviews/R12/patchsets/1", strings.TrimSpace(string(main))).CombinedOutput(); err != nil {
		t.Fatalf("pin R12: %v\n%s", err, out)
	}
	if err := wl.End(ctx); err != nil {
		t.Fatal(err)
	}
	refs, err := refstore.Connect(ctx, cfg.Storage.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer refs.Close()
	if rows, _, err := refs.LiveRefs(ctx, repo.ID); err != nil || len(rows) < 2 {
		t.Fatalf("the pin is not in the truth: %v %v", rows, err)
	}

	rdb, err := reviewdb.Open(ctx, pgtest.Fresh(t))
	if err != nil {
		t.Fatal(err)
	}
	defer rdb.Close()
	conn := reviewdb.Ready(rdb)
	defer store.UseChooser(conn.Choose)()
	defer store.UseRepoAdmin(conn)()

	var out bytes.Buffer
	if err := raiseCounters(ctx, sqlDB, root, []string{"acme/web"}, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if out.String() != "acme/web: counters raised to R12 and P0\n" {
		t.Errorf("raise-counters under the core:\n%s", out.String())
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Errorf("the volume was written: %v", entries)
	}
	if row, err := refs.RepoRow(ctx, repo.ID); err != nil || row.LeaseLive {
		t.Errorf("the lease after the repair: %+v %v", row, err)
	}
	if _, err := os.Stat(filepath.Join(cfg.Storage.Scratch, "core", "cache", repo.ID+".git")); err != nil {
		t.Errorf("the repair did not run in the server's cache: %v", err)
	}
	_ = core
}
