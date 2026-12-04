package entitycache

import (
	"database/sql"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// Open returns the process's cache over the app database: write is the
// write pool, whose every write clears it as it returns (db.WatchWrites).
// Writes made elsewhere (another server, gsadmin's direct mode, hand-run
// SQL) reach it as Postgres notices, so it is built suspended (o.Suspended
// is set here): it serves nothing until appdb.ListenEntityCache, which
// must run beside it, listens and resumes it. Requests make no version
// read (o.Versions stays nil).
func Open(write *sql.DB, o Options) (*Cache, error) {
	o.Suspended = true
	c := New(o)
	if err := db.WatchWrites(write, c.Wrote); err != nil {
		return nil, err
	}
	return c, nil
}
