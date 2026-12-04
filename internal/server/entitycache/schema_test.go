package entitycache

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/appdb"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// notices records the tables the listener heard written, as the cache the
// listener keeps current (appdb.EntityCache).
type notices chan string

func (n notices) Wrote(table string) { n <- table }
func (n notices) Suspend()           {}
func (n notices) Resume()            {}

// listen runs the listener on sqlDB's database until t ends, once it
// listens.
func listen(t *testing.T, sqlDB *sql.DB) notices {
	t.Helper()
	n := make(notices, 64)
	ctx, cancel := context.WithCancel(context.Background())
	listening := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = appdb.ListenEntityCache(ctx, dbtest.URL(t, sqlDB), n, appdb.ListenOptions{
			Listening: func(uint32) { listening <- struct{}{} },
		})
	}()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-listening:
	case <-time.After(30 * time.Second):
		t.Fatal("the listener did not listen")
	}
	return n
}

// TestCachedTablesHaveTriggers holds the schema to Tables: each cached
// table, and no other but sessions, has its statement trigger
// (<table>_cache), and each
// statement that writes it sends a notice naming it.
func TestCachedTablesHaveTriggers(t *testing.T) {
	sqlDB := dbtest.Open(t)
	rows, err := sqlDB.Query(`SELECT c.relname, t.tgname FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid
		WHERE NOT t.tgisinternal AND t.tgname LIKE '%\_cache' ORDER BY 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var tbl, name string
		if err := rows.Scan(&tbl, &name); err != nil {
			t.Fatal(err)
		}
		got = append(got, tbl+" "+name)
	}
	rows.Close()
	// The sessions table notifies too, for the session store, which keeps
	// sessions of its own (migration 00010_session_notices.sql).
	want := []string{"sessions sessions_cache"}
	for _, tbl := range Tables {
		want = append(want, tbl+" "+tbl+"_cache")
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("cache triggers:\n got %v\nwant %v", got, want)
	}

	// Each statement sends a notice: a write the server's own pool never
	// saw is still heard.
	heard := listen(t, sqlDB)
	for _, tbl := range Tables {
		// A row with a value for every column that needs one.
		var cols, vals []string
		crows, err := sqlDB.Query(`SELECT column_name, data_type FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = $1
			  AND is_nullable = 'NO' AND column_default IS NULL AND is_identity = 'NO'
			ORDER BY ordinal_position`, tbl)
		if err != nil {
			t.Fatal(err)
		}
		for crows.Next() {
			var c, typ string
			if err := crows.Scan(&c, &typ); err != nil {
				t.Fatal(err)
			}
			v, ok := checked[tbl+"."+c]
			if !ok {
				v = map[string]string{"text": "'x'", "bigint": "1", "boolean": "false", "bytea": "''::bytea"}[typ]
			}
			cols, vals = append(cols, c), append(vals, v)
		}
		crows.Close()
		if len(cols) == 0 {
			t.Fatalf("%s has no column to write", tbl)
		}
		// The foreign keys' triggers are off for this table, its cache
		// trigger on: the test writes each table on its own.
		mustExec(t, sqlDB, `ALTER TABLE `+tbl+` DISABLE TRIGGER ALL`)
		mustExec(t, sqlDB, `ALTER TABLE `+tbl+` ENABLE TRIGGER `+tbl+`_cache`)
		mustExec(t, sqlDB, `INSERT INTO `+tbl+` (`+strings.Join(cols, ", ")+`) VALUES (`+strings.Join(vals, ", ")+`)`)
		mustExec(t, sqlDB, `UPDATE `+tbl+` SET `+cols[0]+` = `+cols[0])
		mustExec(t, sqlDB, `DELETE FROM `+tbl)
		mustExec(t, sqlDB, `ALTER TABLE `+tbl+` ENABLE TRIGGER ALL`)
		for _, what := range []string{"insert", "update", "delete"} {
			select {
			case got := <-heard:
				if got != tbl {
					t.Errorf("%s's %s: heard %s", tbl, what, got)
				}
			case <-time.After(10 * time.Second):
				t.Errorf("%s's %s sent no notice", tbl, what)
			}
		}
	}
}

// checked are values for columns a CHECK constrains.
var checked = map[string]string{"org_members.role": "'member'", "repo_grants.role": "'read'"}

func mustExec(t *testing.T, sqlDB *sql.DB, query string) {
	t.Helper()
	if _, err := sqlDB.ExecContext(context.Background(), query); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// TestCascadesCoverForeignKeys holds cascades to the schema: every foreign
// key action (a cascade or a SET NULL or SET DEFAULT) that changes a
// cached table when its parent changes is listed, so a write to the parent
// drops the child's values too.
func TestCascadesCoverForeignKeys(t *testing.T) {
	sqlDB := dbtest.Open(t)
	for _, child := range Tables {
		rows, err := sqlDB.Query(`SELECT p.relname, con.confupdtype, con.confdeltype FROM pg_constraint con
			JOIN pg_class c ON c.oid = con.conrelid JOIN pg_class p ON p.oid = con.confrelid
			WHERE con.contype = 'f' AND c.relname = $1`, child)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var parent, onUpdate, onDelete string
			if err := rows.Scan(&parent, &onUpdate, &onDelete); err != nil {
				t.Fatal(err)
			}
			// a is NO ACTION and r RESTRICT; c, n and d (CASCADE, SET
			// NULL, SET DEFAULT) change the child.
			acts := func(a string) bool { return a != "a" && a != "r" }
			if !acts(onUpdate) && !acts(onDelete) {
				continue
			}
			p, ok := tableIndex[parent]
			if !ok {
				t.Errorf("%s follows %s, which is not cached: cache it, or the driver must report the cascade", child, parent)
				continue
			}
			if !cascades[p].has(tableIndex[child]) {
				t.Errorf("a write to %s changes %s (confupdtype %s, confdeltype %s); list it in cascades", parent, child, onUpdate, onDelete)
			}
		}
		rows.Close()
	}
}
