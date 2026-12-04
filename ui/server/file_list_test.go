package server

import (
	"reflect"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/diffmap"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/ui/components"
	"github.com/alethi-dev/gitstack/ui/views"
)

func TestCommentCountsByFile(t *testing.T) {
	t.Parallel()
	anchored := func(file string) aggregate.Comment {
		return aggregate.Comment{Anchor: ops.Anchor{File: file}}
	}
	tcs := []struct {
		name     string
		comments []aggregate.Comment
		want     map[string]int
	}{
		{"empty", nil, map[string]int{}},
		{
			"three comments on a, one on b",
			[]aggregate.Comment{anchored("a.go"), anchored("a.go"), anchored("a.go"), anchored("b.go")},
			map[string]int{"a.go": 3, "b.go": 1},
		},
		{
			"no anchor file falls back to the display file",
			[]aggregate.Comment{{Display: &diffmap.DisplayPosition{File: "moved.go"}}},
			map[string]int{"moved.go": 1},
		},
		{
			"no anchor file and no display is skipped",
			[]aggregate.Comment{{}},
			map[string]int{},
		},
		{
			"no anchor file and an empty display file is skipped",
			[]aggregate.Comment{{Display: &diffmap.DisplayPosition{}}},
			map[string]int{},
		},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			got := reviewCommentsByFile(tc.comments)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

func TestClassifyLineStats(t *testing.T) {
	t.Parallel()
	tcs := []struct {
		name                 string
		status               string
		rawAdded, rawRemoved int
		want                 classifiedLineStats
	}{
		{"added file", "A", 12, 0, classifiedLineStats{added: 12}},
		{"deleted file", "D", 0, 7, classifiedLineStats{removed: 7}},
		{"same size edit", "M", 3, 3, classifiedLineStats{modified: 3}},
		{"edit plus insert", "M", 5, 2, classifiedLineStats{added: 3, modified: 2}},
		{"edit plus delete", "M", 1, 4, classifiedLineStats{modified: 1, removed: 3}},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyLineStats(tc.status, tc.rawAdded, tc.rawRemoved); got != tc.want {
				t.Fatalf("got %+v want %+v", got, tc.want)
			}
		})
	}
}

func TestDiffNoiseClassification(t *testing.T) {
	t.Parallel()
	tcs := []struct {
		path         string
		changedLines int
		discounted   bool
		collapse     bool
		reason       string
	}{
		{"package.json", 12, true, true, "dependency manifest"},
		{"ui/bun.lock", 40, true, true, "lock file"},
		{"go.sum", 6, true, true, "lock file"},
		{"package-lock.json", 900, true, true, "lock file"},
		{"ui/views/review_templ.go", 25, true, true, "generated"},
		{"infra/terraform.tfstate", 2, true, true, "state file"},
		{"src/state/store.ts", 10, false, false, ""},
		{"dev/state.sh", 2, false, false, ""},
		{"src/large.go", largeDiffAutoCollapseLines, false, true, "large diff"},
		{"src/normal.go", 40, false, false, ""},
	}
	for _, tc := range tcs {
		t.Run(tc.path, func(t *testing.T) {
			discounted, collapse, reason := diffNoiseClassification(tc.path, tc.changedLines)
			if discounted != tc.discounted || collapse != tc.collapse || reason != tc.reason {
				t.Fatalf("got (%v,%v,%q) want (%v,%v,%q)", discounted, collapse, reason, tc.discounted, tc.collapse, tc.reason)
			}
		})
	}
}

func TestCodeReviewLineSummaryExcludesDiscountedRows(t *testing.T) {
	t.Parallel()
	rows := []components.FileListRow{
		{Path: "src/app.go", AddedLines: 2, ModifiedLines: 3, RemovedLines: 1},
		{Path: "package.json", AddedLines: 90, DiscountedForSummary: true},
		{Path: "src/large.go", AddedLines: 900, AutoCollapse: true},
	}

	all := allReviewLineSummary(rows)
	code := codeReviewLineSummary(rows)

	if all.Added != 992 || all.Modified != 3 || all.Removed != 1 || all.Files != 3 {
		t.Fatalf("all summary = %+v", all)
	}
	if code.Added != 902 || code.Modified != 3 || code.Removed != 1 || code.Files != 2 {
		t.Fatalf("code summary = %+v", code)
	}
}

func TestNoiseFilesListsDiscountedRows(t *testing.T) {
	t.Parallel()
	rows := []components.FileListRow{
		{Path: "src/app.go", AddedLines: 2},
		{Path: "ui/views/a_templ.go", ModifiedLines: 12, RemovedLines: 1, DiscountedForSummary: true, AutoCollapseReason: "generated"},
		{Path: "bun.lock", AddedLines: 3, DiscountedForSummary: true, AutoCollapseReason: "lock file"},
	}
	got := noiseFiles(rows)
	want := []views.ReviewNoiseFile{
		{Path: "ui/views/a_templ.go", Kind: "generated", Lines: 13},
		{Path: "bun.lock", Kind: "lock file", Lines: 3},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v want %+v", got, want)
	}
}
