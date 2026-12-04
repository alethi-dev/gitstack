package db_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"sync"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// writeLog records what a pool's write watcher heard.
type writeLog struct {
	mu     sync.Mutex
	tables []string
}

func (l *writeLog) wrote(table string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tables = append(l.tables, table)
}

// take returns what the watcher heard since the last take.
func (l *writeLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.tables
	l.tables = nil
	return out
}

func watched(t *testing.T) (*sql.DB, *writeLog) {
	t.Helper()
	sqlDB := openMemoTestDB(t)
	l := &writeLog{}
	if err := db.WatchWrites(sqlDB, l.wrote); err != nil {
		t.Fatal(err)
	}
	return sqlDB, l
}

// A pool reports each statement that writes, on any context, and nothing
// for a read. A statement whose table cannot be told reports "".
func TestWatchWritesStatements(t *testing.T) {
	sqlDB, l := watched(t)
	ctx := context.Background()
	exec := func(query string) {
		t.Helper()
		if _, err := sqlDB.ExecContext(ctx, query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	if _, err := db.New(sqlDB).CountUsers(ctx); err != nil {
		t.Fatal(err)
	}
	if got := l.take(); len(got) != 0 {
		t.Fatalf("a read reported %v", got)
	}
	for query, want := range map[string]string{
		`UPDATE users SET display_name = 'A' WHERE ulid = 'U1'`:                                                                   "users",
		`UPDATE devices SET name = 'x' WHERE ulid = 'none'`:                                                                       "devices",
		`INSERT INTO org_namespaces (handle, github_owner, created_by_ulid) VALUES ('acme', 'acme', 'U1') ON CONFLICT DO NOTHING`: "org_namespaces",
		`WITH x AS (SELECT 1) UPDATE users SET display_name = 'B'`:                                                                "",
		`CREATE TABLE scratch (x bigint)`:                                                                                         "",
		`UPDATE devices SET name = 'y' WHERE ulid = 'none'; UPDATE users SET handle = handle`:                                     "",
		`UPDATE users SET display_name = 'C' WHERE ulid = 'U1';`:                                                                  "users",
	} {
		exec(query)
		if got := l.take(); !slices.Equal(got, []string{want}) {
			t.Errorf("%s: reported %q, want [%q]", query, got, want)
		}
	}
}

// A transaction's writes are reported as each statement returns and again,
// each table once, when it commits; a rollback reports nothing more.
func TestWatchWritesTransactions(t *testing.T) {
	sqlDB, l := watched(t)
	ctx := context.Background()
	if err := db.Tx(ctx, sqlDB, func(q *db.Queries) error {
		if _, err := q.SetUserChangelogSeenAt(ctx, db.SetUserChangelogSeenAtParams{ChangelogSeenAt: "t", ULID: "U1"}); err != nil {
			return err
		}
		if _, err := q.SetUserChangelogSeenAt(ctx, db.SetUserChangelogSeenAtParams{ChangelogSeenAt: "u", ULID: "U1"}); err != nil {
			return err
		}
		if err := db.ExecIn(ctx, q, `UPDATE devices SET name = 'x' WHERE ulid = 'none'`); err != nil {
			return err
		}
		if got := l.take(); !slices.Equal(got, []string{"users", "users", "devices"}) {
			t.Errorf("in the transaction: %v; want each statement as it returned", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := l.take(); !slices.Equal(got, []string{"users", "devices"}) {
		t.Fatalf("at the commit: %v; want [users devices]", got)
	}

	boom := errors.New("boom")
	if err := db.Tx(ctx, sqlDB, func(q *db.Queries) error {
		if _, err := q.SetUserChangelogSeenAt(ctx, db.SetUserChangelogSeenAtParams{ChangelogSeenAt: "v", ULID: "U1"}); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("Tx = %v", err)
	}
	if got := l.take(); !slices.Equal(got, []string{"users"}) {
		t.Fatalf("a rolled back transaction: %v; want only its statement", got)
	}
}

// Only a pool this package opened can be watched.
func TestWatchWritesNeedsAnAppPool(t *testing.T) {
	plain, err := sql.Open("pgx", "postgres://nobody@127.0.0.1:1/none")
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	if err := db.WatchWrites(plain, func(string) {}); err == nil {
		t.Fatal("WatchWrites accepted a pool it does not trace")
	}
}
