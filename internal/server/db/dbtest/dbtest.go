// Package dbtest gives each test a migrated app database of its own, on
// Postgres (docs/design/2026-10-30-app-tables-to-postgres.md, Tests).
//
// A package whose tests open one calls Main (or Run) from its TestMain.
// Run migrates a template database once for the package, on the server
// GITSTACK_TEST_DATABASE_URL names (the `mage db up` container by
// default); each Open is a copy of it (CREATE DATABASE ... TEMPLATE),
// dropped when the test ends. Postgres must be up: `mage db up` locally,
// the postgres service in CI.
package dbtest

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
)

// maxConns caps each test pool: a package's tests open many databases at
// once, and the server has a hundred connections for all of them.
const maxConns = 3

// template is the package's migrated template database's name, set while
// Run runs the tests.
var template atomic.Pointer[string]

// Main runs m with the package's app database and exits.
func Main(m *testing.M) {
	os.Exit(Run(m.Run))
}

// Run makes the package's template app database, calls run, drops the
// template and returns run's exit code (1, with the reason on stderr, when
// the template cannot be made). It is Main for a TestMain that does more
// around the tests; a package whose tests also touch review data runs it
// inside reviewdbtest.Run:
//
//	func TestMain(m *testing.M) {
//		os.Exit(reviewdbtest.Run(func() int { return dbtest.Run(m.Run) }))
//	}
func Run(run func() int) int {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	tmplURL, drop, err := pgtest.Create(ctx, "")
	if err != nil {
		cancel()
		fmt.Fprintf(os.Stderr, "dbtest: %v\n", err)
		return 1
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := drop(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "dbtest: %v\n", err)
		}
	}()
	// Migrate, then close every connection: Postgres copies a template
	// only while nobody is connected to it.
	sqlDB, err := db.Open(ctx, tmplURL, db.Options{MaxConns: 2})
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "dbtest: migrate the template app database: %v\n", err)
		return 1
	}
	if err := sqlDB.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "dbtest: close the template app database: %v\n", err)
		return 1
	}
	name := dbName(tmplURL)
	template.Store(&name)
	defer template.Store(nil)
	return run()
}

// Open returns a pool on a fresh, fully migrated app database: the write
// pool, as the server's stores get it. The database and the pool go when
// t ends.
func Open(t testing.TB) *sql.DB {
	t.Helper()
	sqlDB, _ := open(t)
	return sqlDB
}

// OpenURL is Open that also returns the database's URL, for a test that
// opens connections of its own beside the pool (another process's write,
// a listener).
func OpenURL(t testing.TB) (*sql.DB, string) {
	t.Helper()
	return open(t)
}

// open makes a copy of the template and opens the write pool on it.
func open(t testing.TB) (*sql.DB, string) {
	t.Helper()
	tmpl := template.Load()
	if tmpl == nil {
		t.Fatal("dbtest: no app database; call dbtest.Main(m) (or dbtest.Run) from the package's TestMain")
		return nil, ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	dbURL, drop, err := pgtest.Create(ctx, *tmpl)
	if err != nil {
		t.Fatalf("dbtest.Open: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := drop(ctx); err != nil {
			t.Errorf("dbtest: %v", err)
		}
	})
	sqlDB, err := db.Connect(dbURL, db.Options{MaxConns: maxConns})
	if err != nil {
		t.Fatalf("dbtest.Open: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	remember(t, sqlDB, dbURL)
	return sqlDB, dbURL
}

// urls is each open pool Open or OpenRW returned's database URL, for URL.
var urls = struct {
	sync.Mutex
	m map[*sql.DB]string
}{m: map[*sql.DB]string{}}

// remember records sqlDB's database URL until t ends.
func remember(t testing.TB, sqlDB *sql.DB, dbURL string) {
	urls.Lock()
	urls.m[sqlDB] = dbURL
	urls.Unlock()
	t.Cleanup(func() {
		urls.Lock()
		delete(urls.m, sqlDB)
		urls.Unlock()
	})
}

// URL is the URL of the database sqlDB, a pool Open or OpenRW returned.
func URL(t testing.TB, sqlDB *sql.DB) string {
	t.Helper()
	urls.Lock()
	u, ok := urls.m[sqlDB]
	urls.Unlock()
	if !ok {
		t.Fatal("dbtest.URL: not a pool dbtest opened")
	}
	return u
}

// dbName is the database a URL names.
func dbName(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(u.Path, "/")
}
