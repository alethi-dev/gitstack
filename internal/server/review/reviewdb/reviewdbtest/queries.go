package reviewdbtest

import (
	"context"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/alethi-dev/gitstack/internal/storage/pgtrace"
)

// The package's review database counts the queries made under a context
// CountQueries marked, for tests that pin how many queries a page or an
// operation costs (docs/design/2026-10-20-review-data-in-postgres.md, Code
// shape: the query-count test). Every round trip a reviewdb call makes is
// one: a read, a write, and a unit of work's begin and commit. Statements
// sent together in a batch (a unit's begin and lock with its first
// statement) are one round trip, logged as one line, the statements
// joined by "; ".

// countKey marks a context whose queries are counted.
type countKey struct{}

// queryLog is the statements made under one marked context.
type queryLog struct {
	mu  sync.Mutex
	sql []string
}

// CountQueries returns ctx marked so that every review data query made
// under it, or under a context derived from it (the goroutines a request
// starts with its context included), is counted, and a function that
// returns the statements counted since its last call, one line each.
func CountQueries(ctx context.Context) (context.Context, func() []string) {
	l := &queryLog{}
	seen := 0
	return context.WithValue(ctx, countKey{}, l), func() []string {
		l.mu.Lock()
		defer l.mu.Unlock()
		fresh := append([]string(nil), l.sql[seen:]...)
		seen = len(l.sql)
		return fresh
	}
}

// queryTracer is the pool's pgx tracer: it notes each statement in the log
// of the context it runs under, when there is one, and traces it as the
// server's pools do (pgtrace), so a request-level test reads its round
// trips and repeats from the request's totals (tally) as production
// does.
type queryTracer struct{ pg pgtrace.Tracer }

func (q queryTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	note(ctx, oneLine(data.SQL))
	return q.pg.TraceQueryStart(ctx, conn, data)
}

func (q queryTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	q.pg.TraceQueryEnd(ctx, conn, data)
}

func (q queryTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	var stmts []string
	if data.Batch != nil {
		for _, q := range data.Batch.QueuedQueries {
			stmts = append(stmts, oneLine(q.SQL))
		}
	}
	note(ctx, strings.Join(stmts, "; "))
	return q.pg.TraceBatchStart(ctx, conn, data)
}

func (q queryTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	q.pg.TraceBatchQuery(ctx, conn, data)
}

func (q queryTracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	q.pg.TraceBatchEnd(ctx, conn, data)
}

func (q queryTracer) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	return q.pg.TraceCopyFromStart(ctx, conn, data)
}

func (q queryTracer) TraceCopyFromEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromEndData) {
	q.pg.TraceCopyFromEnd(ctx, conn, data)
}

// note logs line in the log of the context ctx is under, when there is
// one.
func note(ctx context.Context, line string) {
	if l, ok := ctx.Value(countKey{}).(*queryLog); ok {
		l.mu.Lock()
		l.sql = append(l.sql, line)
		l.mu.Unlock()
	}
}

func oneLine(sql string) string { return strings.Join(strings.Fields(sql), " ") }
