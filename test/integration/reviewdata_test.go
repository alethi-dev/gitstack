//go:build integration

package integration_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
)

// reviewDataServerEnv is the suite server's database setting: the suite's
// own database, which holds its app tables and its review data.
func reviewDataServerEnv(dbURL string) []string {
	return []string{"GITSTACK_DATABASE_URL=" + dbURL}
}

// serverDBs is each booted server's database, by its data dir: the suite
// server's is the suite's database (reviewDBURL), and every other server a
// test boots gets one of its own (serverDB).
var serverDBs sync.Map

// serverDB makes the database a test's own server at dataDir uses, for its
// GITSTACK_DATABASE_URL, and returns its URL. This test process's review
// data reads and writes of that server's repos (storetest's helpers on its
// repo caches, from serverBare) go to it too.
func serverDB(t *testing.T, dataDir string) string {
	t.Helper()
	url := pgtest.Fresh(t)
	serverDBs.Store(filepath.Clean(dataDir), url)
	rdb, err := reviewdb.Open(context.Background(), url)
	if err != nil {
		t.Fatalf("open the server's review data: %v", err)
	}
	routes.add(cacheRoot(dataDir), reviewdb.Ready(rdb))
	t.Cleanup(func() {
		routes.remove(cacheRoot(dataDir))
		rdb.Close()
	})
	return url
}

// dbURLFor is the database of the server whose data dir is dataDir.
func dbURLFor(t *testing.T, dataDir string) string {
	t.Helper()
	if filepath.Clean(dataDir) == suiteDataDir() {
		return reviewDBURL
	}
	u, ok := serverDBs.Load(filepath.Clean(dataDir))
	if !ok {
		t.Fatalf("no database for the server at %s (boot it with serverDB)", dataDir)
	}
	return u.(string)
}

// openServerDB opens the app tables of the server whose data dir is
// dataDir, for a test that reads or sets them behind the server.
func openServerDB(t *testing.T, dataDir string) *sql.DB {
	t.Helper()
	sqlDB, err := db.Connect(dbURLFor(t, dataDir), db.Options{MaxConns: 2})
	if err != nil {
		t.Fatalf("open the server's database: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return sqlDB
}

// reviewRoutes sends this test process's review data reads and writes to
// the database of the server whose cache root holds the repo: the suite
// server's unless another server's root holds it.
type reviewRoutes struct {
	mu    sync.Mutex
	def   *reviewdb.Conn
	roots map[string]*reviewdb.Conn
}

var routes = &reviewRoutes{roots: map[string]*reviewdb.Conn{}}

func (r *reviewRoutes) add(root string, c *reviewdb.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.roots[filepath.Clean(root)] = c
}

func (r *reviewRoutes) remove(root string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.roots, filepath.Clean(root))
}

func (r *reviewRoutes) conn(repo store.Repo) *reviewdb.Conn {
	r.mu.Lock()
	defer r.mu.Unlock()
	for root, c := range r.roots {
		if strings.HasPrefix(repo.Bare, root+string(os.PathSeparator)) {
			return c
		}
	}
	return r.def
}

func (r *reviewRoutes) choose(ctx context.Context, repo store.Repo) (store.Backend, error) {
	return r.conn(repo).Choose(ctx, repo)
}

// useReviewDataHere serves this test process's own review data reads and
// writes the way the suite server serves its own: the few tests that seed
// or read review data behind the server (storetest's helpers on the
// server's repo caches) then reach the same Postgres as the server, or, for
// a server a test boots itself, that server's (serverDB). The release
// closes the database.
func useReviewDataHere(dbURL string) (release func(), err error) {
	rdb, err := reviewdb.Open(context.Background(), dbURL)
	if err != nil {
		return nil, err
	}
	conn := reviewdb.Ready(rdb)
	routes.def = conn
	releaseChooser := store.UseChooser(routes.choose)
	releaseAdmin := store.UseRepoAdmin(conn)
	return func() {
		releaseAdmin()
		releaseChooser()
		rdb.Close()
	}, nil
}
