package db_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
)

func TestClearsMemo(t *testing.T) {
	for query, want := range map[string]bool{
		"-- name: GetRepo :one\nSELECT * FROM repos": false,
		"select 1": false,
		"WITH RECURSIVE d(u) AS (SELECT 1) SELECT * FROM d":                            false,
		"-- name: UpdateUser :exec\nUPDATE users SET handle = $1":                      true,
		"INSERT INTO repo_grants (a) VALUES ($1)":                                      true,
		"DELETE FROM org_members WHERE user_ulid = $1":                                 true,
		"WITH x AS (SELECT 1) INSERT INTO users SELECT * FROM x":                       true,
		"WITH d AS (DELETE FROM users) SELECT 1":                                       true,
		"CREATE TABLE t (x bigint)":                                                    true,
		"-- name: TouchDevice :execrows\nUPDATE devices SET a = $1":                    false,
		"-- name: RenewSession :exec\n  UPDATE sessions SET e = $1":                    false,
		"INSERT INTO user_activity_days (u) VALUES ($1) ON CONFLICT DO":                false,
		"INSERT INTO sync_usage(namespace) VALUES ($1)":                                false,
		"-- name: UpsertRepoSize :exec\nINSERT INTO repo_sizes VALUES ":                false,
		"DELETE FROM sessions WHERE x":                                                 false,
		"-- only a comment":                                                            false,
		"INSERT\n\tINTO repo_sizes (a)\nVALUES ($1)":                                   false,
		"Update\tUsers SET x = 1":                                                      true,
		"UPDATE \"users\" SET x = 1":                                                   true,
		"INSERT INTO org_members (a) VALUES ($1) ON CONFLICT (a) DO UPDATE SET a = $1": true,
		"UPDATE devices SET a = 1; UPDATE users SET b = 2":                             true,
		"UPDATE devices SET a = 1;":                                                    false,
	} {
		if got := db.ClearsMemo(query); got != want {
			t.Errorf("clearsMemo(%q) = %v, want %v", query, got, want)
		}
	}
}

// memoProbe memoizes a value in a request's memo and reports, by
// counting, whether a later read found it.
type memoProbe struct {
	ctx   context.Context
	loads int
}

type probeKind struct{}

func (p *memoProbe) read() {
	reqmemo.Load(p.ctx, reqmemo.Key{Kind: probeKind{}, ID: "x"}, func(v int) int { return v },
		func() (int, bool) { p.loads++; return p.loads, true }, nil)
}

// kept reports whether the memo still held the value, reading it.
func (p *memoProbe) kept() bool {
	before := p.loads
	p.read()
	return p.loads == before
}

func openMemoTestDB(t *testing.T) *sql.DB {
	t.Helper()
	sqlDB := dbtest.Open(t)
	if _, err := sqlDB.Exec(`INSERT INTO users (ulid, handle) VALUES ('U1', 'alice')`); err != nil {
		t.Fatal(err)
	}
	return sqlDB
}

// A statement that writes clears the request's memo whoever runs it, a
// read or a bookkeeping write does not, and a request with no memo is
// left alone.
func TestPoolsClearTheMemoOnWrites(t *testing.T) {
	sqlDB := openMemoTestDB(t)
	p := &memoProbe{ctx: reqmemo.With(context.Background())}
	p.read()

	if _, err := db.New(sqlDB).CountUsers(p.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(p.ctx, `UPDATE devices SET name = 'x' WHERE ulid = 'none'`); err != nil {
		t.Fatal(err)
	}
	if !p.kept() {
		t.Fatal("a read or a device write cleared the memo")
	}
	if _, err := sqlDB.ExecContext(p.ctx, `UPDATE users SET display_name = 'Alice' WHERE ulid = 'U1'`); err != nil {
		t.Fatal(err)
	}
	if p.kept() {
		t.Fatal("a raw write to users left the memo")
	}
	// The same write under a context with no memo runs as before.
	if _, err := sqlDB.ExecContext(context.Background(), `UPDATE users SET display_name = 'A' WHERE ulid = 'U1'`); err != nil {
		t.Fatal(err)
	}
}

// A write in a transaction clears at the statement and again at the
// commit, so a read between the two, which still sees the committed rows
// from another connection, is not kept past the commit.
func TestPoolsClearTheMemoOnCommit(t *testing.T) {
	sqlDB := openMemoTestDB(t)
	p := &memoProbe{ctx: reqmemo.With(context.Background())}
	if err := db.Tx(p.ctx, sqlDB, func(q *db.Queries) error {
		if _, err := q.SetUserChangelogSeenAt(p.ctx, db.SetUserChangelogSeenAtParams{ChangelogSeenAt: "t", ULID: "U1"}); err != nil {
			return err
		}
		p.read() // a read that could see the row from before the commit
		if !p.kept() {
			t.Error("the memo dropped a value read after the write")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if p.kept() {
		t.Fatal("the commit left a value read before it")
	}

	// A transaction that only writes bookkeeping commits without clearing.
	p.read()
	if err := db.Tx(p.ctx, sqlDB, func(q *db.Queries) error {
		return db.ExecIn(p.ctx, q, `UPDATE devices SET name = 'x' WHERE ulid = 'none'`)
	}); err != nil {
		t.Fatal(err)
	}
	if !p.kept() {
		t.Fatal("a bookkeeping transaction cleared the memo")
	}
}
