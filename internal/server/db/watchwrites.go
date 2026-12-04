package db

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
)

// The cache of app entities (internal/server/entitycache) is shared by
// every request and job of the process, so unlike the request memo it must
// hear of every write to the database, whatever context it runs on. An app
// pool reports each table a statement writes to the functions WatchWrites
// registers, when the statement is done, and again when the transaction
// it ran in commits: until then other connections read the rows as they
// were, and a read in between could have been kept.

// writeWatch is a pool's registered write watchers.
type writeWatch struct {
	fns atomic.Pointer[[]func(table string)]
}

// wrote tells every watcher that table was written ("" for a statement
// whose table cannot be told).
func (w *writeWatch) wrote(table string) {
	if fns := w.fns.Load(); fns != nil {
		for _, fn := range *fns {
			fn(table)
		}
	}
}

func (w *writeWatch) add(fn func(table string)) {
	for {
		old := w.fns.Load()
		var next []func(string)
		if old != nil {
			next = slices.Clone(*old)
		}
		next = append(next, fn)
		if w.fns.CompareAndSwap(old, &next) {
			return
		}
	}
}

// WatchWrites makes the pool sqlDB (one Connect or Open returned) call fn
// with the table each statement that writes changes, as the statement
// returns, whoever runs it and on any context, and again with each table a
// transaction wrote when it commits. fn gets "" for a statement whose
// table the pool cannot tell (a schema change, a WITH that writes, more
// than one statement), which a watcher must treat as a write to every
// table. fn runs on the writer's goroutine, so it must be quick and must
// not use the database. Only this pool's writes are reported: another
// pool or process on the same database is not seen (the entity cache
// hears those through Postgres's notices, appdb.ListenEntityCache).
func WatchWrites(sqlDB *sql.DB, fn func(table string)) error {
	d, ok := sqlDB.Driver().(appDriver)
	if !ok {
		return fmt.Errorf("db: WatchWrites needs a pool this package opened, not %T", sqlDB.Driver())
	}
	d.watch.add(fn)
	return nil
}

// moreThanOneStatement reports whether query has anything but space after
// a semicolon. It may say yes for a semicolon in a string literal, which
// only costs a watcher a wider clear.
func moreThanOneStatement(query string) bool {
	i := strings.IndexByte(query, ';')
	return i >= 0 && strings.TrimSpace(query[i+1:]) != ""
}
