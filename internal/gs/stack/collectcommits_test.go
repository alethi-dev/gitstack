package stack

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// initTestRepo returns a fresh git repo with N empty commits on main.
// It configures user.email and user.name so commits succeed, and adds a
// remote named "origin" pointing to a second bare repo so that
// "origin/main" exists for merge-base computation.
func initTestRepo(t *testing.T, numCommits int) (wd string, shas []string) {
	t.Helper()

	// Create a bare "remote" and a working clone.
	bareDir := t.TempDir()
	wd = t.TempDir()

	// Init the bare repo and the working repo, then add the remote.
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git -C %s %v: %v\n%s", dir, args, err, out)
		}
		return string(out)
	}

	runGit(bareDir, "init", "--bare", "-q", "-b", "main")
	runGit(wd, "init", "-q", "-b", "main")
	runGit(wd, "config", "user.email", "test@example.com")
	runGit(wd, "config", "user.name", "tester")
	runGit(wd, "remote", "add", "origin", bareDir)

	// Create an initial commit on main and push so origin/main exists.
	touchFile := filepath.Join(wd, "init.txt")
	if err := exec.Command("touch", touchFile).Run(); err != nil {
		t.Fatal(err)
	}
	runGit(wd, "add", "init.txt")
	runGit(wd, "commit", "-q", "-m", "init")
	runGit(wd, "push", "-q", "origin", "main")

	// Now add numCommits additional commits (the "stack" commits).
	for i := 1; i <= numCommits; i++ {
		f := filepath.Join(wd, fmt.Sprintf("f%d.txt", i))
		if err := exec.Command("touch", f).Run(); err != nil {
			t.Fatalf("touch %s: %v", f, err)
		}
		runGit(wd, "add", fmt.Sprintf("f%d.txt", i))
		runGit(wd, "commit", "-q", "-m", fmt.Sprintf("commit %d", i))
	}

	// Collect full SHAs of stack commits (oldest first).
	// git log --reverse origin/main..HEAD --format=%H
	out := runGit(wd, "log", "--reverse", "--format=%H", "origin/main..HEAD")
	for _, s := range splitLines(out) {
		if s != "" {
			shas = append(shas, s)
		}
	}
	if len(shas) != numCommits {
		t.Fatalf("expected %d shas; got %d", numCommits, len(shas))
	}
	return wd, shas
}

func splitLines(s string) []string {
	var out []string
	for _, line := range func() []string {
		var lines []string
		cur := ""
		for _, c := range s {
			if c == '\n' {
				lines = append(lines, cur)
				cur = ""
			} else {
				cur += string(c)
			}
		}
		if cur != "" {
			lines = append(lines, cur)
		}
		return lines
	}() {
		out = append(out, line)
	}
	return out
}

// TestCollectCommits_BasicMapping verifies that CollectCommits correctly
// assigns c-numbers and ReviewIDs for a 3-review stack:
//
//	R1: c1 (sha[0])
//	R2: c2, c3 (sha[1], sha[2])
//	R3: c4, c5 (sha[3], sha[4])
func TestCollectCommits_BasicMapping(t *testing.T) {
	wd, shas := initTestRepo(t, 5)

	// Build manifest: R1 tip = sha[0], R2 tip = sha[2], R3 tip = sha[4].
	m := &manifest.Manifest{
		Branch:    "main",
		BranchTip: shas[4],
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: shas[0]},
			{ReviewID: "R2", TipSHA: shas[2]},
			{ReviewID: "R3", TipSHA: shas[4]},
		},
	}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}

	commits, err := CollectCommits(context.Background(), wd, m)
	if err != nil {
		t.Fatal(err)
	}

	if len(commits) != 5 {
		t.Fatalf("expected 5 commits; got %d", len(commits))
	}

	expected := []struct {
		num int
		sha string
		rid string
	}{
		{1, shas[0], "R1"},
		{2, shas[1], "R2"},
		{3, shas[2], "R2"},
		{4, shas[3], "R3"},
		{5, shas[4], "R3"},
	}

	for i, ex := range expected {
		c := commits[i]
		if c.Num != ex.num {
			t.Errorf("commits[%d].Num = %d; want %d", i, c.Num, ex.num)
		}
		if c.SHA != ex.sha {
			t.Errorf("commits[%d].SHA = %s; want %s", i, c.SHA, ex.sha)
		}
		if c.ReviewID != ex.rid {
			t.Errorf("commits[%d].ReviewID = %q; want %q", i, c.ReviewID, ex.rid)
		}
	}
}

// TestCollectCommits_Uncovered verifies that commits beyond the top review tip
// get empty ReviewID (uncovered).
func TestCollectCommits_Uncovered(t *testing.T) {
	wd, shas := initTestRepo(t, 4)

	// R1 covers only c1 and c2. c3 and c4 are uncovered.
	m := &manifest.Manifest{
		Branch:    "main",
		BranchTip: shas[1],
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: shas[1]},
		},
	}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}

	commits, err := CollectCommits(context.Background(), wd, m)
	if err != nil {
		t.Fatal(err)
	}

	if len(commits) != 4 {
		t.Fatalf("expected 4 commits; got %d", len(commits))
	}

	if commits[0].ReviewID != "R1" {
		t.Errorf("commits[0].ReviewID = %q; want R1", commits[0].ReviewID)
	}
	if commits[1].ReviewID != "R1" {
		t.Errorf("commits[1].ReviewID = %q; want R1", commits[1].ReviewID)
	}
	if commits[2].ReviewID != "" {
		t.Errorf("commits[2].ReviewID = %q; want \"\" (uncovered)", commits[2].ReviewID)
	}
	if commits[3].ReviewID != "" {
		t.Errorf("commits[3].ReviewID = %q; want \"\" (uncovered)", commits[3].ReviewID)
	}
}

// TestCollectCommits_DetachedHeadUsesBranchTip verifies that the commit view
// still shows the whole stack when HEAD is parked at a lower review tip.
func TestCollectCommits_DetachedHeadUsesBranchTip(t *testing.T) {
	wd, shas := initTestRepo(t, 3)

	m := &manifest.Manifest{
		Branch:    "main",
		BranchTip: shas[2],
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: shas[0]},
			{ReviewID: "R2", TipSHA: shas[1]},
			{ReviewID: "R3", TipSHA: shas[2]},
		},
	}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", wd, "checkout", "-q", "--detach", shas[1]).CombinedOutput(); err != nil {
		t.Fatalf("git checkout --detach: %v\n%s", err, out)
	}

	commits, err := CollectCommits(context.Background(), wd, m)
	if err != nil {
		t.Fatal(err)
	}
	if len(commits) != 3 {
		t.Fatalf("expected 3 commits from branch tip while detached; got %d: %+v", len(commits), commits)
	}
	if commits[2].SHA != shas[2] || commits[2].ReviewID != "R3" {
		t.Fatalf("top commit = %+v; want R3 at %s", commits[2], shas[2])
	}
}

// TestCollectCommits_NilManifest verifies commits still render as uncovered
// before the first review manifest exists.
func TestCollectCommits_NilManifest(t *testing.T) {
	wd, _ := initTestRepo(t, 2)
	commits, err := CollectCommits(context.Background(), wd, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(commits) != 2 {
		t.Fatalf("expected 2 uncovered commits for nil manifest; got %d", len(commits))
	}
	for _, c := range commits {
		if c.ReviewID != "" {
			t.Fatalf("commit %+v has ReviewID; want uncovered", c)
		}
	}
}
