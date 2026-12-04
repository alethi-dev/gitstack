package db

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
)

// A request's memo of app lookups (reqmemo) must not outlive a write to
// what it holds. The memoizing stores clear it after their own writes;
// the driver clears it after every statement that writes, on any pool and
// whoever runs it, so a write that goes round those stores (a db.Tx
// closure's raw statement, another store over the same tables) clears it
// too. A statement in a transaction clears it again when the transaction
// commits: until then other connections read the rows as they were, and a
// read in between could have kept them.

// openTx is the transaction open on one connection: the context it began
// under, its deadline, whether a statement in it cleared the memo, and the
// tables its statements wrote, each once, for the write watchers at the
// commit ("" for one that could not be told). The zero value is no
// transaction.
type openTx struct {
	ctx      context.Context
	deadline time.Time
	wrote    bool
	tables   []string
}

// done runs once a statement is done, its rows read: a statement that
// writes is reported to the pool's write watchers and clears ctx's memo
// (unless it writes only a table in keepsMemo), and marks the open
// transaction to do both again when it commits.
func (c *appConn) done(ctx context.Context, query string) {
	writes, table := statementTarget(query)
	if !writes {
		return
	}
	c.watch.wrote(table)
	if c.tx.ctx != nil && !slices.Contains(c.tx.tables, table) {
		c.tx.tables = append(c.tx.tables, table)
	}
	if keepsMemo[table] {
		return
	}
	reqmemo.Clear(ctx)
	if c.tx.ctx != nil {
		c.tx.wrote = true
	}
}

// committed clears the memo of the context the transaction began under, if
// a statement in it cleared one, and reports each table it wrote to the
// write watchers again: until the commit other connections read the rows
// as they were, and a read in between could have kept them.
func (c *appConn) committed() {
	if c.tx.wrote {
		reqmemo.Clear(c.tx.ctx)
	}
	for _, table := range c.tx.tables {
		c.watch.wrote(table)
	}
}

// keepsMemo is the tables no memoized lookup reads: the bookkeeping a
// request writes as it goes (the device's last use, the session's renewal,
// the activity day, the sync meter, a repo's size). A write to one of
// them leaves the memo, so a request that touches its device keeps the
// user it read just before. Every other table's writes clear it, so a
// table a lookup comes to read later is covered until it is listed here.
var keepsMemo = map[string]bool{
	"devices":            true,
	"sessions":           true,
	"user_activity_days": true,
	"sync_usage":         true,
	"repo_sizes":         true,
}

// clearsMemo reports whether query writes anything but the tables in
// keepsMemo, as the pools decide it (appConn.done). A statement it
// cannot read (a schema change, a WITH that writes, a verb it does not
// know, more than one statement) clears.
func clearsMemo(query string) bool {
	writes, table := statementTarget(query)
	return writes && !keepsMemo[table]
}

// statementTarget is statementWrites, except that a query holding more than
// one statement writes no known table: only the first statement's words were
// read.
func statementTarget(query string) (bool, string) {
	if moreThanOneStatement(query) {
		return true, ""
	}
	return statementWrites(query)
}

// statementWrites reports whether query writes and, when it can tell, the
// table it writes ("" when it cannot). It runs on every statement, so it
// reads only the leading words, except for a WITH, which is rare.
func statementWrites(query string) (bool, string) {
	q := stripLeadingComments(query)
	words := leadingWords(q, 5)
	if len(words) == 0 {
		return false, ""
	}
	at := func(i int) string {
		if i < len(words) {
			return words[i]
		}
		return ""
	}
	table := ""
	switch words[0] {
	case "select", "explain", "values":
		return false, ""
	case "with":
		for _, w := range strings.Fields(strings.ToLower(q)) {
			switch strings.Trim(w, "(),;") {
			case "insert", "update", "delete":
				return true, ""
			}
		}
		return false, ""
	case "insert":
		if at(1) == "into" {
			table = at(2)
		}
	case "update":
		table = at(1)
	case "delete":
		if at(1) == "from" {
			table = at(2)
		}
	}
	table, _, _ = strings.Cut(table, "(")
	return true, strings.Trim(table, "\"")
}

// leadingWords is up to n of q's first whitespace-separated words,
// lowercased.
func leadingWords(q string, n int) []string {
	out := make([]string, 0, n)
	for len(out) < n {
		q = strings.TrimLeft(q, " \t\r\n")
		if q == "" {
			break
		}
		end := strings.IndexAny(q, " \t\r\n")
		if end < 0 {
			end = len(q)
		}
		out = append(out, strings.ToLower(q[:end]))
		q = q[end:]
	}
	return out
}

// stripLeadingComments drops the "--" lines a statement starts with (sqlc
// starts each with "-- name: <Name> :<kind>").
func stripLeadingComments(query string) string {
	for {
		query = strings.TrimLeft(query, " \t\r\n")
		if !strings.HasPrefix(query, "--") {
			return query
		}
		_, rest, ok := strings.Cut(query, "\n")
		if !ok {
			return ""
		}
		query = rest
	}
}
