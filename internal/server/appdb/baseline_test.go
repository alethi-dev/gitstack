package appdb

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/alethi-dev/gitstack/internal/server/db/migrations"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

// baselineFile is the app tables' first migration, the schema the other
// migrations build on.
const baselineFile = "00001_app_baseline.sql"

// baselineUp is the baseline's Up section as one script.
func baselineUp() (string, error) {
	b, err := migrations.FS.ReadFile(baselineFile)
	if err != nil {
		return "", err
	}
	_, up, ok := strings.Cut(string(b), "-- +goose Up\n")
	if !ok {
		return "", fmt.Errorf("appdb: %s has no Up section", baselineFile)
	}
	up, _, ok = strings.Cut(up, "-- +goose Down\n")
	if !ok {
		return "", fmt.Errorf("appdb: %s has no Down section", baselineFile)
	}
	return up, nil
}

// TestBaselineTextIsCollateC checks the baseline's every text column sorts
// and compares byte by byte.
func TestBaselineTextIsCollateC(t *testing.T) {
	pg := openBaseline(t)
	rows, err := pg.Query(context.Background(), `
		SELECT c.relname, a.attname, coalesce(co.collname, '')
		FROM pg_attribute a
		JOIN pg_class c ON c.oid = a.attrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_collation co ON co.oid = a.attcollation
		WHERE n.nspname = current_schema() AND c.relkind = 'r' AND c.relname <> 'app_goose_version'
		  AND a.attnum > 0 AND NOT a.attisdropped AND a.attcollation <> 0`)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for rows.Next() {
		var table, col, coll string
		if err := rows.Scan(&table, &col, &coll); err != nil {
			t.Fatal(err)
		}
		n++
		if coll != "C" {
			t.Errorf("%s.%s collates %q, want \"C\"", table, col, coll)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("no text columns found")
	}
}

// TestBaselineRepoSizesFollowRepos: the baseline's trigger carries a
// size row through a rename and drops it with its repo.
func TestBaselineRepoSizesFollowRepos(t *testing.T) {
	ctx := context.Background()
	pg := openBaseline(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pg.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	sizes := func() []string {
		t.Helper()
		rows, err := pg.Query(ctx, `SELECT namespace || '/' || name || '=' || bytes FROM repo_sizes ORDER BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	exec(`INSERT INTO repos (namespace, name, id) VALUES ('acme', 'web', 'r1'), ('acme', 'api', 'r2')`)
	// A stale row under the new name gives way to the renamed repo's.
	exec(`INSERT INTO repo_sizes VALUES ('acme', 'web', 10, 1), ('acme', 'api', 20, 1), ('beta', 'web', 99, 1)`)
	exec(`UPDATE repos SET namespace = 'beta' WHERE name = 'web'`)
	if got, want := sizes(), []string{"acme/api=20", "beta/web=10"}; !slices.Equal(got, want) {
		t.Errorf("after the rename: %v, want %v", got, want)
	}
	exec(`UPDATE repos SET visibility = 'public' WHERE name = 'api'`)
	if got, want := sizes(), []string{"acme/api=20", "beta/web=10"}; !slices.Equal(got, want) {
		t.Errorf("after an update that renames nothing: %v, want %v", got, want)
	}
	exec(`DELETE FROM repos WHERE name = 'api'`)
	if got, want := sizes(), []string{"beta/web=10"}; !slices.Equal(got, want) {
		t.Errorf("after the delete: %v, want %v", got, want)
	}
}

// openBaseline is a fresh Postgres database with the baseline migration
// applied alone.
func openBaseline(t *testing.T) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	up, err := baselineUp()
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, pgtest.Fresh(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, up); err != nil {
		t.Fatalf("apply the baseline: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}
