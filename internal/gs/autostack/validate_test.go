package autostack

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/autostack/decompose"
	"github.com/alethi-dev/gitstack/internal/autostack/review"
)

func TestEntryDiffShowsOnlyThatEntry(t *testing.T) {
	ctx := context.Background()
	// base..tip with two commits; entryDiff(commits, i) is base_i..tip_i.
	dir, _ := initRepoWithFile(t, "a.txt", "a\n")
	base := strings.TrimSpace(mustGit(t, dir, "rev-parse", "HEAD"))
	writeFileT(t, dir, "b.txt", "b\n")
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-q", "-m", "add b")
	c1 := strings.TrimSpace(mustGit(t, dir, "rev-parse", "HEAD"))

	d, err := entryDiff(ctx, dir, base, c1)
	if err != nil {
		t.Fatalf("entryDiff: %v", err)
	}
	if !strings.Contains(d, "b.txt") || strings.Contains(d, "a.txt") {
		t.Fatalf("entry diff should mention only b.txt:\n%s", d)
	}
}

func TestAssignNewFilesAddsUnknownToSurfacingEntry(t *testing.T) {
	cut := decompose.Cut{Units: []decompose.Unit{
		{Title: "u0", Files: []string{"a.txt"}},
		{Title: "u1", Files: []string{"b.txt"}},
	}}
	changed := []decompose.FileChange{
		{Path: "a.txt", Status: decompose.Modified},
		{Path: "b.txt", Status: decompose.Modified},
		{Path: "NEW.txt", Status: decompose.Added}, // introduced by a fix while reviewing entry 1
	}
	got := assignNewFiles(cut, changed, 1)
	// NEW.txt must now belong to unit index 1, and the cut must be a valid partition.
	if err := got.Validate(changed); err != nil {
		t.Fatalf("cut not a valid partition after assign: %v", err)
	}
	found := false
	for _, f := range got.Units[1].Files {
		if f == "NEW.txt" {
			found = true
		}
	}
	if !found {
		t.Fatalf("NEW.txt not assigned to unit 1: %+v", got)
	}
}

func TestRunRoundReviewsEachEntryAndReportsBuild(t *testing.T) {
	ctx := context.Background()
	// Repo: base + 2 files committed; cut = 2 units (file-level).
	dir, _ := initRepoWithFile(t, "a.txt", "a\n")
	base := strings.TrimSpace(mustGit(t, dir, "rev-parse", "HEAD"))
	// Modify a.txt so it is genuinely changed between base and head.
	writeFileT(t, dir, "a.txt", "a-updated\n")
	writeFileT(t, dir, "b.txt", "b\n")
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-q", "-m", "add b, update a")
	head := strings.TrimSpace(mustGit(t, dir, "rev-parse", "HEAD"))

	cut := decompose.Cut{Units: []decompose.Unit{
		{Title: "u0", Files: []string{"a.txt"}},
		{Title: "u1", Files: []string{"b.txt"}},
	}}
	changed := []decompose.FileChange{
		{Path: "a.txt", Status: decompose.Modified},
		{Path: "b.txt", Status: decompose.Added},
	}
	// Reviewer flags entry 1 only.
	rv := review.StubReviewer{Func: func(ec review.EntryContext) []review.Finding {
		if ec.Index == 1 {
			return []review.Finding{{File: "b.txt", Kind: review.Flag, Message: "check b"}}
		}
		return nil
	}}
	deps := Deps{Reviewer: rv, BuildCmd: []string{"true"}}

	rr, err := runRound(ctx, dir, base, head, changed, cut, "intent", deps, nil)
	if err != nil {
		t.Fatalf("runRound: %v", err)
	}
	if !rr.allBuilt {
		t.Fatalf("expected all prefixes built with `true`")
	}
	if len(rr.findings) != 1 || rr.findings[0].Entry != 1 {
		t.Fatalf("want 1 finding on entry 1, got %+v", rr.findings)
	}
}

func TestRunRoundFeedsBuildOutputOnFailure(t *testing.T) {
	ctx := context.Background()
	dir, _ := initRepoWithFile(t, "a.txt", "a\n")
	base := strings.TrimSpace(mustGit(t, dir, "rev-parse", "HEAD"))
	writeFileT(t, dir, "b.txt", "b\n")
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-q", "-m", "add b")
	head := strings.TrimSpace(mustGit(t, dir, "rev-parse", "HEAD"))
	cut := decompose.Cut{Units: []decompose.Unit{{Title: "u0", Files: []string{"a.txt", "b.txt"}}}}
	changed := []decompose.FileChange{
		{Path: "a.txt", Status: decompose.Modified},
		{Path: "b.txt", Status: decompose.Added},
	}
	var sawBuildOutput bool
	rv := review.StubReviewer{Func: func(ec review.EntryContext) []review.Finding {
		if strings.Contains(ec.BuildOutput, "BOOM") {
			sawBuildOutput = true
		}
		return nil
	}}
	deps := Deps{Reviewer: rv, BuildCmd: []string{"sh", "-c", "echo BOOM; exit 1"}}
	rr, err := runRound(ctx, dir, base, head, changed, cut, "intent", deps, nil)
	if err != nil {
		t.Fatalf("runRound: %v", err)
	}
	if rr.allBuilt {
		t.Fatalf("expected build failure")
	}
	if !sawBuildOutput {
		t.Fatalf("reviewer did not receive build output")
	}
}

// twoFileRepo returns (dir, base, head, cut, changed) for a 2-unit stack.
// IMPORTANT: a.txt and b.txt are each genuinely *Added* between base and head
// (base is a separate "seed" commit). A file-level unit whose file is unchanged
// between base and head would make Materialize produce an empty commit and fail
// ("nothing to commit"), so every file a unit owns must really differ from base.
func twoFileRepo(t *testing.T) (string, string, string, decompose.Cut, []decompose.FileChange) {
	t.Helper()
	dir, _ := initRepoWithFile(t, "seed.txt", "seed\n")
	base := strings.TrimSpace(mustGit(t, dir, "rev-parse", "HEAD"))
	writeFileT(t, dir, "a.txt", "a\n")
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-q", "-m", "add a")
	writeFileT(t, dir, "b.txt", "b\n")
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-q", "-m", "add b")
	head := strings.TrimSpace(mustGit(t, dir, "rev-parse", "HEAD"))
	cut := decompose.Cut{Units: []decompose.Unit{
		{Title: "u0", Files: []string{"a.txt"}},
		{Title: "u1", Files: []string{"b.txt"}},
	}}
	changed := []decompose.FileChange{
		{Path: "a.txt", Status: decompose.Added},
		{Path: "b.txt", Status: decompose.Added},
	}
	return dir, base, head, cut, changed
}

func TestValidateCleanStackConvergesRound0(t *testing.T) {
	ctx := context.Background()
	dir, base, head, cut, changed := twoFileRepo(t)
	deps := Deps{Reviewer: review.StubReviewer{}, BuildCmd: []string{"true"}, TestCmd: []string{"true"}}
	vr, err := validateAndFix(ctx, dir, base, head, intentOf("x"), cut, changed, deps)
	if err != nil {
		t.Fatalf("validateAndFix: %v", err)
	}
	if vr.target != head {
		t.Fatalf("clean stack should leave T == head")
	}
	if len(vr.flags) != 0 {
		t.Fatalf("clean stack should have no flags: %+v", vr.flags)
	}
}

func TestValidateAppliesAutoFixBlendsIntoOwningEntry(t *testing.T) {
	ctx := context.Background()
	dir, base, head, cut, changed := twoFileRepo(t)
	applied := false
	rv := review.StubReviewer{Func: func(ec review.EntryContext) []review.Finding {
		// On the first sighting of entry 1, return a patch that edits b.txt.
		if ec.Index == 1 && !applied {
			applied = true
			return []review.Finding{{
				File: "b.txt", Category: "bug", Kind: review.AutoFix, Message: "fix b",
				Patch: "--- a/b.txt\n+++ b/b.txt\n@@ -1 +1 @@\n-b\n+b-fixed\n",
			}}
		}
		return nil
	}}
	deps := Deps{Reviewer: rv, BuildCmd: []string{"true"}, TestCmd: []string{"true"}}
	vr, err := validateAndFix(ctx, dir, base, head, intentOf("x"), cut, changed, deps)
	if err != nil {
		t.Fatalf("validateAndFix: %v", err)
	}
	if vr.target == head {
		t.Fatalf("T should have advanced after a fix")
	}
	// The fix must be present in the final target tree (blended via re-materialize).
	if got := strings.TrimSpace(mustGit(t, dir, "show", vr.target+":b.txt")); got != "b-fixed" {
		t.Fatalf("fix not in target: %q", got)
	}
	// And a.txt (entry 0) must be untouched.
	if got := strings.TrimSpace(mustGit(t, dir, "show", vr.target+":a.txt")); got != "a" {
		t.Fatalf("entry 0 wrongly changed: %q", got)
	}
}

func TestValidateBudgetExhaustionConvertsToFlags(t *testing.T) {
	ctx := context.Background()
	dir, base, head, cut, changed := twoFileRepo(t)
	round := 0
	// A reviewer that ALWAYS returns a (no-op-ish but valid) auto-fix never converges.
	rv := review.StubReviewer{Func: func(ec review.EntryContext) []review.Finding {
		if ec.Index != 1 {
			return nil
		}
		round++
		// Append a unique line each time so the patch always applies.
		return []review.Finding{{
			File: "b.txt", Kind: review.AutoFix, Message: "again",
			Patch: fmt.Sprintf("--- a/b.txt\n+++ b/b.txt\n@@ -1 +1,2 @@\n b\n+line%d\n", round),
		}}
	}}
	deps := Deps{Reviewer: rv, BuildCmd: []string{"true"}, TestCmd: []string{"true"}, MaxRounds: 2}
	vr, err := validateAndFix(ctx, dir, base, head, intentOf("x"), cut, changed, deps)
	if err != nil {
		t.Fatalf("validateAndFix: %v", err)
	}
	if len(vr.flags) == 0 {
		t.Fatalf("budget exhaustion should leave leftover findings as flags")
	}
}

func TestValidateAbortsOnUnfixableBuildFailure(t *testing.T) {
	ctx := context.Background()
	dir, base, head, cut, changed := twoFileRepo(t)
	rv := review.StubReviewer{} // no fixes offered
	deps := Deps{Reviewer: rv, BuildCmd: []string{"sh", "-c", "exit 1"}, TestCmd: []string{"true"}, MaxRounds: 2}
	_, err := validateAndFix(ctx, dir, base, head, intentOf("x"), cut, changed, deps)
	if err == nil {
		t.Fatalf("expected abort on unfixable build failure")
	}
	if !strings.Contains(err.Error(), "compile") {
		t.Fatalf("error should mention compile failure, got: %v", err)
	}
}

func intentOf(s string) string { return s }
