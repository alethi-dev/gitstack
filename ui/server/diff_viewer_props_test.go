package server

import (
	"testing"

	"github.com/alethi-dev/gitstack/ui/components"
)

func TestDiffViewerFiles_MapsStatusAndRename(t *testing.T) {
	t.Parallel()
	rows := []components.FileListRow{
		{Path: "a.go", Status: "M", AddedLines: 2, ModifiedLines: 1, RemovedLines: 0, CommentCount: 2},
		{Path: "new.go", OldPath: "old.go", Status: "R"},
		{Path: "gone.md", Status: "D"},
		{Path: "added.txt", Status: "A"},
		{Path: "weird", Status: "T", AutoCollapse: true, AutoCollapseReason: "large diff"},
	}
	got := diffViewerFiles(rows)
	if len(got) != 5 {
		t.Fatalf("len %d want 5", len(got))
	}
	if got[0].Status != "modified" || got[0].OldPath != nil || got[0].CommentCount != 2 {
		t.Fatalf("a.go mapped wrong: %+v", got[0])
	}
	if got[0].AddedLines != 2 || got[0].ModifiedLines != 1 || got[0].RemovedLines != 0 {
		t.Fatalf("a.go line stats mapped wrong: %+v", got[0])
	}
	if got[1].Status != "renamed" || got[1].OldPath == nil || *got[1].OldPath != "old.go" {
		t.Fatalf("rename mapped wrong: %+v", got[1])
	}
	if got[2].Status != "deleted" {
		t.Fatalf("deleted mapped wrong: %+v", got[2])
	}
	if got[3].Status != "added" {
		t.Fatalf("added mapped wrong: %+v", got[3])
	}
	if got[4].Status != "modified" { // T (type change) folds to modified
		t.Fatalf("type-change should map to modified: %+v", got[4])
	}
	if !got[4].AutoCollapse || got[4].AutoCollapseReason != "large diff" {
		t.Fatalf("auto-collapse metadata lost: %+v", got[4])
	}
}
