package components

import (
	"context"
	"strings"
	"testing"
)

// The files rail defaults to its 180px minimum width, so the path must render
// basename-first with the directory after it — the directory absorbs the
// truncation and the filename stays readable.
func TestFileListRendersBasenameFirst(t *testing.T) {
	var sb strings.Builder
	rows := []FileListRow{{Path: "internal/gs/stack/render.go", Status: "M"}}
	if err := FileList(rows).Render(context.Background(), &sb); err != nil {
		t.Fatalf("render: %v", err)
	}
	out := sb.String()

	base := strings.Index(out, ">render.go<")
	dir := strings.Index(out, ">internal/gs/stack/<")
	if base == -1 || dir == -1 {
		t.Fatalf("basename or directory span missing:\n%s", out)
	}
	if base > dir {
		t.Fatalf("basename rendered after directory (base@%d dir@%d):\n%s", base, dir, out)
	}
	for _, full := range []string{`data-path="internal/gs/stack/render.go"`, `href="#file-internal/gs/stack/render.go"`, `title="internal/gs/stack/render.go"`} {
		if !strings.Contains(out, full) {
			t.Fatalf("full path attribute %s missing:\n%s", full, out)
		}
	}
}

// Renames keep the dimmed old path + arrow before the basename-first new
// path, and the old path participates in truncation.
func TestFileListRenameRowKeepsOldPathBeforeBasename(t *testing.T) {
	var sb strings.Builder
	rows := []FileListRow{{Path: "pkg/api/new.go", OldPath: "pkg/api/old.go", Status: "R"}}
	if err := FileList(rows).Render(context.Background(), &sb); err != nil {
		t.Fatalf("render: %v", err)
	}
	out := sb.String()
	old := strings.Index(out, ">pkg/api/old.go<")
	arrow := strings.Index(out, ">→<")
	base := strings.Index(out, ">new.go<")
	dir := strings.Index(out, ">pkg/api/<")
	if old == -1 || arrow == -1 || base == -1 || dir == -1 {
		t.Fatalf("rename row spans missing (old@%d arrow@%d base@%d dir@%d):\n%s", old, arrow, base, dir, out)
	}
	if !(old < arrow && arrow < base && base < dir) {
		t.Fatalf("rename row order wrong (old@%d arrow@%d base@%d dir@%d):\n%s", old, arrow, base, dir, out)
	}
}

func TestFileListRootLevelPathHasNoDirectorySpan(t *testing.T) {
	var sb strings.Builder
	rows := []FileListRow{{Path: "README.md", Status: "M"}}
	if err := FileList(rows).Render(context.Background(), &sb); err != nil {
		t.Fatalf("render: %v", err)
	}
	out := sb.String()
	if !strings.Contains(out, ">README.md<") {
		t.Fatalf("basename span missing:\n%s", out)
	}
	if strings.Contains(out, "pl-1.5") {
		t.Fatalf("directory span rendered for a root-level path:\n%s", out)
	}
}
