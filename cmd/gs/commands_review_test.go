package main

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// TestReviewTipFromManifest covers the lookup that `gs review split` uses to
// default the new upper review's title to its top commit's subject.
func TestReviewTipFromManifest(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "feat")
	git("config", "user.name", "t")
	git("config", "user.email", "t@x")
	git("commit", "--allow-empty", "-q", "-m", "billing: proration service")
	c1 := git("rev-parse", "HEAD")
	if err := manifest.Save(dir, &manifest.Manifest{
		Branch: "feat", BranchTip: c1,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}},
	}); err != nil {
		t.Fatal(err)
	}

	if got := reviewTipFromManifest(dir, "R1"); got != c1 {
		t.Errorf("reviewTipFromManifest(R1) = %q; want %q", got, c1)
	}
	if got := reviewTipFromManifest(dir, "R9"); got != "" {
		t.Errorf("reviewTipFromManifest(R9) = %q; want empty (no such review)", got)
	}
	// The inherited default title is the tip commit's subject.
	subj, err := commitSubject(context.Background(), dir, c1)
	if err != nil {
		t.Fatal(err)
	}
	if subj != "billing: proration service" {
		t.Errorf("inherited title = %q; want %q", subj, "billing: proration service")
	}
}

// TestCheckReviewOnBranch covers the guard that stops `gs review comment r1`
// from targeting an unrelated global review R1 that isn't on the current stack.
func TestCheckReviewOnBranch(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "feat")
	git("config", "user.name", "t")
	git("config", "user.email", "t@x")
	git("commit", "--allow-empty", "-q", "-m", "c1")
	tip := git("rev-parse", "HEAD")
	// Stack on this branch: R29 (bottom), R30, R31 (top).
	if err := manifest.Save(dir, &manifest.Manifest{
		Branch: "feat", BranchTip: tip,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R29", TipSHA: tip},
			{ReviewID: "R30", TipSHA: tip},
			{ReviewID: "R31", TipSHA: tip},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// On-branch ids resolve cleanly.
	for _, id := range []string{"R29", "R30", "R31"} {
		if err := checkReviewOnBranch(ctx, dir, id); err != nil {
			t.Errorf("checkReviewOnBranch(%s) on-branch should be nil; got %v", id, err)
		}
	}

	// "r1" -> global R1, which isn't on the branch: refuse, name the branch and
	// stack, and suggest the bottom review (stack position 1).
	err := checkReviewOnBranch(ctx, dir, "R1")
	if err == nil {
		t.Fatal("want refusal for off-branch R1; got nil")
	}
	for _, want := range []string{"R1", "feat", "R29", "R30", "R31", "did you mean R29?"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err.Error(), want)
		}
	}

	// "r2" suggests the second review in the stack.
	if err := checkReviewOnBranch(ctx, dir, "R2"); err == nil ||
		!strings.Contains(err.Error(), "did you mean R30?") {
		t.Errorf("r2 should suggest R30; got %v", err)
	}

	// No manifest (different dir) is uncheckable -> nil, never blocks.
	if err := checkReviewOnBranch(ctx, t.TempDir(), "R1"); err != nil {
		t.Errorf("no-manifest dir should defer (nil); got %v", err)
	}

	// Comment, reply and resolve act on any review, but warn when the id's
	// number is a position in this stack: r1 may mean the stack's first.
	if w := positionLikeWarning(ctx, dir, "R1"); !strings.Contains(w, "did you mean R29?") {
		t.Errorf("positionLikeWarning(R1) = %q; want the did-you-mean warning", w)
	}
	for _, id := range []string{"R4", "R30", "R100"} {
		if w := positionLikeWarning(ctx, dir, id); w != "" {
			t.Errorf("positionLikeWarning(%s) = %q; want none (on the stack, or not a position)", id, w)
		}
	}
}

func TestBottomMostReviewIDKeepsBareSubmitIncremental(t *testing.T) {
	dir := t.TempDir()
	if err := manifest.Save(dir, &manifest.Manifest{
		Branch:    "feat",
		BranchTip: strings.Repeat("b", 40),
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R41", TipSHA: strings.Repeat("a", 40)},
			{ReviewID: "R42", TipSHA: strings.Repeat("b", 40)},
		},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := bottomMostReviewID(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got != "R41" {
		t.Fatalf("bare submit target = %s; want bottom review R41", got)
	}
}

// TestEnsureReviewSplittable covers the guard that turns the server's
// misleading "cannot split at the tip" into an accurate unpushed-commits error.
func TestEnsureReviewSplittable(t *testing.T) {
	ctx := context.Background()
	build := func(t *testing.T) (dir string, git func(...string) string, c1, c2 string) {
		t.Helper()
		dir = t.TempDir()
		git = func(args ...string) string {
			t.Helper()
			out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
			if err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
			return strings.TrimSpace(string(out))
		}
		git("init", "-q", "-b", "feat")
		git("config", "user.name", "t")
		git("config", "user.email", "t@x")
		git("commit", "--allow-empty", "-q", "-m", "c1")
		c1 = git("rev-parse", "HEAD")
		git("commit", "--allow-empty", "-q", "-m", "c2")
		c2 = git("rev-parse", "HEAD")
		return dir, git, c1, c2
	}
	save := func(t *testing.T, dir, tip string) {
		t.Helper()
		if err := manifest.Save(dir, &manifest.Manifest{
			Branch: "feat", BranchTip: tip,
			Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}},
		}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("unpushed extension, split below local tip refuses", func(t *testing.T) {
		dir, git, c1, c2 := build(t)
		git("update-ref", "refs/remotes/origin/feat", c1) // pushed tip = c1
		save(t, dir, c2)                                  // R1 local tip = c2 (unpushed)
		err := ensureReviewSplittable(ctx, dir, "R1", c1) // split at the pushed tip
		if err == nil {
			t.Fatal("want refusal for unpushed local extension; got nil")
		}
		for _, want := range []string{"R1", "unpushed", "gs push"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q missing %q", err.Error(), want)
			}
		}
	})

	t.Run("split at the local tip defers to server", func(t *testing.T) {
		dir, git, c1, c2 := build(t)
		git("update-ref", "refs/remotes/origin/feat", c1)
		save(t, dir, c2)
		if err := ensureReviewSplittable(ctx, dir, "R1", c2); err != nil {
			t.Errorf("split at local tip should defer to server; got %v", err)
		}
	})

	t.Run("fully pushed review is not guarded", func(t *testing.T) {
		dir, git, c1, c2 := build(t)
		git("update-ref", "refs/remotes/origin/feat", c2) // pushed tip == local tip
		save(t, dir, c2)
		if err := ensureReviewSplittable(ctx, dir, "R1", c1); err != nil {
			t.Errorf("fully-pushed review should not be guarded; got %v", err)
		}
	})

	t.Run("no origin tracking ref defers to server", func(t *testing.T) {
		dir, _, c1, c2 := build(t)
		save(t, dir, c2)
		if err := ensureReviewSplittable(ctx, dir, "R1", c1); err != nil {
			t.Errorf("missing tracking ref should defer to server; got %v", err)
		}
	})

	t.Run("review not in manifest defers to server", func(t *testing.T) {
		dir, git, c1, c2 := build(t)
		git("update-ref", "refs/remotes/origin/feat", c1)
		save(t, dir, c2)
		if err := ensureReviewSplittable(ctx, dir, "R9", c1); err != nil {
			t.Errorf("unknown review should defer to server; got %v", err)
		}
	})
}

func TestNeedsPrePush(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "feat")
	git("config", "user.name", "t")
	git("config", "user.email", "t@x")
	git("commit", "--allow-empty", "-q", "-m", "c1")
	c1 := git("rev-parse", "HEAD")
	git("update-ref", "refs/remotes/origin/feat", c1)
	git("commit", "--allow-empty", "-q", "-m", "c2")
	c2 := git("rev-parse", "HEAD")

	ctx := context.Background()
	cases := []struct {
		name   string
		branch string
		tip    string
		want   bool
	}{
		{"tip equals tracking ref", "feat", c1, false},
		{"tip ahead of tracking ref", "feat", c2, true},
		{"no tracking ref for branch", "other", c1, true},
		{"empty tip", "feat", "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := needsPrePush(ctx, dir, c.branch, c.tip); got != c.want {
				t.Errorf("needsPrePush(%s, %s) = %v; want %v", c.branch, c.tip, got, c.want)
			}
		})
	}

	// After the tracking ref advances past the tip, no pre-push is needed.
	git("update-ref", "refs/remotes/origin/feat", c2)
	if needsPrePush(ctx, dir, "feat", c1) {
		t.Error("tip already contained in tracking ref should not need a pre-push")
	}

	// originHasBranch is the narrower gate used by `gs commit --review`:
	// only the tracking ref's existence matters, not tip containment.
	if !originHasBranch(ctx, dir, "feat") {
		t.Error("originHasBranch(feat) = false; tracking ref exists")
	}
	if originHasBranch(ctx, dir, "never-pushed") {
		t.Error("originHasBranch(never-pushed) = true; no tracking ref")
	}
}

// --tip names the tip --allow-ci-changes confirms; alone it is a usage
// error, refused before gs talks to the server.
func TestReviewCITipNeedsAllowCIChanges(t *testing.T) {
	err := newCommand().Run(context.Background(), []string{"gs", "review", "ci", "R4", "--tip", "3f9c2a1"})
	if err == nil || !strings.Contains(err.Error(), "--tip needs --allow-ci-changes") {
		t.Fatalf("err = %v; want the usage error", err)
	}
}
