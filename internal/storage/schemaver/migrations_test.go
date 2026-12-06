package schemaver

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// migrationSet is one of the goose migration sets on the database, each
// with its own version table.
type migrationSet struct {
	// dir is the set's migrations folder, from the repo root.
	dir string
	// lastUnmarked is the newest version from before the contract marker
	// existed. The destructive lint skips it and every version below; never
	// raise it to let a new migration through.
	lastUnmarked int64
}

// migrationSets are the app tables', review data's and the ref store's
// migrations. TestMigrationSetsListed keeps the list whole.
var migrationSets = []migrationSet{
	{dir: "internal/server/db/migrations", lastUnmarked: 46},
	{dir: "internal/server/review/reviewdb/migrations", lastUnmarked: 9},
	{dir: "internal/storage/refstore/migrations", lastUnmarked: 19},
}

// repoRoot is the repo's root from this package's folder, where go test
// runs its tests.
const repoRoot = "../../.."

// TestMigrationsRollbackSafe is the destructive migration lint
// (docs/operations/production.md, "Schema changes: expand, then
// contract"). The hosted service rolls back by deploying an older build
// over the newer schema, so a migration may only add what the build
// before it does not know. One that drops, renames or tightens something
// breaks that build's queries; it must carry a contract marker in its
// header naming the review that stopped using what it removes, which
// deploys first:
//
//	-- contract: R5101 stopped reading repos.checks_gate_kept
func TestMigrationsRollbackSafe(t *testing.T) {
	for _, set := range migrationSets {
		files := readSet(t, set.dir)
		for _, f := range files {
			if f.version <= set.lastUnmarked {
				continue
			}
			header, up := splitMigration(f.body)
			found := destructiveStatements(up)
			if len(found) == 0 {
				continue
			}
			if contractMarkerRE.MatchString(header) {
				continue
			}
			for _, d := range found {
				t.Errorf("%s/%s: %s breaks the build before it on a rollback: stop using it in a review that deploys first, then add `-- contract: R<that review>` to this migration's header", set.dir, f.name, d)
			}
		}
	}
}

// TestMigrationVersionsUnique fails a set where two migrations share a
// version, such as two stacks that each added the next number. goose
// refuses such a set when the server starts.
func TestMigrationVersionsUnique(t *testing.T) {
	for _, set := range migrationSets {
		seen := map[int64]string{}
		for v, name := range goMigrations(t, filepath.Dir(set.dir)) {
			seen[v] = name
		}
		for _, f := range readSet(t, set.dir) {
			if other, ok := seen[f.version]; ok {
				t.Errorf("%s: %s and %s are both version %d: renumber the newer one after the set's highest", set.dir, other, f.name, f.version)
				continue
			}
			seen[f.version] = f.name
		}
	}
}

// TestMigrationSetsListed fails when a folder of goose migrations is
// missing from migrationSets, so a new set is linted too.
func TestMigrationSetsListed(t *testing.T) {
	listed := map[string]bool{}
	for _, set := range migrationSets {
		listed[set.dir] = true
	}
	for _, top := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, top), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".sql") {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if !gooseUpRE.Match(b) {
				return nil
			}
			dir, err := filepath.Rel(repoRoot, filepath.Dir(path))
			if err != nil {
				return err
			}
			if dir = filepath.ToSlash(dir); !listed[dir] {
				t.Errorf("%s holds goose migrations but is not in migrationSets", dir)
				listed[dir] = true
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestDestructiveStatements(t *testing.T) {
	for _, tc := range []struct {
		sql  string
		want string
	}{
		{"CREATE TABLE t (a text COLLATE \"C\" NOT NULL);", ""},
		{"ALTER TABLE t ADD COLUMN a bigint NOT NULL DEFAULT 0;", ""},
		{"ALTER TABLE t ADD COLUMN a bigint;", ""},
		{"ALTER TABLE t ADD COLUMN IF NOT EXISTS a bigint NOT NULL DEFAULT 0, ADD b text;", ""},
		{"ALTER TABLE t ADD CONSTRAINT c CHECK (a IS NOT NULL);", ""},
		{"ALTER TABLE t ADD COLUMN id bigint NOT NULL GENERATED ALWAYS AS IDENTITY;", ""},
		{"ALTER TABLE t ALTER COLUMN a DROP NOT NULL, ALTER COLUMN b SET DEFAULT 1;", ""},
		{"ALTER TABLE t DROP CONSTRAINT c;", ""},
		{"DROP INDEX t_a;", ""},
		{"-- DROP TABLE t;\nINSERT INTO t VALUES ('DROP TABLE t; RENAME');", ""},
		{"DROP TABLE t;", "DROP TABLE"},
		{"drop table if exists t;", "DROP TABLE"},
		{"ALTER TABLE t DROP COLUMN a;", "DROP COLUMN"},
		{"ALTER TABLE ONLY t DROP IF EXISTS a;", "DROP COLUMN"},
		{"ALTER TABLE t RENAME TO u;", "RENAME"},
		{"ALTER TABLE t RENAME COLUMN a TO b;", "RENAME"},
		{"ALTER INDEX t_a RENAME TO t_b;", "RENAME"},
		{"ALTER TABLE t ALTER COLUMN a TYPE bigint;", "ALTER COLUMN ... TYPE"},
		{"ALTER TABLE t ALTER a SET DATA TYPE bigint USING a::bigint;", "ALTER COLUMN ... TYPE"},
		{"ALTER TABLE t ALTER COLUMN a SET NOT NULL;", "SET NOT NULL"},
		{"ALTER TABLE t ADD COLUMN a bigint NOT NULL;", "ADD COLUMN ... NOT NULL with no DEFAULT"},
		{"ALTER TABLE t ADD COLUMN a bigint DEFAULT 0, ADD COLUMN b text NOT NULL;", "ADD COLUMN ... NOT NULL with no DEFAULT"},
		{"ALTER TABLE t\n    DROP COLUMN a,\n    DROP COLUMN b;", "DROP COLUMN; DROP COLUMN"},
		{"DO $$ BEGIN EXECUTE 'x'; ALTER TABLE t DROP COLUMN a; END $$;", "DROP COLUMN"},
	} {
		if got := strings.Join(destructiveStatements(tc.sql), "; "); got != tc.want {
			t.Errorf("destructiveStatements(%q) = %q, want %q", tc.sql, got, tc.want)
		}
	}
}

func TestSplitMigrationAndMarker(t *testing.T) {
	body := "-- Drops x.\n-- contract: R12 stopped reading it\n\n-- +goose Up\nDROP TABLE x;\n\n-- +goose Down\nCREATE TABLE x (a bigint);\n"
	header, up := splitMigration(body)
	if !contractMarkerRE.MatchString(header) {
		t.Errorf("marker not found in header %q", header)
	}
	if got := destructiveStatements(up); len(got) != 1 {
		t.Errorf("up section %q: got %v, want one DROP TABLE (the Down section is not read)", up, got)
	}
	for _, bad := range []string{"-- contract: none", "-- contract:R", "-- contract: 5101", "--- contract: R1x"} {
		if contractMarkerRE.MatchString(bad) {
			t.Errorf("%q passed as a contract marker", bad)
		}
	}
	// A marker below the Up line is not in the header.
	header, _ = splitMigration("-- +goose Up\n-- contract: R12\nDROP TABLE x;\n")
	if contractMarkerRE.MatchString(header) {
		t.Errorf("a marker after -- +goose Up counted")
	}
}

var (
	gooseUpRE   = regexp.MustCompile(`(?m)^--\s*\+goose\s+Up\b`)
	gooseDownRE = regexp.MustCompile(`(?m)^--\s*\+goose\s+Down\b`)
	// contractMarkerRE is the header line that lets a destructive migration
	// through: the review that stopped using what it removes.
	contractMarkerRE = regexp.MustCompile(`(?m)^--\s*contract:\s*R\d+\b`)
	// fileRE is goose's migration file name: the version, then a name.
	fileRE = regexp.MustCompile(`^(\d+)_[^/]+\.sql$`)
	// goMigrationRE is a goose migration written in Go, numbered among the
	// SQL files (reviewdb's 00004).
	goMigrationRE = regexp.MustCompile(`goose\.NewGoMigration\(\s*(\d+)\s*,`)
	// skipSQLRE is what the lint does not read: comments and string
	// literals. Dollar-quoted bodies are read: a DO block can drop too.
	skipSQLRE = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/|'(?:[^']|'')*'`)
	spaceRE   = regexp.MustCompile(`\s+`)
)

type migrationFile struct {
	name    string
	version int64
	body    string
}

// readSet reads every migration in dir (from the repo root), failing the
// test on a file goose would not take.
func readSet(t *testing.T, dir string) []migrationFile {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(repoRoot, dir))
	if err != nil {
		t.Fatal(err)
	}
	var out []migrationFile
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		m := fileRE.FindStringSubmatch(e.Name())
		if m == nil {
			t.Errorf("%s/%s: name it <version>_<name>.sql", dir, e.Name())
			continue
		}
		v, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			t.Errorf("%s/%s: %v", dir, e.Name(), err)
			continue
		}
		b, err := os.ReadFile(filepath.Join(repoRoot, dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, migrationFile{name: e.Name(), version: v, body: string(b)})
	}
	if len(out) == 0 {
		t.Fatalf("%s: no migrations found", dir)
	}
	return out
}

// goMigrations is the version of each goose Go migration declared in the
// package at dir, with the file that declares it.
func goMigrations(t *testing.T, dir string) map[int64]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(repoRoot, dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[int64]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range goMigrationRE.FindAllSubmatch(b, -1) {
			v, err := strconv.ParseInt(string(m[1]), 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			out[v] = fmt.Sprintf("the Go migration in %s", filepath.Base(f))
		}
	}
	return out
}

// splitMigration returns a migration's header, the text before its
// -- +goose Up line, and its Up section, up to -- +goose Down.
func splitMigration(body string) (header, up string) {
	loc := gooseUpRE.FindStringIndex(body)
	if loc == nil {
		return body, ""
	}
	header, up = body[:loc[0]], body[loc[1]:]
	if d := gooseDownRE.FindStringIndex(up); d != nil {
		up = up[:d[0]]
	}
	return header, up
}

// destructiveStatements names each change in the SQL script up that an
// older build's queries may break on: a dropped or renamed table, column
// or index, a changed column type, and a column that newly refuses NULL
// with no default to fill it.
func destructiveStatements(up string) []string {
	script := skipSQLRE.ReplaceAllString(up, " ")
	var out []string
	for _, stmt := range strings.Split(script, ";") {
		stmt = strings.ToUpper(strings.TrimSpace(spaceRE.ReplaceAllString(stmt, " ")))
		// A DO block's statements run inside its body.
		if i := strings.Index(stmt, "$$"); i >= 0 {
			stmt = strings.TrimSpace(strings.Trim(stmt[i:], "$ "))
			stmt = strings.TrimPrefix(stmt, "BEGIN ")
		}
		switch {
		case dropTableRE.MatchString(stmt):
			out = append(out, "DROP TABLE")
		case alterTableRE.MatchString(stmt):
			out = append(out, alterTableActions(alterTableRE.ReplaceAllString(stmt, ""))...)
		case alterRenameRE.MatchString(stmt):
			out = append(out, "RENAME")
		}
	}
	return out
}

var (
	dropTableRE   = regexp.MustCompile(`^DROP TABLE\b`)
	alterTableRE  = regexp.MustCompile(`^ALTER TABLE (IF EXISTS )?(ONLY )?\S+( \*)? `)
	alterRenameRE = regexp.MustCompile(`^ALTER (INDEX|SEQUENCE|VIEW|MATERIALIZED VIEW|TYPE)\b.* RENAME\b`)

	renameActionRE  = regexp.MustCompile(`^RENAME\b`)
	dropColumnRE    = regexp.MustCompile(`^DROP (COLUMN )?(IF EXISTS )?\S+`)
	dropOtherRE     = regexp.MustCompile(`^DROP (CONSTRAINT|EXPRESSION)\b`)
	typeChangeRE    = regexp.MustCompile(`^ALTER (COLUMN )?\S+ (SET DATA )?TYPE\b`)
	setNotNullRE    = regexp.MustCompile(`^ALTER (COLUMN )?\S+ SET NOT NULL\b`)
	addColumnRE     = regexp.MustCompile(`^ADD (COLUMN )?(IF NOT EXISTS )?\S+`)
	addOtherRE      = regexp.MustCompile(`^ADD (CONSTRAINT|PRIMARY|UNIQUE|FOREIGN|CHECK|EXCLUDE)\b`)
	notNullRE       = regexp.MustCompile(`\bNOT NULL\b`)
	columnFilledRE  = regexp.MustCompile(`\b(DEFAULT|GENERATED|SERIAL|BIGSERIAL|SMALLSERIAL)\b`)
	topLevelCommaRE = regexp.MustCompile(`[(),]`)
)

// alterTableActions names the destructive actions among the
// comma-separated actions of one ALTER TABLE.
func alterTableActions(actions string) []string {
	var out []string
	for _, a := range splitTopLevel(actions) {
		a = strings.TrimSpace(a)
		switch {
		case renameActionRE.MatchString(a):
			out = append(out, "RENAME")
		case dropOtherRE.MatchString(a):
		case dropColumnRE.MatchString(a):
			out = append(out, "DROP COLUMN")
		case typeChangeRE.MatchString(a):
			out = append(out, "ALTER COLUMN ... TYPE")
		case setNotNullRE.MatchString(a):
			out = append(out, "SET NOT NULL")
		case addOtherRE.MatchString(a):
		case addColumnRE.MatchString(a):
			if notNullRE.MatchString(a) && !columnFilledRE.MatchString(a) {
				out = append(out, "ADD COLUMN ... NOT NULL with no DEFAULT")
			}
		}
	}
	return out
}

// splitTopLevel splits s at the commas outside parentheses.
func splitTopLevel(s string) []string {
	var out []string
	depth, start := 0, 0
	for _, loc := range topLevelCommaRE.FindAllStringIndex(s, -1) {
		switch s[loc[0]] {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[start:loc[0]])
				start = loc[1]
			}
		}
	}
	return append(out, s[start:])
}
