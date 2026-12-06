//go:build mage

package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestShaFromVersion(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"0.22.0+2026.12.06.bfcf6e9", "bfcf6e9"},
		{"1.0.0+build.0123456789abcdef0123456789abcdef01234567", "0123456789abcdef0123456789abcdef01234567"},
	} {
		got, err := shaFromVersion(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("shaFromVersion(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "0.22.0", "dev", "0.22.0+2026.12.06", "0.22.0+2026.12.06.XYZ1234"} {
		if got, err := shaFromVersion(bad); err == nil {
			t.Errorf("shaFromVersion(%q) = %q, want an error", bad, got)
		}
	}
}

// writeTestFiles writes each path (relative to root) with its body.
func writeTestFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, body := range files {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestIntegrationTestsMatchesTheRunRegex(t *testing.T) {
	tree := t.TempDir()
	writeTestFiles(t, tree, map[string]string{
		"test/integration/a_test.go": "func TestMain(m *testing.M) {}\nfunc TestPushA(t *testing.T) {}\nfunc TestLand(t *testing.T) {}\nfunc helper(t *testing.T) {}\n",
		"test/integration/b_test.go": "func TestPushB(t *testing.T) {}\n",
	})
	got, err := integrationTests(tree, "^TestPush")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"TestPushA", "TestPushB"}; !reflect.DeepEqual(got, want) {
		t.Errorf("integrationTests = %v, want %v", got, want)
	}
	if got, _ := integrationTests(tree, "^TestNothing$"); len(got) != 0 {
		t.Errorf("a run matching nothing listed %v", got)
	}
	if _, err := integrationTests(tree, "("); err == nil {
		t.Error("a bad regex passed")
	}
}

func TestOverlayMigrationsReplacesTheOldSets(t *testing.T) {
	root, tree := t.TempDir(), t.TempDir()
	app, review, refs := compatMigrationDirs[0], compatMigrationDirs[1], compatMigrationDirs[2]
	writeTestFiles(t, root, map[string]string{
		app + "/00001_base.sql":    "new base",
		app + "/00002_add.sql":     "added",
		review + "/00001_base.sql": "review base",
		refs + "/00001_base.sql":   "refs base",
		refs + "/00002_drop.sql":   "refs drop",
		app + "/embed.go":          "package migrations // new",
	})
	writeTestFiles(t, tree, map[string]string{
		app + "/00001_base.sql":    "old base",
		app + "/00099_newer.sql":   "only in the old tree",
		app + "/embed.go":          "package migrations // old",
		review + "/00001_base.sql": "review base",
		refs + "/00001_base.sql":   "refs base",
	})
	added, kept, err := overlayMigrations(root, tree)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{app + "/00002_add.sql", refs + "/00002_drop.sql"}; !reflect.DeepEqual(added, want) {
		t.Errorf("added = %v, want %v", added, want)
	}
	if want := []string{app + "/00099_newer.sql"}; !reflect.DeepEqual(kept, want) {
		t.Errorf("kept = %v, want %v", kept, want)
	}
	read := func(p string) string {
		b, err := os.ReadFile(filepath.Join(tree, p))
		if err != nil {
			return "<missing>"
		}
		return string(b)
	}
	for p, want := range map[string]string{
		app + "/00001_base.sql":  "new base",
		app + "/00002_add.sql":   "added",
		app + "/00099_newer.sql": "only in the old tree",
		app + "/embed.go":        "package migrations // old",
		refs + "/00002_drop.sql": "refs drop",
	} {
		if got := read(p); got != want {
			t.Errorf("%s = %q, want %q", p, got, want)
		}
	}
}

func TestOverlayMigrationsRefusesAnOldTreeWithoutASet(t *testing.T) {
	root, tree := t.TempDir(), t.TempDir()
	for _, d := range compatMigrationDirs {
		writeTestFiles(t, root, map[string]string{d + "/00001_base.sql": "x"})
	}
	writeTestFiles(t, tree, map[string]string{compatMigrationDirs[0] + "/00001_base.sql": "x"})
	if _, _, err := overlayMigrations(root, tree); err == nil || !strings.Contains(err.Error(), compatMigrationDirs[1]) {
		t.Errorf("overlayMigrations = %v, want an error naming %s", err, compatMigrationDirs[1])
	}
}

func TestOverlayMigrationsRefusesASharedVersion(t *testing.T) {
	root, tree := t.TempDir(), t.TempDir()
	for _, d := range compatMigrationDirs {
		writeTestFiles(t, root, map[string]string{d + "/00001_base.sql": "x"})
		writeTestFiles(t, tree, map[string]string{d + "/00001_base.sql": "x"})
	}
	app := compatMigrationDirs[0]
	writeTestFiles(t, root, map[string]string{app + "/00002_mine.sql": "x"})
	writeTestFiles(t, tree, map[string]string{app + "/00002_theirs.sql": "x"})
	if _, _, err := overlayMigrations(root, tree); err == nil || !strings.Contains(err.Error(), "share a version") {
		t.Errorf("overlayMigrations = %v, want a shared version refused", err)
	}
}

func TestCheckGoMigrationsRefusesOneTheOldBuildLacks(t *testing.T) {
	root, tree := t.TempDir(), t.TempDir()
	pkg := filepath.Dir(compatMigrationDirs[1])
	writeTestFiles(t, tree, map[string]string{pkg + "/reviewdb.go": "goose.NewGoMigration(4, &goose.GoFunc{}, nil)"})
	writeTestFiles(t, root, map[string]string{pkg + "/reviewdb.go": "goose.NewGoMigration(4, &goose.GoFunc{}, nil)"})
	if err := checkGoMigrations(root, tree); err != nil {
		t.Errorf("the same Go migrations: %v", err)
	}
	writeTestFiles(t, root, map[string]string{pkg + "/more.go": "goose.NewGoMigration( 12 , f, nil)"})
	if err := checkGoMigrations(root, tree); err == nil || !strings.Contains(err.Error(), "version 12") {
		t.Errorf("a new Go migration: %v, want an error naming version 12", err)
	}
}
