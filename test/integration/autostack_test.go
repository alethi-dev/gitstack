//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/autostack/decompose"
	"github.com/alethi-dev/gitstack/internal/autostack/review"
	"github.com/alethi-dev/gitstack/internal/gs/autostack"
	"github.com/alethi-dev/gitstack/internal/gs/config"
)

// TestAutostackCreatesStack verifies the end-to-end autostack spine:
//   - two commits on a branch → 2-unit cut via StubProposer
//   - RunWithProposer creates two reviews on the server with correct titles
//   - backup ref is recorded
//   - manifest is written with 2 rows
func TestAutostackCreatesStack(t *testing.T) {
	repo, clone := newRepoAndClone(t)

	// Create a feature branch with two independent commits.
	mustGitIn(t, clone, "checkout", "-q", "-b", "feature")
	commitNewFile(t, clone, "file1.txt", "1\n", "add file1")
	commitNewFile(t, clone, "file2.txt", "2\n", "add file2")

	// Stub proposer returns a 2-unit cut matching the two files.
	stub := decompose.StubProposer{Result: decompose.Cut{Units: []decompose.Unit{
		{Title: "add file1", Files: []string{"file1.txt"}},
		{Title: "add file2", Files: []string{"file2.txt"}},
	}}}

	cfg := &config.Config{Server: serverURL, Token: aliceToken}
	err := autostack.RunWithProposer(context.Background(), cfg, stub, []string{"true"}, autostack.Options{
		RepoName: repo,
		Workdir:  clone,
		Remote:   "origin",
		Stdout:   io.Discard,
	})
	if err != nil {
		t.Fatalf("RunWithProposer: %v", err)
	}

	// Backup ref must exist.
	mustGitIn(t, clone, "rev-parse", "refs/autostack/backup/feature")

	// Manifest must exist with 2 reviews.
	m := loadManifest(t, clone)
	if len(m.Reviews) != 2 {
		t.Fatalf("expected 2 reviews in manifest, got %d: %s", len(m.Reviews), manifestJSON(m))
	}

	// Server-side: R1 and R2 must be open with the right titles.
	r1 := m.Reviews[0].ReviewID
	r2 := m.Reviews[1].ReviewID

	if got := reviewStatus(t, repo, r1); got != "open" {
		t.Errorf("review %s status = %q, want open", r1, got)
	}
	if got := reviewTitle(t, repo, r1); got != "add file1" {
		t.Errorf("review %s title = %q, want %q", r1, got, "add file1")
	}
	if got := reviewStatus(t, repo, r2); got != "open" {
		t.Errorf("review %s status = %q, want open", r2, got)
	}
	if got := reviewTitle(t, repo, r2); got != "add file2" {
		t.Errorf("review %s title = %q, want %q", r2, got, "add file2")
	}
}

// TestAutostackRunsPrePushHook: autostack's branch push is the user's push,
// as gs push is, so the repo's pre-push hook runs for it.
func TestAutostackRunsPrePushHook(t *testing.T) {
	repo, clone := newRepoAndClone(t)

	mustGitIn(t, clone, "checkout", "-q", "-b", "feature")
	commitNewFile(t, clone, "file1.txt", "1\n", "add file1")
	commitNewFile(t, clone, "file2.txt", "2\n", "add file2")
	log := filepath.Join(t.TempDir(), "pre-push.log")
	installHook(t, filepath.Join(clone, ".git", "hooks"), "pre-push", "cat >> "+log)

	stub := decompose.StubProposer{Result: decompose.Cut{Units: []decompose.Unit{
		{Title: "add file1", Files: []string{"file1.txt"}},
		{Title: "add file2", Files: []string{"file2.txt"}},
	}}}
	cfg := &config.Config{Server: serverURL, Token: aliceToken}
	err := autostack.RunWithProposer(context.Background(), cfg, stub, []string{"true"}, autostack.Options{
		RepoName: repo,
		Workdir:  clone,
		Remote:   "origin",
		Stdout:   io.Discard,
	})
	if err != nil {
		t.Fatalf("RunWithProposer: %v", err)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("pre-push hook did not run: %v", err)
	}
	if !strings.Contains(string(b), "refs/heads/feature") {
		t.Errorf("pre-push hook input = %q, want the branch push", b)
	}
}

// TestAutostackReset verifies the --reset path on an already-pushed branch:
//   - the first run creates R1/R2 and pushes the branch
//   - the second run with Reset:true and a differently-titled cut abandons
//     R1/R2 and re-cuts the (rewritten, non-fast-forward) branch into new
//     reviews. This exercises the force-with-lease branch push.
func TestAutostackReset(t *testing.T) {
	repo, clone := newRepoAndClone(t)

	mustGitIn(t, clone, "checkout", "-q", "-b", "feature")
	commitNewFile(t, clone, "file1.txt", "1\n", "add file1")
	commitNewFile(t, clone, "file2.txt", "2\n", "add file2")

	cfg := &config.Config{Server: serverURL, Token: aliceToken}
	opts := autostack.Options{
		RepoName: repo,
		Workdir:  clone,
		Remote:   "origin",
		Stdout:   io.Discard,
	}

	// First run: 2 units titled "add file1"/"add file2".
	stubA := decompose.StubProposer{Result: decompose.Cut{Units: []decompose.Unit{
		{Title: "add file1", Files: []string{"file1.txt"}},
		{Title: "add file2", Files: []string{"file2.txt"}},
	}}}
	if err := autostack.RunWithProposer(context.Background(), cfg, stubA, []string{"true"}, opts); err != nil {
		t.Fatalf("first RunWithProposer: %v", err)
	}
	m1 := loadManifest(t, clone)
	if len(m1.Reviews) != 2 {
		t.Fatalf("first run: expected 2 reviews, got %d: %s", len(m1.Reviews), manifestJSON(m1))
	}
	oldR1 := m1.Reviews[0].ReviewID
	oldR2 := m1.Reviews[1].ReviewID
	if got := reviewStatus(t, repo, oldR1); got != "open" {
		t.Fatalf("after first run, %s status = %q, want open", oldR1, got)
	}
	if got := reviewStatus(t, repo, oldR2); got != "open" {
		t.Fatalf("after first run, %s status = %q, want open", oldR2, got)
	}

	// Second run with Reset: different titles ⇒ different commit messages ⇒
	// different SHAs ⇒ guaranteed non-fast-forward rewrite of the pushed
	// branch, genuinely exercising the force push.
	stubB := decompose.StubProposer{Result: decompose.Cut{Units: []decompose.Unit{
		{Title: "file1 v2", Files: []string{"file1.txt"}},
		{Title: "file2 v2", Files: []string{"file2.txt"}},
	}}}
	resetOpts := opts
	resetOpts.Reset = true
	if err := autostack.RunWithProposer(context.Background(), cfg, stubB, []string{"true"}, resetOpts); err != nil {
		t.Fatalf("reset RunWithProposer: %v", err)
	}

	// Old reviews are abandoned.
	if got := reviewStatus(t, repo, oldR1); got != "abandoned" {
		t.Errorf("after reset, %s status = %q, want abandoned", oldR1, got)
	}
	if got := reviewStatus(t, repo, oldR2); got != "abandoned" {
		t.Errorf("after reset, %s status = %q, want abandoned", oldR2, got)
	}

	// New manifest holds two fresh, distinct reviews with the new titles.
	m2 := loadManifest(t, clone)
	if len(m2.Reviews) != 2 {
		t.Fatalf("after reset: expected 2 reviews, got %d: %s", len(m2.Reviews), manifestJSON(m2))
	}
	newR1 := m2.Reviews[0].ReviewID
	newR2 := m2.Reviews[1].ReviewID
	if newR1 == oldR1 || newR1 == oldR2 || newR2 == oldR1 || newR2 == oldR2 {
		t.Fatalf("reset reused an abandoned review id: new=[%s %s] old=[%s %s]",
			newR1, newR2, oldR1, oldR2)
	}
	if got := reviewStatus(t, repo, newR1); got != "open" {
		t.Errorf("new review %s status = %q, want open", newR1, got)
	}
	if got := reviewTitle(t, repo, newR1); got != "file1 v2" {
		t.Errorf("new review %s title = %q, want %q", newR1, got, "file1 v2")
	}
	if got := reviewStatus(t, repo, newR2); got != "open" {
		t.Errorf("new review %s status = %q, want open", newR2, got)
	}
	if got := reviewTitle(t, repo, newR2); got != "file2 v2" {
		t.Errorf("new review %s title = %q, want %q", newR2, got, "file2 v2")
	}
}

// TestAutostackAutoFixBlendsIntoEntry verifies Slice 2:
//   - a StubReviewer returns one auto-fix (patch on file2) + one flag (entry 0)
//   - the fix blends into review #2's committed content (file-level ownership)
//   - the flag is recorded in .gitstack/autostack-fixes.json
//   - the gate-delta records exactly the fix
func TestAutostackAutoFixBlendsIntoEntry(t *testing.T) {
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feature")
	commitNewFile(t, clone, "file1.txt", "one\n", "add file1")
	commitNewFile(t, clone, "file2.txt", "two\n", "add file2")

	stub := decompose.StubProposer{Result: decompose.Cut{Units: []decompose.Unit{
		{Title: "add file1", Files: []string{"file1.txt"}},
		{Title: "add file2", Files: []string{"file2.txt"}},
	}}}
	applied := false
	rv := review.StubReviewer{Func: func(ec review.EntryContext) []review.Finding {
		switch ec.Index {
		case 0:
			return []review.Finding{{File: "file1.txt", Category: "intent", Kind: review.Flag, Message: "confirm file1?"}}
		case 1:
			if applied {
				return nil
			}
			applied = true
			return []review.Finding{{
				File: "file2.txt", Category: "bug", Kind: review.AutoFix, Message: "fix file2",
				Patch: "--- a/file2.txt\n+++ b/file2.txt\n@@ -1 +1 @@\n-two\n+two-fixed\n",
			}}
		}
		return nil
	}}

	cfg := &config.Config{Server: serverURL, Token: aliceToken}
	deps := autostack.Deps{
		Proposer: stub, Reviewer: rv,
		BuildCmd: []string{"true"}, TestCmd: []string{"true"}, MaxRounds: 3,
	}
	if err := autostack.RunWithDeps(context.Background(), cfg, deps, autostack.Options{
		RepoName: repo, Workdir: clone, Remote: "origin", Stdout: io.Discard,
	}); err != nil {
		t.Fatalf("RunWithDeps: %v", err)
	}

	m := loadManifest(t, clone)
	if len(m.Reviews) != 2 {
		t.Fatalf("want 2 reviews, got %d", len(m.Reviews))
	}
	// Review #2's tip must contain the blended fix.
	tip2 := m.Reviews[1].TipSHA
	if got := strings.TrimSpace(mustGitIn(t, clone, "show", tip2+":file2.txt")); got != "two-fixed" {
		t.Fatalf("fix not blended into review 2: %q", got)
	}
	// Review #1's tip must still have the original file1.
	tip1 := m.Reviews[0].TipSHA
	if got := strings.TrimSpace(mustGitIn(t, clone, "show", tip1+":file1.txt")); got != "one" {
		t.Fatalf("entry 0 wrongly changed: %q", got)
	}

	// Sidecar: one flag recorded; gate-delta shows the fix.
	raw, err := os.ReadFile(filepath.Join(clone, ".gitstack", "autostack-fixes.json"))
	if err != nil {
		t.Fatalf("read sidecar: %v", err)
	}
	var rec autostack.FixRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("unmarshal sidecar: %v", err)
	}
	if len(rec.Flags) != 1 || rec.Flags[0].Entry != 0 {
		t.Fatalf("want 1 flag on entry 0, got %+v", rec.Flags)
	}
	if !strings.Contains(rec.GateDelta, "+two-fixed") {
		t.Fatalf("gate delta missing fix:\n%s", rec.GateDelta)
	}
}

// TestAutostackPostsFlagAndDescriptionComments verifies Slice 3:
//   - a StubReviewer returns one flag on entry 0
//   - after RunWithDeps the flag comment (containing the flag message) is visible
//     on review 0 alongside a description comment (containing the unit title).
func TestAutostackPostsFlagAndDescriptionComments(t *testing.T) {
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feature")
	commitNewFile(t, clone, "file1.txt", "one\n", "add file1")
	commitNewFile(t, clone, "file2.txt", "two\n", "add file2")

	stub := decompose.StubProposer{Result: decompose.Cut{Units: []decompose.Unit{
		{Title: "add file1", Files: []string{"file1.txt"}},
		{Title: "add file2", Files: []string{"file2.txt"}},
	}}}
	rv := review.StubReviewer{Func: func(ec review.EntryContext) []review.Finding {
		if ec.Index == 0 {
			return []review.Finding{{
				File: "file1.txt", Line: 3, Category: "intent", Kind: review.Flag, Message: "confirm?",
			}}
		}
		return nil
	}}

	cfg := &config.Config{Server: serverURL, Token: aliceToken}
	deps := autostack.Deps{
		Proposer: stub, Reviewer: rv,
		BuildCmd: []string{"true"}, TestCmd: []string{"true"}, MaxRounds: 3,
	}
	if err := autostack.RunWithDeps(context.Background(), cfg, deps, autostack.Options{
		RepoName: repo, Workdir: clone, Remote: "origin", Stdout: io.Discard,
	}); err != nil {
		t.Fatalf("RunWithDeps: %v", err)
	}

	m := loadManifest(t, clone)
	if len(m.Reviews) != 2 {
		t.Fatalf("want 2 reviews, got %d", len(m.Reviews))
	}

	comments := listComments(t, repo, m.Reviews[0].ReviewID, 0)
	var foundFlag, foundDesc bool
	for _, c := range comments {
		body, _ := c["body"].(string)
		if strings.Contains(body, "confirm?") {
			foundFlag = true
		}
		if strings.Contains(body, "add file1") {
			foundDesc = true
		}
	}
	if !foundFlag {
		t.Errorf("flag comment containing 'confirm?' not found on review 0; comments: %v", comments)
	}
	if !foundDesc {
		t.Errorf("description comment containing 'add file1' not found on review 0; comments: %v", comments)
	}

	// Review 1 has no flags but must still get its description comment.
	comments1 := listComments(t, repo, m.Reviews[1].ReviewID, 0)
	var foundDesc1 bool
	for _, c := range comments1 {
		if body, _ := c["body"].(string); strings.Contains(body, "add file2") {
			foundDesc1 = true
		}
	}
	if !foundDesc1 {
		t.Errorf("description comment containing 'add file2' not found on review 1; comments: %v", comments1)
	}
}

// TestAutostackBudgetExhaustionStillSubmits verifies a never-converging reviewer
// does not hang or fail the run: leftover auto-fixes become flags and the stack
// still submits.
func TestAutostackBudgetExhaustionStillSubmits(t *testing.T) {
	repo, clone := newRepoAndClone(t)
	mustGitIn(t, clone, "checkout", "-q", "-b", "feature")
	commitNewFile(t, clone, "file1.txt", "one\n", "add file1")

	stub := decompose.StubProposer{Result: decompose.Cut{Units: []decompose.Unit{
		{Title: "add file1", Files: []string{"file1.txt"}},
	}}}
	n := 0
	rv := review.StubReviewer{Func: func(ec review.EntryContext) []review.Finding {
		n++
		return []review.Finding{{
			File: "file1.txt", Kind: review.AutoFix, Message: "again",
			Patch: fmt.Sprintf("--- a/file1.txt\n+++ b/file1.txt\n@@ -1 +1,2 @@\n one\n+x%d\n", n),
		}}
	}}
	cfg := &config.Config{Server: serverURL, Token: aliceToken}
	deps := autostack.Deps{
		Proposer: stub, Reviewer: rv,
		BuildCmd: []string{"true"}, TestCmd: []string{"true"}, MaxRounds: 2,
	}
	if err := autostack.RunWithDeps(context.Background(), cfg, deps, autostack.Options{
		RepoName: repo, Workdir: clone, Remote: "origin", Stdout: io.Discard,
	}); err != nil {
		t.Fatalf("RunWithDeps: %v", err)
	}
	m := loadManifest(t, clone)
	if len(m.Reviews) != 1 {
		t.Fatalf("want 1 review, got %d", len(m.Reviews))
	}
	raw, err := os.ReadFile(filepath.Join(clone, ".gitstack", "autostack-fixes.json"))
	if err != nil {
		t.Fatalf("read sidecar: %v", err)
	}
	var rec autostack.FixRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("unmarshal sidecar: %v", err)
	}
	if len(rec.Flags) == 0 {
		t.Fatalf("expected leftover auto-fixes recorded as flags")
	}
}
