package db_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/tally"
)

// freshDB is an empty database of its own, for the tests of opening and
// migrating one.
func freshDB(t *testing.T) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	dbURL, drop, err := pgtest.Create(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := drop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return dbURL
}

// Open migrates an empty database to the app tables, records them in the
// app's own version table, and opens again without anything to do.
func TestOpenMigrates(t *testing.T) {
	ctx := context.Background()
	dbURL := freshDB(t)
	sqlDB, err := db.Open(ctx, dbURL, db.Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for _, table := range []string{"users", "devices", "repos", "sessions", "feedback", "app_import", "app_goose_version"} {
		var exists bool
		if err := sqlDB.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil || !exists {
			t.Errorf("table %s: exists=%v err=%v", table, exists, err)
		}
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := db.Open(ctx, dbURL, db.Options{})
	if err != nil {
		t.Fatalf("second Open (migrations already applied): %v", err)
	}
	defer again.Close()
	if err := db.MigrateDownTo(ctx, again, 0); err != nil {
		t.Fatalf("migrate down: %v", err)
	}
	if err := db.Migrate(ctx, again); err != nil {
		t.Fatalf("migrate up after down: %v", err)
	}
}

// Open on a database that does not answer fails rather than waiting.
func TestOpenFailsFastWhenPostgresIsDown(t *testing.T) {
	start := time.Now()
	_, err := db.Open(context.Background(), "postgres://nobody@127.0.0.1:1/none?sslmode=disable", db.Options{})
	if err == nil {
		t.Fatal("Open reached a server that is not there")
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("Open took %s to fail", took)
	}
}

// TestReadPoolRejectsWrites pins the forcing function for the read/write
// store split: a write through the read pool fails loudly instead of
// silently landing on the wrong pool.
func TestReadPoolRejectsWrites(t *testing.T) {
	ctx := t.Context()
	ro, w := dbtest.OpenRW(t)
	if _, err := db.New(ro).CountUsers(ctx); err != nil {
		t.Fatalf("read pool select: %v", err)
	}
	_, err := ro.ExecContext(ctx, "CREATE TABLE probe_readonly (x bigint)")
	if err == nil {
		t.Fatal("expected a write through the read pool to fail")
	}
	if !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("want a read-only error, got: %v", err)
	}
	if _, err := w.ExecContext(ctx, "CREATE TABLE probe_writable (x bigint)"); err != nil {
		t.Fatalf("write pool exec: %v", err)
	}
}

// Each statement opens a span under the request span, named for its sqlc
// query and tagged with its pool; opening a pool outside a request records
// none.
func TestQueriesOpenSpansUnderTheRequestSpan(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	r, w := dbtest.OpenRW(t)
	if err := r.PingContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(rec.Ended()); n != 0 {
		t.Fatalf("opening outside a request recorded %d spans, want 0", n)
	}

	reqCtx, req := tp.Tracer("test").Start(context.Background(), "request")
	if _, err := db.New(r).CountUsers(reqCtx); err != nil {
		t.Fatal(err)
	}
	if _, err := w.ExecContext(reqCtx, "CREATE TABLE t (x bigint)"); err != nil {
		t.Fatal(err)
	}
	req.End()

	spans := rec.Ended()
	if len(spans) != 3 {
		t.Fatalf("recorded %d spans, want CountUsers, the exec and the request", len(spans))
	}
	want := []struct{ name, pool string }{{"pg.CountUsers", db.PoolAppRead}, {"pg.create", db.PoolApp}}
	for i, w := range want {
		s := spans[i]
		if s.Name() != w.name {
			t.Errorf("span %d = %q, want %q", i, s.Name(), w.name)
		}
		if s.Parent().SpanID() != req.SpanContext().SpanID() {
			t.Errorf("%s is not under the request span", s.Name())
		}
		if !hasAttr(s.Attributes(), "db.pool", w.pool) {
			t.Errorf("%s attributes = %v, want db.pool=%s", s.Name(), s.Attributes(), w.pool)
		}
	}
}

func hasAttr(attrs []attribute.KeyValue, key, value string) bool {
	for _, a := range attrs {
		if string(a.Key) == key && a.Value.AsString() == value {
			return true
		}
	}
	return false
}

// The same query with the same arguments is a repeat in the request's
// totals; the same query with others is not.
func TestQueriesCountRepeats(t *testing.T) {
	sqlDB := dbtest.Open(t)
	ctx, totals := tally.With(context.Background())
	q := db.New(sqlDB)
	for _, h := range []string{"alice", "alice", "bob"} {
		_, _ = q.GetUserByHandle(ctx, h)
	}
	if got := totals.Repeats(tally.Postgres); got != 1 {
		t.Fatalf("repeats = %d, want 1", got)
	}
}

// A list parameter (TextList) reaches Postgres as a JSON array: every
// listed value matches, an empty or nil list matches nothing.
func TestTextListParameters(t *testing.T) {
	sqlDB := dbtest.Open(t)
	ctx := context.Background()
	q := db.New(sqlDB)
	for _, u := range []string{"U1", "U2", "U3"} {
		if err := q.InsertUser(ctx, insertUserParams(u, strings.ToLower(u))); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		ulids []string
		want  int
	}{{[]string{"U1", "U3", "U9"}, 2}, {[]string{}, 0}, {nil, 0}} {
		got, err := q.GetUsersByULIDs(ctx, tc.ulids)
		if err != nil {
			t.Fatalf("GetUsersByULIDs(%v): %v", tc.ulids, err)
		}
		if len(got) != tc.want {
			t.Errorf("GetUsersByULIDs(%v) = %d users, want %d", tc.ulids, len(got), tc.want)
		}
	}
}

// A statement outside a transaction is cut off at the query deadline, and
// one inside a transaction at the transaction's, whatever context the
// caller passed.
func TestStatementsHaveADeadline(t *testing.T) {
	sqlDB := dbtest.Open(t)
	db.ShortenTimeouts(t, 200*time.Millisecond, 400*time.Millisecond)
	ctx := context.Background()

	start := time.Now()
	_, err := sqlDB.ExecContext(ctx, `SELECT pg_sleep(5)`)
	if err == nil {
		t.Fatal("a five-second statement finished under a 200ms deadline")
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("the statement ran %s", took)
	}

	start = time.Now()
	err = db.Tx(ctx, sqlDB, func(q *db.Queries) error {
		if err := db.ExecIn(ctx, q, `SELECT pg_sleep(0.3)`); err != nil {
			return err // inside a transaction the query deadline does not apply
		}
		return db.ExecIn(ctx, q, `SELECT pg_sleep(5)`)
	})
	if err == nil {
		t.Fatal("a transaction outlived its deadline")
	}
	if took := time.Since(start); took < 300*time.Millisecond || took > 3*time.Second {
		t.Errorf("the transaction ran %s; want it cut off near 400ms", took)
	}
	if errors.Is(err, context.Canceled) {
		t.Errorf("err = %v; want the deadline, not a cancel", err)
	}
}

// A statement that finds every connection lent out waits for one only as
// long as its deadline, then fails, rather than queueing without end.
func TestSaturatedPoolFailsAtTheDeadline(t *testing.T) {
	_, dbURL := dbtest.OpenURL(t)
	sqlDB, err := db.Connect(dbURL, db.Options{MaxConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	db.ShortenTimeouts(t, 200*time.Millisecond, 5*time.Second)
	ctx := context.Background()
	held, err := sqlDB.BeginTx(ctx, nil) // takes the one connection
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback() }()

	start := time.Now()
	_, err = sqlDB.ExecContext(ctx, `SELECT 1`)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a statement on a saturated pool: %v; want the deadline", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("it waited %s", took)
	}
	start = time.Now()
	if err := sqlDB.PingContext(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a ping on a saturated pool: %v; want the deadline", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("the ping waited %s", took)
	}
}

// Stats counts an acquire that found every connection lent out, and one
// that gave up at its deadline; a plain acquire is no wait.
func TestStatsCountQueuedAcquires(t *testing.T) {
	_, dbURL := dbtest.OpenURL(t)
	sqlDB, err := db.Connect(dbURL, db.Options{MaxConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	db.ShortenTimeouts(t, 200*time.Millisecond, 5*time.Second)
	ctx := context.Background()
	if _, err := sqlDB.ExecContext(ctx, `SELECT 1`); err != nil {
		t.Fatal(err)
	}
	if st, _ := db.Stats(sqlDB); st.Queued != 0 || st.Acquires == 0 {
		t.Fatalf("after one statement on an idle pool: %+v; want acquires and no queue", st)
	}
	held, err := sqlDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.ExecContext(ctx, `SELECT 1`); err == nil {
		t.Fatal("a statement on a saturated pool ran")
	}
	_ = held.Rollback()
	st, ok := db.Stats(sqlDB)
	if !ok || st.Queued != 1 || st.QueueTimeouts != 1 || st.QueuedMS < 150 {
		t.Fatalf("after one statement queued to its deadline: %+v", st)
	}
}
