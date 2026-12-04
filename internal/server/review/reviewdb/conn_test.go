package reviewdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/oklog/ulid/v2"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/schemaver"
)

var fastRetry = retryTiming{first: 500 * time.Millisecond, min: 20 * time.Millisecond, max: 100 * time.Millisecond}

func TestOpenConnectsAndMigrates(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, pgtest.Fresh(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	b, err := db.Backend(ulid.Make().String())
	if err != nil {
		t.Fatal(err)
	}
	if n, err := store.AllocateReviewID(ctx, store.NewHandle(b)); err != nil || n != 1 {
		t.Fatalf("allocate on a fresh database = %d, %v", n, err)
	}
}

func TestOpenUnreachableIsUnavailable(t *testing.T) {
	_, err := Open(context.Background(), "postgres://nobody@127.0.0.1:1/none?sslmode=disable")
	if !errors.Is(err, store.ErrUnavailable) {
		t.Fatalf("Open of an unreachable server: err = %v, want ErrUnavailable", err)
	}
}

// TestConnectRefusesUntilPostgresAnswers: a Conn whose database does not
// exist yet refuses every repo, keeps trying in the background, and serves
// every repo from Postgres once the database is there.
func TestConnectRefusesUntilPostgresAnswers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// A database name on the test server that nobody has created yet.
	u, err := url.Parse(pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	name := "gst_reviewdb_late_" + strings.ToLower(ulid.Make().String()[16:])
	u.Path = "/" + name

	c := connect(ctx, u.String(), schemaver.Refuse, fastRetry)
	repo := store.Repo{ID: ulid.Make().String(), Bare: "/nowhere"}
	if b, err := c.Choose(ctx, repo); !errors.Is(err, store.ErrUnavailable) || b != nil {
		t.Fatalf("Choose before the database exists = %v, %v; want ErrUnavailable", b, err)
	}
	if _, err := c.DB(); !errors.Is(err, store.ErrUnavailable) {
		t.Fatalf("DB before the database exists: err = %v, want ErrUnavailable", err)
	}

	admin, err := pgx.Connect(ctx, pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel() // closes the Conn's pool first
		dctx, dcancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer dcancel()
		conn, err := pgx.Connect(dctx, pgtest.URL(t))
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close(dctx)
		if _, err := conn.Exec(dctx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})

	deadline := time.Now().Add(20 * time.Second)
	for {
		b, err := c.Choose(ctx, repo)
		if err == nil {
			if b == nil {
				t.Fatal("Choose served the repo with no backend")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Choose still refuses after the database appeared: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := c.DB(); err != nil {
		t.Fatalf("DB after connecting: %v", err)
	}

	cancel()
	for wait := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		_, err := c.DB()
		if errors.Is(err, store.ErrUnavailable) {
			break
		}
		if time.Now().After(wait) {
			t.Fatalf("DB after the server's context ended: err = %v, want ErrUnavailable", err)
		}
	}
}

// TestApplyDeadline: a unit of work stuck behind a row lock gives up at
// its deadline with ErrUnavailable instead of waiting on the holder. It
// had a connection and sent its first statement, so it is
// ErrUnitDeadline too: a unit too slow, which a catch-up counts as a
// strike, though the wait is in its first round trip.
func TestApplyDeadline(t *testing.T) {
	ctx := context.Background()
	shared := testDB(t)
	db := New(shared.pool)
	db.applyTimeout = 300 * time.Millisecond
	repo := ulid.Make().String()
	b, err := db.Backend(repo)
	if err != nil {
		t.Fatal(err)
	}
	h := store.NewHandle(b)
	if _, err := store.AllocateReviewID(ctx, h); err != nil {
		t.Fatal(err)
	}
	// Another session holds the repo's row, as a long unit would.
	tx, err := shared.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT 1 FROM review_repos WHERE repo_id = $1 FOR UPDATE`, repo); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	op, _ := json.Marshal(map[string]any{"op": "comment_created", "op_id": ulid.Make().String(), "body": "x"})
	err = store.Apply(ctx, h, func(w store.Writer) error {
		return w.AppendOps(ctx, store.OpBundle{ReviewID: "R1", AuthorULID: ulid.Make().String(), Ops: []json.RawMessage{op}, At: time.Now()})
	})
	if !errors.Is(err, store.ErrUnavailable) || !errors.Is(err, store.ErrUnitDeadline) {
		t.Fatalf("Apply behind a held row lock: err = %v, want ErrUnavailable and ErrUnitDeadline", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("Apply took %s to give up; its deadline is 300ms", took)
	}
	// The holder lets go; the repo serves again.
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AllocateReviewID(ctx, h); err != nil {
		t.Fatalf("after the lock is released: %v", err)
	}
}

// TestQueryDeadline: a read that cannot get its table gives up at its
// deadline with ErrUnavailable. It locks a table, so it runs on a database
// of its own.
func TestQueryDeadline(t *testing.T) {
	ctx := context.Background()
	full, err := Open(ctx, pgtest.Fresh(t))
	if err != nil {
		t.Fatal(err)
	}
	defer full.Close()
	db := New(full.pool)
	db.queryTimeout = 300 * time.Millisecond
	b, err := db.Backend(ulid.Make().String())
	if err != nil {
		t.Fatal(err)
	}
	tx, err := full.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `LOCK TABLE reviews IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, _, err := b.LoadReview(ctx, "R1"); !errors.Is(err, store.ErrUnavailable) {
		t.Errorf("LoadReview behind a table lock: err = %v, want ErrUnavailable", err)
	}
	if _, err := b.ListReviewRecords(ctx, store.Filter{}); !errors.Is(err, store.ErrUnavailable) {
		t.Errorf("ListReviewRecords behind a table lock: err = %v, want ErrUnavailable", err)
	}
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("two reads took %s to give up; each has 300ms", took)
	}
}

func TestTransient(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{context.DeadlineExceeded, true},
		{fmt.Errorf("query: %w", context.DeadlineExceeded), true},
		{&pgconn.PgError{Code: "08006"}, true},
		{&pgconn.PgError{Code: "57P01"}, true},
		{&pgconn.PgError{Code: "53300"}, true},
		{context.Canceled, false},
		{pgx.ErrNoRows, false},
		{&pgconn.PgError{Code: "23505"}, false},
		{errors.New("reviewdb: record R1 holds review R2"), false},
	} {
		got := errors.Is(transient(tc.err), store.ErrUnavailable)
		if got != tc.want {
			t.Errorf("transient(%v) is ErrUnavailable = %v, want %v", tc.err, got, tc.want)
		}
		if !errors.Is(transient(tc.err), tc.err) {
			t.Errorf("transient(%v) lost the error", tc.err)
		}
	}
	if transient(nil) != nil {
		t.Error("transient(nil) != nil")
	}
}
