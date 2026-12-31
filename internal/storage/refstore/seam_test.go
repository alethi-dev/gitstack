package refstore

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var (
	// tableSQL is SQL naming one of the four tables.
	tableSQL = regexp.MustCompile(`(?is)\b(from|into|update|join|table)\s+(repo_state|repo_refs|repo_packs|repo_push_pending|repo_ref_anomalies|repo_pack_sweeps|storage_binding|repo_pack_uploads|repo_purged|repo_checks|repo_shadow|storage_guard|storage_schedule|repo_stores)\b`)
	// refRowWrite is SQL that writes ref rows.
	refRowWrite = regexp.MustCompile(`(?is)\b(insert\s+into|update|delete\s+from)\s+repo_refs\b`)
)

// refRowWriters are the only files whose SQL may write repo_refs: Commit
// (rule 3), tombstone cleanup, which drops rows that are already deletes,
// and purge, which drops every row of a repo deleted 30 days ago. Paths
// are relative to the module root.
var refRowWriters = map[string]bool{
	"internal/storage/refstore/commit.go":     true,
	"internal/storage/refstore/tombstones.go": true,
	"internal/storage/refstore/purge.go":      true,
}

// TestOnlyCommitWritesRefRows is the lint half the depguard rule cannot
// do: depguard keeps the Postgres driver inside this package, and this
// test keeps the ref tables' SQL inside it and ref-row writes inside
// Commit (design: Encapsulation, "Rules that keep the seams real"). It
// reads every string literal in every non-test Go file of the module.
func TestOnlyCommitWritesRefRows(t *testing.T) {
	t.Parallel()
	// WalkDir does not follow a symlinked root, so a checkout reached
	// through a symlink is resolved first.
	root, err := filepath.EvalSymlinks(moduleRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var checked int
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "testdata" || name == "dev") {
				return filepath.SkipDir
			}
			// magefiles is a module of its own.
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil && path != root {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		checked++
		inRefstore := strings.HasPrefix(rel, "internal/storage/refstore/")
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			pos := fset.Position(lit.Pos())
			if !inRefstore && tableSQL.MatchString(s) {
				t.Errorf("%s:%d: SQL on a storage table outside internal/storage/refstore: %q", rel, pos.Line, tableSQL.FindString(s))
			}
			if inRefstore && !refRowWriters[rel] && refRowWrite.MatchString(s) {
				t.Errorf("%s:%d: writes ref rows outside refstore.Commit: %q", rel, pos.Line, refRowWrite.FindString(s))
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 100 {
		t.Fatalf("checked only %d files under %s; the walk is broken", checked, root)
	}
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test")
		}
		dir = parent
	}
}
