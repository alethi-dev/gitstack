package db

import (
	"database/sql"
	"time"
)

// PoolStat is an app pool's connection use, as server_health reports it.
// The counts are cumulative since the pool opened.
type PoolStat struct {
	// InUse is the connections lent out now.
	InUse int32
	// Acquires is how many times a statement or transaction took a
	// connection from pgx's pool.
	Acquires int64
	// Queued is how many of them found every connection lent out and
	// waited for one, for QueuedMS in all; QueueTimeouts how many of
	// those gave up at the statement's deadline. A rising Queued means
	// the pool is too small for the load.
	Queued, QueuedMS, QueueTimeouts int64
}

// Stats reads sqlDB's pool counts; false for a pool this package did not
// open.
func Stats(sqlDB *sql.DB) (PoolStat, bool) {
	d, ok := sqlDB.Driver().(appDriver)
	if !ok || d.pool == nil {
		return PoolStat{}, false
	}
	s := d.pool.Stat()
	return PoolStat{
		InUse:         s.AcquiredConns(),
		Acquires:      s.AcquireCount(),
		Queued:        d.waits.n.Load(),
		QueuedMS:      time.Duration(d.waits.nanos.Load()).Milliseconds(),
		QueueTimeouts: d.waits.timedOut.Load(),
	}, true
}
