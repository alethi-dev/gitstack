// Package reviewdbtest wires a test package's review data the way the
// server's review data node wires the server's
// (docs/design/2026-10-20-review-data-in-postgres.md): every review test
// runs against Postgres.
//
// A package whose tests touch review data calls Main (or Run) from its
// TestMain. The package gets a Postgres database of its own (pgtest), the
// review tables are migrated in it, and a Chooser and a RepoAdmin on that
// database are installed for the whole run: the Chooser serves all of a
// repo's review data (records, op logs, descriptions, counters, land
// journals, CI requests) from Postgres for every handle opened with its
// repo's ID (see split.go). Run also fails the package when an operation
// opens a second handle while it holds one, or takes the repo lock while
// it holds one (see nesting.go). Postgres must be up: `mage db up` locally,
// the postgres service in CI.
package reviewdbtest

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/pgtrace"
)

// Main runs m with the package's review data on Postgres and exits.
func Main(m *testing.M) {
	os.Exit(Run(m.Run))
}

// Run calls run with the package's review data on Postgres (see the
// package comment) and returns its exit code; 1, with the reason on
// stderr, when the database cannot be made or migrated. For a TestMain
// that does more around m.Run.
func Run(run func() int) int {
	return pgtest.Run(func(url string) int {
		ctx := context.Background()
		db, err := open(ctx, url)
		if err != nil {
			fmt.Fprintf(os.Stderr, "reviewdbtest: open the review database: %v\n", err)
			return 1
		}
		defer db.Close()
		leaks.reset()
		chooser := pgChooser(db)
		installed.Store(&chooser)
		release := store.UseChooser(chooser)
		defer release()
		defer store.UseRepoAdmin(reviewdb.ReadyKeyed(db, rowKey))()
		defer store.WatchHandles(nestingWatch)()
		defer repolock.OnAcquire(lockOrderCheck)()
		code := run()
		if leaks.report() && code == 0 {
			return 1
		}
		return code
	})
}

// open is reviewdb.Open with the query tracer CountQueries reads
// installed on the pool.
func open(ctx context.Context, url string) (*reviewdb.DB, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.Tracer = queryTracer{pg: pgtrace.Tracer{Pool: "reviews"}}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	db := reviewdb.New(pool)
	if err := db.Migrate(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	testPool.Store(pool)
	return db, nil
}

// installed is the package's Chooser, for Chooser.
var installed atomic.Pointer[store.Chooser]

// Chooser is the Chooser Run installed for the package, for a test that
// installs one of its own around it (to see what is asked) and serves
// through it.
func Chooser(t testing.TB) store.Chooser {
	t.Helper()
	c := installed.Load()
	if c == nil {
		t.Fatal("reviewdbtest: Chooser outside a package that runs reviewdbtest.Main")
		return nil
	}
	return *c
}

// testPool is the package's pool on its review database, for PlantRecord.
var testPool atomic.Pointer[pgxpool.Pool]

// PlantRecord stores body, a JSON object, as reviewID's record in the repo
// at bare (named for its id, as storetest.Repo names it) as it is, without
// the checks a save makes: a record written before a check it fails
// existed, for the tests of the review audit and prune. It bumps the
// repo's records version as a save does and takes it as the row's version;
// a repo row it makes is marked cut over, as a write's is.
func PlantRecord(t testing.TB, bare, reviewID string, body []byte) {
	t.Helper()
	pool := testPool.Load()
	if pool == nil {
		t.Fatal("reviewdbtest: PlantRecord outside a package that runs reviewdbtest.Main")
	}
	key, err := rowKey(storetest.Repo(t, bare))
	if err != nil {
		t.Fatal(err)
	}
	num, err := strconv.Atoi(strings.TrimPrefix(reviewID, "R"))
	if err != nil || !strings.HasPrefix(reviewID, "R") {
		t.Fatalf("reviewdbtest: PlantRecord: %q is not a review id", reviewID)
	}
	ctx := context.Background()
	var v int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO review_repos (repo_id, cut_over, cut_over_at, records_version) VALUES ($1, true, now(), 1)
		 ON CONFLICT (repo_id) DO UPDATE SET records_version = review_repos.records_version + 1
		 RETURNING records_version`, key).Scan(&v); err != nil {
		t.Fatalf("reviewdbtest: PlantRecord: %v", err)
	}
	if _, err := pool.Exec(ctx, reviewdb.PlantRecordStatement, key, num, v, string(body)); err != nil {
		t.Fatalf("reviewdbtest: PlantRecord: %v", err)
	}
}

// keyByID is set while a KeyByID test runs.
var keyByID atomic.Bool

// KeyByID keys every repo's review data rows by its id alone for the rest
// of t, as the server keys them, instead of by its id and bare path. It is
// for the tests of the cloud storage core, whose repos' review data is
// written in one folder and read in another (the volume, where a fixture
// seeds it, and the repo's cache, where the core's reads and writes run)
// and must be one repo's. Their repos must have fresh ids: most tests
// derive an id from the repo's name (repotest.ID) and reuse it across
// tests, which the default key keeps apart. It must not run in parallel
// with other tests of the package.
func KeyByID(t testing.TB) {
	t.Helper()
	keyByID.Store(true)
	t.Cleanup(func() { keyByID.Store(false) })
}

// saveFault is FailSaves's f; nil saves every record.
var saveFault atomic.Pointer[func(r *store.Review) error]

// FailSaves makes every record save inside a Postgres unit of work fail
// with what f returns for the record (nil lets that save through) for the
// rest of t, after the unit's transaction began: what a database failure
// part way through a unit looks like, for a test that the unit's earlier
// writes roll back with it. It must not run in parallel with other tests
// of the package.
func FailSaves(t testing.TB, f func(r *store.Review) error) {
	t.Helper()
	saveFault.Store(&f)
	t.Cleanup(func() { saveFault.Store(nil) })
}
