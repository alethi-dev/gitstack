package autostack

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/autostack/decompose"
	"github.com/alethi-dev/gitstack/internal/autostack/review"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

func TestPostReviewComments_DescriptionPerReview(t *testing.T) {
	sc := &stubClient{nextNum: 0}
	m := &manifest.Manifest{
		Branch:  "feat",
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: strings.Repeat("a", 40)}},
	}
	m.BranchTip = strings.Repeat("a", 40)
	cut := decompose.Cut{Units: []decompose.Unit{
		{Title: "add file1", Files: []string{"file1.txt", "file2.txt"}},
	}}

	if err := postReviewComments(context.Background(), sc, "ns/repo", m, cut, nil); err != nil {
		t.Fatalf("postReviewComments: %v", err)
	}

	if len(sc.comments) != 1 {
		t.Fatalf("want 1 comment, got %d: %v", len(sc.comments), sc.comments)
	}
	c := sc.comments[0]
	if c.ReviewID != "R1" {
		t.Errorf("comment posted to %q, want R1", c.ReviewID)
	}
	if !strings.Contains(c.Body, "## add file1") {
		t.Errorf("description missing title: %q", c.Body)
	}
	if !strings.Contains(c.Body, "- file1.txt") {
		t.Errorf("description missing file1.txt: %q", c.Body)
	}
	if !strings.Contains(c.Body, "- file2.txt") {
		t.Errorf("description missing file2.txt: %q", c.Body)
	}
}

func TestPostReviewComments_FlagsRoutedByEntry(t *testing.T) {
	sc := &stubClient{nextNum: 0}
	tipA := strings.Repeat("a", 40)
	tipB := strings.Repeat("b", 40)
	m := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: tipB,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: tipA},
			{ReviewID: "R2", TipSHA: tipB},
		},
	}
	cut := decompose.Cut{Units: []decompose.Unit{
		{Title: "unit0", Files: []string{"a.go"}},
		{Title: "unit1", Files: []string{"b.go"}},
	}}
	flags := []review.Finding{
		{Entry: 0, File: "a.go", Line: 3, Category: "intent", Kind: review.Flag, Message: "check this"},
		{Entry: 1, File: "b.go", Line: 0, Category: "bug", Kind: review.Flag, Message: "possible nil"},
		{Entry: 0, File: "", Line: 0, Category: "docs", Kind: review.Flag, Message: "add docs"},
	}

	if err := postReviewComments(context.Background(), sc, "ns/repo", m, cut, flags); err != nil {
		t.Fatalf("postReviewComments: %v", err)
	}

	// Expect: R1 desc + flag[0] + flag[2], R2 desc + flag[1] = 5 comments total.
	if len(sc.comments) != 5 {
		t.Fatalf("want 5 comments, got %d: %v", len(sc.comments), sc.comments)
	}

	// First comment is R1's description.
	if sc.comments[0].ReviewID != "R1" || !strings.Contains(sc.comments[0].Body, "## unit0") {
		t.Errorf("unexpected first comment: %+v", sc.comments[0])
	}
	// Second: flag[0] on R1 — has file and line.
	if sc.comments[1].ReviewID != "R1" {
		t.Errorf("flag[0] on wrong review: %q", sc.comments[1].ReviewID)
	}
	if !strings.Contains(sc.comments[1].Body, "a.go:3") {
		t.Errorf("flag[0] body missing file:line: %q", sc.comments[1].Body)
	}
	if !strings.Contains(sc.comments[1].Body, "check this") {
		t.Errorf("flag[0] body missing message: %q", sc.comments[1].Body)
	}
	// Third: flag[2] on R1 — no file.
	if sc.comments[2].ReviewID != "R1" {
		t.Errorf("flag[2] on wrong review: %q", sc.comments[2].ReviewID)
	}
	if !strings.Contains(sc.comments[2].Body, "add docs") {
		t.Errorf("flag[2] body missing message: %q", sc.comments[2].Body)
	}
	if strings.Contains(sc.comments[2].Body, "(") {
		t.Errorf("flag[2] body should not have file/line parens: %q", sc.comments[2].Body)
	}
	// Fourth: R2 description.
	if sc.comments[3].ReviewID != "R2" || !strings.Contains(sc.comments[3].Body, "## unit1") {
		t.Errorf("unexpected fourth comment: %+v", sc.comments[3])
	}
	// Fifth: flag[1] on R2 — has file but no line.
	if sc.comments[4].ReviewID != "R2" {
		t.Errorf("flag[1] on wrong review: %q", sc.comments[4].ReviewID)
	}
	if !strings.Contains(sc.comments[4].Body, "b.go") {
		t.Errorf("flag[1] body missing file: %q", sc.comments[4].Body)
	}
	if strings.Contains(sc.comments[4].Body, ":0") {
		t.Errorf("flag[1] body should not include :0 when line is 0: %q", sc.comments[4].Body)
	}
}

func TestPostReviewComments_OrderDeterministic(t *testing.T) {
	sc := &stubClient{}
	tip := strings.Repeat("a", 40)
	m := &manifest.Manifest{
		Branch:    "feat",
		BranchTip: tip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}},
	}
	cut := decompose.Cut{Units: []decompose.Unit{
		{Title: "t", Files: []string{"x.go"}},
	}}
	flags := []review.Finding{
		{Entry: 0, Category: "a", Kind: review.Flag, Message: "first"},
		{Entry: 0, Category: "b", Kind: review.Flag, Message: "second"},
	}

	if err := postReviewComments(context.Background(), sc, "ns/repo", m, cut, flags); err != nil {
		t.Fatalf("postReviewComments: %v", err)
	}
	// description first, then flags in slice order.
	if len(sc.comments) != 3 {
		t.Fatalf("want 3 comments, got %d", len(sc.comments))
	}
	if !strings.Contains(sc.comments[0].Body, "## t") {
		t.Errorf("first comment should be description: %q", sc.comments[0].Body)
	}
	if !strings.Contains(sc.comments[1].Body, "first") {
		t.Errorf("second comment should be flag 'first': %q", sc.comments[1].Body)
	}
	if !strings.Contains(sc.comments[2].Body, "second") {
		t.Errorf("third comment should be flag 'second': %q", sc.comments[2].Body)
	}
}

func TestBuildDescriptionComment(t *testing.T) {
	unit := decompose.Unit{Title: "add auth", Files: []string{"auth.go", "auth_test.go"}}
	got := buildDescriptionComment(unit)
	if !strings.HasPrefix(got, "## add auth\n") {
		t.Errorf("bad prefix: %q", got)
	}
	if !strings.Contains(got, "- auth.go") {
		t.Errorf("missing auth.go: %q", got)
	}
	if !strings.Contains(got, "- auth_test.go") {
		t.Errorf("missing auth_test.go: %q", got)
	}
}

func TestBuildFlagComment_WithFileLine(t *testing.T) {
	f := review.Finding{File: "main.go", Line: 42, Category: "bug", Message: "nil ptr"}
	got := buildFlagComment(f)
	want := "**bug** (main.go:42): nil ptr"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestBuildFlagComment_FileNoLine(t *testing.T) {
	f := review.Finding{File: "main.go", Line: 0, Category: "security", Message: "risky"}
	got := buildFlagComment(f)
	want := "**security** (main.go): risky"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestBuildFlagComment_NoFile(t *testing.T) {
	f := review.Finding{File: "", Line: 0, Category: "intent", Message: "check scope"}
	got := buildFlagComment(f)
	want := "**intent**: check scope"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
