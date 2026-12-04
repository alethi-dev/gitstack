// Package entitycachetest wires a test's cache of app entities the way the
// db node wires the server's: built over the write pool, suspended, and
// resumed by a listener on the database's notices.
package entitycachetest

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/appdb"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/entitycache"
)

// Start returns a cache over write, a pool dbtest opened, with its listener
// running and listening: it serves, hears this process's writes from the
// pool and everyone else's as notices, as the server's does. The listener
// stops when t ends.
func Start(t testing.TB, write *sql.DB) *entitycache.Cache {
	t.Helper()
	cache, err := entitycache.Open(write, entitycache.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	listening := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = appdb.ListenEntityCache(ctx, dbtest.URL(t, write), cache, appdb.ListenOptions{
			Listening: func(uint32) {
				select {
				case listening <- struct{}{}:
				default:
				}
			},
		})
	}()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-listening:
	case <-time.After(30 * time.Second):
		t.Fatal("entitycachetest: the listener did not listen within 30s")
	}
	return cache
}
