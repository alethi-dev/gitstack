package pgtrace

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/tally"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

func TestTraceQueryName(t *testing.T) {
	for _, tc := range []struct{ sql, want string }{
		{`SELECT num, record, version FROM reviews WHERE repo_id = $1`, "select reviews"},
		{"\n\t\tselect records_version from review_repos where repo_id = $1", "select review_repos"},
		{`INSERT INTO review_ops (repo_id, op) VALUES ($1, $2)`, "insert review_ops"},
		{`UPDATE review_repos SET records_version = records_version + 1`, "update review_repos"},
		{`DELETE FROM reviews WHERE repo_id = $1 AND num = $2`, "delete reviews"},
		{`SELECT pg_advisory_xact_lock($1)`, "select"},
		{`SELECT x FROM (SELECT 1 AS x) s`, "select"},
		{`SELECT r.num, (SELECT jsonb_agg(p.tip) FROM review_patchsets p WHERE p.num = r.num) FROM reviews r`, "select reviews"},
		{`SELECT r.num, coalesce((SELECT max(x) FROM a), 0), (SELECT 1 FROM b) FROM reviews r`, "select reviews"},
		{`select * from public.repo_refs`, "select public.repo_refs"},
		{`WITH t AS (SELECT 1) SELECT * FROM t`, "with"},
		{"-- a comment\nSELECT 1 FROM storage_binding", "select storage_binding"},
		{"-- name: GetRepo :one\nSELECT * FROM repos WHERE namespace = $1", "GetRepo"},
		{"-- name: ListRepos :many", "ListRepos"},
		{`begin`, "begin"},
		{``, "query"},
	} {
		if got := queryName(tc.sql); got != tc.want {
			t.Errorf("queryName(%q) = %q, want %q", tc.sql, got, tc.want)
		}
	}
}

// Every kind of statement a store sends gets one span under the request
// span, named for its statement and table, and counts once in the
// request's totals.
func TestTracerSpansAndCounts(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Tracer = Tracer{Pool: "test"}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, `CREATE TEMP TABLE trace_check (x int)`); err != nil {
		t.Fatal(err)
	}

	ctx, req := tp.Tracer("test").Start(ctx, "request")
	ctx, totals := tally.With(ctx)
	var n int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM trace_check`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.Query(ctx, `SELECT x FROM trace_check LIMIT 1`)
	if err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if _, err := conn.Exec(ctx, `CREATE TEMP TABLE trace_other (y int)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.CopyFrom(ctx, pgx.Identifier{"trace_check"}, []string{"x"}, pgx.CopyFromRows([][]any{{1}})); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE trace_check SET x = 2`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	req.End()

	var names []string
	for _, s := range rec.Ended() {
		if s.Name() == "request" {
			continue
		}
		if s.Parent().SpanID() != req.SpanContext().SpanID() {
			t.Errorf("span %s is not under the request span", s.Name())
		}
		names = append(names, s.Name())
	}
	want := []string{"pg.select trace_check", "pg.select trace_check", "pg.create", "pg.copy trace_check", "pg.begin", "pg.update trace_check", "pg.commit"}
	if !slices.Equal(names, want) {
		t.Fatalf("spans = %q, want %q", names, want)
	}
	if got := totals.Count(tally.Postgres); got != int64(len(want)) {
		t.Fatalf("Postgres count = %d, want %d", got, len(want))
	}
	if got := totals.Repeats(tally.Postgres); got != 0 {
		t.Fatalf("Postgres repeats = %d, want 0", got)
	}

	// The same select with the same argument is a repeat; another argument
	// is not, nor is a second transaction's BEGIN and COMMIT.
	ctx, totals = tally.With(context.Background())
	for _, x := range []int{1, 1, 2} {
		if _, err := conn.Exec(ctx, `SELECT x FROM trace_check WHERE x = $1`, x); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := totals.Repeats(tally.Postgres); got != 1 {
		t.Fatalf("Postgres repeats = %d, want 1", got)
	}

	// After a write, the same select is a fresh read; run once more, it
	// repeats again.
	if _, err := conn.Exec(ctx, `UPDATE trace_check SET x = 3 WHERE x = 99`); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int64{1, 2} {
		if _, err := conn.Exec(ctx, `SELECT x FROM trace_check WHERE x = $1`, 1); err != nil {
			t.Fatal(err)
		}
		if got := totals.Repeats(tally.Postgres); got != want {
			t.Fatalf("Postgres repeats = %d, want %d", got, want)
		}
	}
}

func TestStatementKind(t *testing.T) {
	for sql, want := range map[string][2]bool{
		"SELECT 1":                             {false, false},
		"-- note\nselect x FROM t":             {false, false},
		"INSERT INTO t VALUES ($1)":            {true, false},
		"update t SET x = 1":                   {true, false},
		"DELETE FROM t":                        {true, false},
		"WITH d AS (DELETE FROM t) SELECT":     {true, false},
		"WITH d AS (SELECT 1) SELECT * FROM d": {false, false},
		"BEGIN":                                {false, true},
		"commit":                               {false, true},
	} {
		w, c := statementKind(sql)
		if [2]bool{w, c} != want {
			t.Errorf("statementKind(%q) = %v, %v; want %v", sql, w, c, want)
		}
	}
}
