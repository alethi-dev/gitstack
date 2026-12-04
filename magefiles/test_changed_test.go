//go:build mage

package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestPackagesForFiles(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{
		"main.go",
		"internal/a/a.go",
		"internal/a/sub/sub.go",
		"internal/a/testdata/fixture.go",
		"changelog/changelog.go",
		"ui/embed.go",
	} {
		p := filepath.Join(root, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("package x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pkgs, notes := packagesForFiles(root, []string{
		"internal/a/a.go",
		"internal/a/a_test.go",                 // same package once
		"internal/a/testdata/golden.txt",       // testdata belongs to its package
		"internal/a/testdata/fixture.go",       // even a .go fixture there
		"internal/a/sub/gone.go",               // a deleted file in a live package
		"internal/removed/old.go",              // a deleted package falls to the root
		"changelog/2026-10-30-entry.md",        // an embedded asset tests its reader
		"ui/widgets/action-panel/Panel.tsx",    // the nearest Go package above it
		"ui/node_modules/x/index.go",           // never
		"magefiles/test.go",                    // its own module: a note
		"test/integration/push_test.go",        // build-tagged: a note
		".github/workflows/ci.yml",             // the root package
	})
	want := []string{".", "./changelog", "./internal/a", "./internal/a/sub", "./ui"}
	if !reflect.DeepEqual(pkgs, want) {
		t.Fatalf("pkgs = %v; want %v", pkgs, want)
	}
	if len(notes) != 2 {
		t.Fatalf("notes = %q; want the magefiles and integration notes", notes)
	}
}

func TestPackagesForFilesNothingGo(t *testing.T) {
	pkgs, notes := packagesForFiles(t.TempDir(), []string{"README.md", "docs/x.md"})
	if len(pkgs) != 0 || len(notes) != 0 {
		t.Fatalf("pkgs = %v, notes = %v; want none", pkgs, notes)
	}
}
