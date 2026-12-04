package dbtest

import (
	"database/sql"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// OpenRW is Open with the server's two pools: the read pool beside the
// write pool, as the server wires them. A race test needs both, so that a
// store's read on one pool can interleave with another caller's write on
// the other.
func OpenRW(t testing.TB) (read, write *sql.DB) {
	t.Helper()
	write, dbURL := open(t)
	read, err := db.Connect(dbURL, db.Options{Read: true, MaxConns: maxConns})
	if err != nil {
		t.Fatalf("dbtest.OpenRW: read pool: %v", err)
	}
	t.Cleanup(func() { _ = read.Close() })
	remember(t, read, dbURL)
	return read, write
}

// Together runs fns on their own goroutines, released at the same moment,
// and returns once all have returned. Race tests use it to start the writes
// that a single SQLite writer used to keep apart.
func Together(fns ...func()) {
	var start, done sync.WaitGroup
	start.Add(1)
	done.Add(len(fns))
	for _, fn := range fns {
		go func() {
			defer done.Done()
			start.Wait()
			fn()
		}()
	}
	start.Done()
	done.Wait()
}
