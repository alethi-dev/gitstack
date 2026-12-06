package pgtest

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestMain(m *testing.M) { Main(m) }

// The package database exists, is empty, and is this package's own.
func TestURLIsAFreshDatabase(t *testing.T) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var name string
	var tables int
	if err := conn.QueryRow(ctx, `SELECT current_database(),
		(SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public')`).Scan(&name, &tables); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(name, "gst_pgtest_") {
		t.Fatalf("database %q, want gst_pgtest_<random>", name)
	}
	if tables != 0 {
		t.Fatalf("fresh database has %d tables", tables)
	}
}

// Fresh gives another empty database, not the package's.
func TestFresh(t *testing.T) {
	ctx := context.Background()
	u := Fresh(t)
	if u == URL(t) {
		t.Fatal("Fresh returned the package database")
	}
	conn, err := pgx.Connect(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `CREATE TABLE t (x int)`); err != nil {
		t.Fatal(err)
	}
}

func TestRedactHidesThePassword(t *testing.T) {
	if got := redact("postgres://u:secret@h:5432/db"); strings.Contains(got, "secret") {
		t.Fatalf("redact kept the password: %s", got)
	}
}

// The sweep drops gst_ databases older than a day (by the time in their
// name), keeps newer ones and one still in use, and never touches a
// database whose name does not start gst_.
func TestSweepLeftovers(t *testing.T) {
	ctx := context.Background()
	server := os.Getenv(URLEnv)
	if server == "" {
		server = DefaultURL
	}
	admin, err := pgx.Connect(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	dropForeignLeftovers(t, admin)
	now := time.Now()
	stamp := func(prefix string, at time.Time) string {
		return fmt.Sprintf("%s_t%d_%08x", prefix, at.Unix(), rand.Uint32())
	}
	old := stamp("gst_sweeptest", now.Add(-48*time.Hour))
	busy := stamp("gst_sweeptest", now.Add(-48*time.Hour))
	fresh := stamp("gst_sweeptest", now.Add(-time.Hour))
	foreign := stamp("notgst_sweeptest", now.Add(-48*time.Hour))
	for _, name := range []string{old, busy, fresh, foreign} {
		if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
		})
	}
	u, err := url.Parse(server)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + busy
	holder, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	sweepLeftovers(ctx, admin, now)
	holder.Close(ctx)

	exists := func(name string) bool {
		var n int
		if err := admin.QueryRow(ctx, `SELECT count(*) FROM pg_database WHERE datname = $1`, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	if exists(old) {
		t.Error("an old leftover survived the sweep")
	}
	for _, name := range []string{busy, fresh, foreign} {
		if !exists(name) {
			t.Errorf("the sweep dropped %s", name)
		}
	}
}

// dropForeignLeftovers drops the notgst_sweeptest_ databases earlier runs
// of TestSweepLeftovers left when they were killed before their cleanup:
// the sweep must never touch them, so nothing else ever would. One made in
// the last hour may be a concurrent run's (another worktree's), so only
// older ones go, judged by the folder's last change, which needs a
// superuser (as mage db up's and CI's users are); without one this does
// nothing.
func dropForeignLeftovers(t *testing.T, admin *pgx.Conn) {
	ctx := context.Background()
	rows, err := admin.Query(ctx, `SELECT datname FROM pg_database
		WHERE datname LIKE 'notgst\_sweeptest\_%'
		AND (pg_stat_file('base/' || oid)).modification < now() - interval '1 hour'`)
	if err != nil {
		t.Logf("skip dropping old foreign leftovers: %v", err)
		return
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Logf("skip dropping old foreign leftovers: %v", err)
		return
	}
	for _, name := range names {
		if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()); err != nil {
			t.Logf("drop foreign leftover %s: %v", name, err)
		}
	}
}

// dbName stamps its creation time, which the sweep reads back.
func TestDBNameCarriesItsTime(t *testing.T) {
	name := dbName()
	m := stampedName.FindStringSubmatch(name)
	if m == nil || len(name) > 63 {
		t.Fatalf("dbName = %q: not a stamped name of at most 63 bytes", name)
	}
}

// ForgetRepos deletes the named repos' rows from every table with a
// repo_id column, repo_state last, and leaves other repos' rows and
// tables without the column alone.
func TestForgetRepos(t *testing.T) {
	u := Fresh(t)
	Exec(t, u, `CREATE TABLE repo_state (repo_id text PRIMARY KEY)`)
	Exec(t, u, `CREATE TABLE repo_refs (repo_id text NOT NULL REFERENCES repo_state (repo_id), name text)`)
	Exec(t, u, `CREATE TABLE other (x text)`)
	Exec(t, u, `INSERT INTO repo_state VALUES ('a'), ('b')`)
	Exec(t, u, `INSERT INTO repo_refs VALUES ('a', 'main'), ('b', 'main')`)
	Exec(t, u, `INSERT INTO other VALUES ('a')`)
	ForgetRepos(t, u, []string{"a"})
	if n := Exec(t, u, `SELECT 1 FROM repo_state WHERE repo_id = 'a' UNION ALL SELECT 1 FROM repo_refs WHERE repo_id = 'a'`); n != 0 {
		t.Fatalf("%d rows of a are left", n)
	}
	if n := Exec(t, u, `SELECT 1 FROM repo_refs WHERE repo_id = 'b'`); n != 1 {
		t.Fatalf("b's rows: %d, want 1", n)
	}
	if n := Exec(t, u, `SELECT 1 FROM other`); n != 1 {
		t.Fatalf("a table without repo_id lost rows: %d left", n)
	}
}
