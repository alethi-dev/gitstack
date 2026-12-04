// Package pgtest gives a test package a Postgres database of its own.
//
// A package that needs Postgres calls Main from its TestMain. Main makes a
// fresh database on the server GITSTACK_TEST_DATABASE_URL names (by
// default the local `mage db up` container), runs the tests against it, and
// drops it afterwards, so packages and worktrees testing at once never see
// each other's rows. When the server is unreachable the package fails with
// the fix instead of skipping: a skipped storage test reads as a pass.
package pgtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// URLEnv names the server tests create their databases on.
const URLEnv = "GITSTACK_TEST_DATABASE_URL"

// DefaultURL is the `mage db up` container (magefiles/db.go).
const DefaultURL = "postgres://gitstack:gitstack@127.0.0.1:5432/gitstack?sslmode=disable"

// dbURL is the package's own database, set by Main.
var dbURL string

// Main creates the package's database, runs m, drops the database and
// exits. Call it from TestMain.
func Main(m *testing.M) {
	os.Exit(Run(func(string) int { return m.Run() }))
}

// Run creates the package's database, calls run with its URL, drops the
// database and returns run's exit code (1, with the fix on stderr, when
// the database cannot be made). It is Main for a TestMain that does more
// around m.Run, such as wiring the database into what the tests run.
func Run(run func(url string) int) int {
	server := Server()
	name := dbName()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	admin, err := pgx.Connect(ctx, server)
	if err != nil {
		cancel()
		fmt.Fprintf(os.Stderr, "pgtest: Postgres at %s is unreachable: %v\n"+
			"  run `mage db up` (the postgres:17 container under Colima docker),\n"+
			"  or point %s at a Postgres server\n", redact(server), err, URLEnv)
		return 1
	}
	sweepLeftovers(ctx, admin, time.Now())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		cancel()
		admin.Close(context.Background())
		fmt.Fprintf(os.Stderr, "pgtest: create database %s: %v\n", name, err)
		return 1
	}
	cancel()
	u, err := url.Parse(server)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pgtest: parse %s: %v\n", URLEnv, err)
		return 1
	}
	u.Path = "/" + name
	dbURL = u.String()

	code := run(dbURL)

	ctx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := admin.Exec(ctx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
		fmt.Fprintf(os.Stderr, "pgtest: drop database %s: %v\n", name, err)
	}
	admin.Close(ctx)
	return code
}

// Create makes a database on the server GITSTACK_TEST_DATABASE_URL names
// (the `mage db up` container by default), named as Run names its own, so
// a leftover one is swept like them: empty, or a copy of the database
// named template (CREATE DATABASE ... TEMPLATE) when template is not "".
// It returns the database's URL and a drop that removes it, connections
// and all. It is for a package's helper that keeps a database of its own
// beside the one Run makes (dbtest's template of the app tables).
func Create(ctx context.Context, template string) (dbURL string, drop func(context.Context) error, err error) {
	server := Server()
	admin, err := pgx.Connect(ctx, server)
	if err != nil {
		return "", nil, fmt.Errorf("pgtest: Postgres at %s is unreachable: %w; run `mage db up` or set %s", redact(server), err, URLEnv)
	}
	defer admin.Close(context.Background())
	name := dbName()
	stmt := "CREATE DATABASE " + pgx.Identifier{name}.Sanitize()
	if template != "" {
		stmt += " TEMPLATE " + pgx.Identifier{template}.Sanitize()
	}
	if _, err := admin.Exec(ctx, stmt); err != nil {
		return "", nil, fmt.Errorf("pgtest: create database %s: %w", name, err)
	}
	u, err := url.Parse(server)
	if err != nil {
		return "", nil, fmt.Errorf("pgtest: parse %s: %w", URLEnv, err)
	}
	u.Path = "/" + name
	drop = func(ctx context.Context) error {
		conn, err := pgx.Connect(ctx, server)
		if err != nil {
			return fmt.Errorf("pgtest: drop database %s: %w", name, err)
		}
		defer conn.Close(context.Background())
		if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			return fmt.Errorf("pgtest: drop database %s: %w", name, err)
		}
		return nil
	}
	return u.String(), drop, nil
}

// Server is the connection string of the server tests make their
// databases on: GITSTACK_TEST_DATABASE_URL, or the `mage db up`
// container.
func Server() string {
	if s := os.Getenv(URLEnv); s != "" {
		return s
	}
	return DefaultURL
}

// Fresh makes one more empty database on the package's server, for a test
// that needs a database no other test has touched (a fresh install), and
// drops it when the test ends. It returns the database's URL.
func Fresh(t testing.TB) string {
	t.Helper()
	if dbURL == "" {
		t.Fatal("pgtest: no database; call pgtest.Main(m) from the package's TestMain")
	}
	return scratchDB(t)
}

// Standalone makes an empty database on the server GITSTACK_TEST_DATABASE_URL
// names (the `mage db up` container by default) for a test whose package
// does not run Main, such as an end-to-end test that hands the database
// to a server it starts, and drops it when the test ends. It returns the
// database's URL. An unreachable server fails the test with the fix.
func Standalone(t testing.TB) string {
	t.Helper()
	return scratchDB(t)
}

// scratchDB makes an empty database with Create and drops it when the
// test ends. It returns the database's URL.
func scratchDB(t testing.TB) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	u, drop, err := Create(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := drop(ctx); err != nil {
			t.Error(err)
		}
	})
	return u
}

// Clone makes a copy of the database at src, as it is now, on the same
// server (CREATE DATABASE ... TEMPLATE), and drops it when the test ends.
// It ends every other session on src first, since Postgres copies only a
// database nobody is connected to; the test's own pools on src must be
// closed before the call. A test that "restores" a database to an earlier
// point opens the copy. It returns the copy's URL.
func Clone(t testing.TB, src string) string {
	t.Helper()
	su, err := url.Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	srcName := strings.TrimPrefix(su.Path, "/")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	au := *su
	au.Path = "/postgres"
	admin, err := pgx.Connect(ctx, au.String())
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	if _, err := admin.Exec(ctx,
		`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, srcName); err != nil {
		t.Fatalf("pgtest: end the sessions on %s: %v", srcName, err)
	}
	name := dbName()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()+" TEMPLATE "+pgx.Identifier{srcName}.Sanitize()); err != nil {
		t.Fatalf("pgtest: copy database %s: %v", srcName, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		conn, err := pgx.Connect(ctx, au.String())
		if err != nil {
			t.Errorf("pgtest: drop database %s: %v", name, err)
			return
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Errorf("pgtest: drop database %s: %v", name, err)
		}
	})
	cu := *su
	cu.Path = "/" + name
	return cu.String()
}

// URL is the connection string of the package's database. It fails the
// test when the package's TestMain does not run Main.
func URL(t testing.TB) string {
	t.Helper()
	if dbURL == "" {
		t.Fatal("pgtest: no database; call pgtest.Main(m) from the package's TestMain")
	}
	return dbURL
}

var unsafeChars = regexp.MustCompile(`[^a-z0-9_]+`)

// dbName is gst_<package>_t<unix seconds>_<random>: the package name makes
// a leftover database (a test binary killed before its drop) easy to
// trace, and the time lets sweepLeftovers judge its age.
func dbName() string {
	pkg := strings.TrimSuffix(filepath.Base(os.Args[0]), ".test")
	pkg = unsafeChars.ReplaceAllString(strings.ToLower(pkg), "_")
	if len(pkg) > 30 {
		pkg = pkg[:30]
	}
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return "gst_" + pkg + "_t" + strconv.FormatInt(time.Now().Unix(), 10) + "_" + hex.EncodeToString(b[:])
}

// leftoverAge is how old a test database must be before sweepLeftovers
// drops it: no test binary runs for a day.
const leftoverAge = 24 * time.Hour

// stampedName is a dbName with its creation time.
var stampedName = regexp.MustCompile(`^gst_[a-z0-9_]*_t([0-9]{9,11})_[0-9a-f]{8}$`)

// sweepLeftovers drops the test databases (gst_*) on the server that are
// older than leftoverAge: the ones a test binary killed before its own
// drop left behind. A name made by dbName carries its creation time; an
// older name's age is read from its folder's last change, which needs a
// superuser (as the mage db up container's user is) and is skipped
// otherwise. A database in use is never dropped (DROP DATABASE without
// FORCE refuses one). Best effort: a failure is logged and the run goes on.
// It never touches a database whose name does not start gst_.
func sweepLeftovers(ctx context.Context, admin *pgx.Conn, now time.Time) {
	dbs, err := listTestDBs(ctx, admin, `SELECT datname, (pg_stat_file('base/' || oid)).modification
		FROM pg_database WHERE datname LIKE 'gst\_%' AND datname <> current_database()`)
	if err != nil {
		// Without the privilege to stat folders, judge by the name alone.
		dbs, err = listTestDBs(ctx, admin, `SELECT datname, NULL::timestamptz
			FROM pg_database WHERE datname LIKE 'gst\_%' AND datname <> current_database()`)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "pgtest: list leftover test databases: %v\n", err)
		return
	}
	for _, d := range dbs {
		if !strings.HasPrefix(d.name, "gst_") {
			continue
		}
		created, ok := time.Time{}, false
		if m := stampedName.FindStringSubmatch(d.name); m != nil {
			secs, _ := strconv.ParseInt(m[1], 10, 64)
			created, ok = time.Unix(secs, 0), true
		} else if d.changed != nil {
			created, ok = *d.changed, true
		}
		if !ok || now.Sub(created) < leftoverAge {
			continue
		}
		if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{d.name}.Sanitize()); err != nil {
			fmt.Fprintf(os.Stderr, "pgtest: drop leftover test database %s: %v\n", d.name, err)
			continue
		}
		fmt.Fprintf(os.Stderr, "pgtest: dropped leftover test database %s (from %s)\n", d.name, created.UTC().Format(time.RFC3339))
	}
}

// testDB is one row of listTestDBs: a database's name and, when known, the
// last change to its folder.
type testDB struct {
	name    string
	changed *time.Time
}

func listTestDBs(ctx context.Context, admin *pgx.Conn, query string) ([]testDB, error) {
	rows, err := admin.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (testDB, error) {
		var d testDB
		return d, r.Scan(&d.name, &d.changed)
	})
}

// redact drops the password from a connection URL for printing.
func redact(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	if _, ok := u.User.Password(); ok {
		u.User = url.UserPassword(u.User.Username(), "xxx")
	}
	return u.String()
}

// Exec runs one statement on the database at dbURL and returns how many
// rows it touched. For tests that set up a state no API makes, such as a
// row that has aged.
func Exec(t testing.TB, dbURL, sql string, args ...any) int64 {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("pgtest: exec: %v", err)
	}
	defer conn.Close(ctx)
	tag, err := conn.Exec(ctx, sql, args...)
	if err != nil {
		t.Fatalf("pgtest: exec: %v", err)
	}
	return tag.RowsAffected()
}

// Dump returns every row of every table in the database at dbURL's public
// schema, each table sorted, as text: two dumps are equal exactly when no
// row changed between them. For tests that prove a view changes nothing.
func Dump(t testing.TB, dbURL string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("pgtest: dump: %v", err)
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, `SELECT tablename FROM pg_tables WHERE schemaname = 'public' ORDER BY tablename`)
	if err != nil {
		t.Fatalf("pgtest: dump: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("pgtest: dump: %v", err)
	}
	var b strings.Builder
	for _, table := range tables {
		fmt.Fprintf(&b, "== %s\n", table)
		rows, err := conn.Query(ctx, "SELECT t::text FROM "+pgx.Identifier{table}.Sanitize()+" t ORDER BY 1")
		if err != nil {
			t.Fatalf("pgtest: dump %s: %v", table, err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("pgtest: dump %s: %v", table, err)
		}
		for _, l := range lines {
			b.WriteString(l + "\n")
		}
	}
	return b.String()
}

// ForgetRepos deletes every row the database at dbURL keeps for the
// repos with the given ids: the rows of each public table with a repo_id
// column, repo_state's last (the other ref tables refer to it). It is for
// a test whose repos have fixed ids (repotest.ID), so the next test that
// makes the same repo starts from no rows. It never touches another
// repo's rows.
func ForgetRepos(t testing.TB, dbURL string, ids []string) {
	t.Helper()
	if len(ids) == 0 {
		return
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Errorf("pgtest: forget repos: %v", err)
		return
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, `SELECT table_name FROM information_schema.columns
		WHERE table_schema = 'public' AND column_name = 'repo_id'
		AND table_name IN (SELECT tablename FROM pg_tables WHERE schemaname = 'public')
		ORDER BY table_name = 'repo_state', table_name`)
	if err != nil {
		t.Errorf("pgtest: forget repos: %v", err)
		return
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Errorf("pgtest: forget repos: %v", err)
		return
	}
	for _, table := range tables {
		if _, err := conn.Exec(ctx, "DELETE FROM "+pgx.Identifier{table}.Sanitize()+" WHERE repo_id = ANY($1)", ids); err != nil {
			t.Errorf("pgtest: forget repos in %s: %v", table, err)
		}
	}
}
