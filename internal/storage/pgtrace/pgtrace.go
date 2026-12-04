// Package pgtrace traces Postgres queries: each opens a span under the
// request span, "pg.<Name>" for an sqlc query (the app tables',
// internal/server/db) and "pg.<verb> <table>" for a hand-written one, and
// counts in the request's totals (tally). A
// batch, statements sent together (a unit of work's BEGIN and lock with
// its first statement, its COMMIT with the writes before it), is one
// round trip, so it is one span, "pg.batch", naming its statements in
// db.statements, and counts once. Every pgx pool the server opens sets a
// Tracer as its ConnConfig.Tracer.
package pgtrace

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/server/tracing"
	"github.com/alethi-dev/gitstack/internal/tally"
)

// Tracer is a pgx query, batch and copy tracer, set as a pool's
// ConnConfig.Tracer.
type Tracer struct {
	// Pool names the pool on each span, as "db.pool".
	Pool string
}

type querySpanKey struct{}

// openQuery is a query in flight: when it started and how to end its
// span, once (pgx can end a batch that failed early twice).
type openQuery struct {
	start time.Time
	name  string
	key   queryKey
	end   func()
	ended atomic.Bool
}

// queryKey is how a query counts in the request's totals: a write, which
// forgets the reads before it (tally.Write), or a read with its repeat
// key (tally.Query), 0 for one that is never a repeat.
type queryKey struct {
	write bool
	hash  uint64
}

func (t Tracer) begin(ctx context.Context, name string, key queryKey, attrs ...attribute.KeyValue) context.Context {
	start := time.Now()
	attrs = append([]attribute.KeyValue{attribute.String("db.system", "postgresql"), attribute.String("db.pool", t.Pool)}, attrs...)
	ctx, end := tracing.Start(ctx, name, attrs...)
	return context.WithValue(ctx, querySpanKey{}, &openQuery{start: start, name: name, key: key, end: end})
}

func finishQuery(ctx context.Context) {
	o, ok := ctx.Value(querySpanKey{}).(*openQuery)
	if !ok || o.ended.Swap(true) {
		return
	}
	o.end()
	if o.key.write {
		tally.Write(ctx, tally.Postgres, time.Since(o.start))
		return
	}
	tally.Query(ctx, tally.Postgres, o.name, o.key.hash, time.Since(o.start))
}

// statementKind sorts a statement by its leading verb: whether it writes,
// and whether it is transaction control, which every unit of work sends
// alike and so is never a repeat. Only the first word is read, except for
// a WITH, which is rare.
func statementKind(sql string) (write, control bool) {
	s := stripComments(sql)
	verb := s
	if i := strings.IndexAny(s, " \t\r\n("); i >= 0 {
		verb = s[:i]
	}
	switch strings.ToLower(verb) {
	case "insert", "update", "delete", "merge", "copy", "truncate":
		return true, false
	case "begin", "commit", "rollback", "savepoint", "release", "start", "end":
		return false, true
	case "with":
		for _, w := range strings.Fields(strings.ToLower(s)) {
			switch strings.Trim(w, "(),;") {
			case "insert", "update", "delete", "merge":
				return true, false
			}
		}
	}
	return false, false
}

// keyOf is how a statement run with args counts (queryKey).
func keyOf(ctx context.Context, sql string, args []any) queryKey {
	write, control := statementKind(sql)
	if write || control || !tally.Counting(ctx) {
		return queryKey{write: write}
	}
	return queryKey{hash: tally.Key(sql, args)}
}

// TraceQueryStart implements pgx.QueryTracer. For a query that returns
// rows, pgx calls TraceQueryEnd once they are read and closed.
//
// One path in pgx v5 starts without ending: an Exec whose first step, a
// DEALLOCATE of a statement an earlier error invalidated, fails. That
// span is never exported and the query is not counted; the error path
// only.
func (t Tracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return t.begin(ctx, "pg."+queryName(data.SQL), keyOf(ctx, data.SQL, data.Args))
}

// TraceQueryEnd implements pgx.QueryTracer.
func (t Tracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	finishQuery(ctx)
}

// TraceBatchStart implements pgx.BatchTracer: one span and one count for
// the batch, the round trip it is.
func (t Tracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	var names []string
	if data.Batch != nil {
		for _, q := range data.Batch.QueuedQueries {
			names = append(names, queryName(q.SQL))
		}
	}
	return t.begin(ctx, "pg.batch", batchKey(ctx, data.Batch), attribute.StringSlice("db.statements", names))
}

// batchKey is how a batch counts: a write when any of its statements
// writes, else a read keyed by its statements and their arguments,
// together.
func batchKey(ctx context.Context, b *pgx.Batch) queryKey {
	if b == nil {
		return queryKey{}
	}
	for _, q := range b.QueuedQueries {
		if write, _ := statementKind(q.SQL); write {
			return queryKey{write: true}
		}
	}
	if !tally.Counting(ctx) {
		return queryKey{}
	}
	k := tally.KeyOf("batch")
	for _, q := range b.QueuedQueries {
		k.Arg(q.SQL)
		for _, a := range q.Arguments {
			k.Arg(a)
		}
	}
	return queryKey{hash: k.Sum()}
}

// TraceBatchQuery implements pgx.BatchTracer; the batch's span covers its
// statements.
func (t Tracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

// TraceBatchEnd implements pgx.BatchTracer.
func (t Tracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	finishQuery(ctx)
}

// TraceCopyFromStart implements pgx.CopyFromTracer.
func (t Tracer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	return t.begin(ctx, "pg.copy "+strings.Join(data.TableName, "."), queryKey{write: true})
}

// TraceCopyFromEnd implements pgx.CopyFromTracer.
func (t Tracer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromEndData) {
	finishQuery(ctx)
}

// queryName names a query: an sqlc query (the app tables' queries,
// internal/server/db) by the name its leading "-- name: <Name> :<kind>"
// line gives it, and a hand-written one by its statement and the table it
// starts on: "select reviews", "insert review_ops", "update review_repos",
// "begin". The table is the outer statement's, never a subquery's. This
// keeps the span names few: one per query, or per statement and table.
func queryName(sql string) string {
	if rest, ok := strings.CutPrefix(sql, "-- name: "); ok {
		if name, _, _ := strings.Cut(rest, " "); name != "" {
			return name
		}
	}
	words := strings.Fields(strings.ToLower(stripComments(sql)))
	if len(words) == 0 {
		return "query"
	}
	verb := words[0]
	var after string
	switch verb {
	case "select", "delete":
		after = "from"
	case "insert":
		after = "into"
	case "update":
		return verb + tableAt(words, 1)
	default:
		return verb
	}
	// The statement's own FROM or INTO, outside any parentheses: a
	// subquery in the select list (a record read's patchsets) comes first
	// and names another table.
	depth := 0
	for i, w := range words {
		if w == after && depth == 0 {
			return verb + tableAt(words, i+1)
		}
		depth += strings.Count(w, "(") - strings.Count(w, ")")
	}
	return verb
}

// tableAt is " <table>" for the identifier at words[i], or "" when there is
// none there (a subquery, or the end of the statement).
func tableAt(words []string, i int) string {
	if i >= len(words) {
		return ""
	}
	name := strings.TrimRight(words[i], ",;()")
	if name == "" || strings.ContainsAny(name, "($") {
		return ""
	}
	for _, r := range name {
		if !(r == '_' || r == '.' || r == '"' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
			return ""
		}
	}
	return " " + strings.ReplaceAll(name, `"`, "")
}

// stripComments drops leading "--" comment lines.
func stripComments(sql string) string {
	s := strings.TrimSpace(sql)
	for strings.HasPrefix(s, "--") {
		_, rest, ok := strings.Cut(s, "\n")
		if !ok {
			return ""
		}
		s = strings.TrimSpace(rest)
	}
	return s
}
