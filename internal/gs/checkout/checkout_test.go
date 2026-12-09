package checkout

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

func setupWorktree(t *testing.T) (workdir, headSHA string) {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"-c", "user.name=t", "-c", "user.email=t@x", "commit", "--allow-empty", "-m", "seed"},
	} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	headBytes, _ := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	return dir, string(headBytes[:40])
}

func TestCheckoutSHADetaches(t *testing.T) {
	wd, sha := setupWorktree(t)
	if err := Checkout(context.Background(), wd, sha); err != nil {
		t.Fatal(err)
	}
	out, _ := exec.Command("git", "-C", wd, "symbolic-ref", "--quiet", "--short", "HEAD").Output()
	if string(out) != "" {
		t.Errorf("HEAD not detached: %s", out)
	}
	if lb, _ := manifest.LoadLastBranch(wd); lb != "main" {
		t.Errorf("last-branch = %q, want main", lb)
	}
}

func TestCheckoutBranchSwitchesBranch(t *testing.T) {
	wd, _ := setupWorktree(t)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	runGit(t, wd, "checkout", "-q", "main")
	if _, err := CheckoutWithOptions(context.Background(), wd, "feature", CheckoutOpts{}); err != nil {
		t.Fatalf("Checkout feature: %v", err)
	}
	if got := gitOut(t, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "feature" {
		t.Fatalf("HEAD = %q, want feature", got)
	}
}

func TestCheckoutMissingNameCreatesBranch(t *testing.T) {
	wd, _ := setupWorktree(t)
	res, err := CheckoutWithOptions(context.Background(), wd, "feature", CheckoutOpts{})
	if err != nil {
		t.Fatalf("Checkout feature: %v", err)
	}
	if !res.SwitchedBranch {
		t.Fatalf("Checkout feature result = %+v, want branch switch", res)
	}
	if got := gitOut(t, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "feature" {
		t.Fatalf("HEAD = %q, want feature", got)
	}
}

func TestCheckoutExistingBranchFromMainCarriesLocalMainCommit(t *testing.T) {
	wd, _ := setupWorktree(t)
	addOriginMain(t, wd)
	runGit(t, wd, "checkout", "-q", "-b", "feature")
	runGit(t, wd, "checkout", "-q", "main")

	writeFile(t, wd, "change.txt", "change\n")
	runGit(t, wd, "add", "change.txt")
	runGit(t, wd, "commit", "-q", "-m", "change")
	mainTip := gitOut(t, wd, "rev-parse", "HEAD")

	res, err := CheckoutWithOptions(context.Background(), wd, "feature", CheckoutOpts{})
	if err != nil {
		t.Fatalf("Checkout feature: %v", err)
	}
	if !res.SwitchedBranch {
		t.Fatalf("Checkout feature result = %+v, want branch switch", res)
	}
	if got := gitOut(t, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "feature" {
		t.Fatalf("HEAD = %q, want feature", got)
	}
	if got := gitOut(t, wd, "rev-parse", "HEAD"); got != mainTip {
		t.Fatalf("feature tip = %s, want main tip %s", got, mainTip)
	}
}

// A review-like name that fails resolution must NOT fall through to branch
// creation; the error must name the --branch escape. Flipped from the
// earlier behavior, which silently created the branch. See
// TestCheckoutStackShapedRefDoesNotCreateBranch for the full shape matrix.
func TestCheckoutMissingReviewLikeNameRefusesWithBranchHint(t *testing.T) {
	wd, _ := setupWorktree(t)
	_, err := CheckoutWithOptions(context.Background(), wd, "R999", CheckoutOpts{})
	if err == nil {
		t.Fatal("Checkout R999 with no resolvable review must error")
	}
	if !strings.Contains(err.Error(), "gs checkout --branch R999") {
		t.Fatalf("error must name the --branch escape; got %q", err)
	}
}

func TestCheckoutReviewWinsOverBranchConflict(t *testing.T) {
	wd, sha := setupWorktree(t)
	runGit(t, wd, "checkout", "-q", "-b", "R1")
	runGit(t, wd, "checkout", "-q", "main")
	m := &manifest.Manifest{
		Branch:    "main",
		BranchTip: sha,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: sha}},
	}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}
	res, err := CheckoutWithOptions(context.Background(), wd, "R1", CheckoutOpts{})
	if err != nil {
		t.Fatalf("Checkout R1: %v", err)
	}
	if !res.Detached {
		t.Fatalf("Checkout R1 result = %+v, want detached review checkout", res)
	}
	if got := gitOutAllowErr(t, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "" {
		t.Fatalf("HEAD = %q, want detached", got)
	}
}

func TestCheckoutBranchFlagWinsOverReviewConflict(t *testing.T) {
	wd, sha := setupWorktree(t)
	runGit(t, wd, "checkout", "-q", "-b", "R1")
	runGit(t, wd, "checkout", "-q", "main")
	m := &manifest.Manifest{
		Branch:    "main",
		BranchTip: sha,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: sha}},
	}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}
	res, err := CheckoutWithOptions(context.Background(), wd, "R1", CheckoutOpts{Branch: true})
	if err != nil {
		t.Fatalf("Checkout --branch R1: %v", err)
	}
	if !res.SwitchedBranch {
		t.Fatalf("Checkout --branch R1 result = %+v, want branch switch", res)
	}
	if got := gitOut(t, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "R1" {
		t.Fatalf("HEAD = %q, want branch R1", got)
	}
}

func TestCheckoutBranchFlagCreatesReviewLikeBranch(t *testing.T) {
	wd, sha := setupWorktree(t)
	m := &manifest.Manifest{
		Branch:    "main",
		BranchTip: sha,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: sha}},
	}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}
	res, err := CheckoutWithOptions(context.Background(), wd, "R1", CheckoutOpts{Branch: true})
	if err != nil {
		t.Fatalf("Checkout --branch R1: %v", err)
	}
	if !res.SwitchedBranch {
		t.Fatalf("Checkout --branch R1 result = %+v, want branch switch", res)
	}
	if got := gitOut(t, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "R1" {
		t.Fatalf("HEAD = %q, want branch R1", got)
	}
}

func TestSwitchCreatesBranch(t *testing.T) {
	wd, _ := setupWorktree(t)
	if err := Switch(context.Background(), wd, "feature", SwitchOpts{Create: true}); err != nil {
		t.Fatalf("Switch -c feature: %v", err)
	}
	if got := gitOut(t, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "feature" {
		t.Fatalf("HEAD = %q, want feature", got)
	}
}

// A start point shaped like an option never reaches git as one.
func TestSwitchRefusesOptionShapedStartPoint(t *testing.T) {
	wd, _ := setupWorktree(t)
	err := Switch(context.Background(), wd, "feature", SwitchOpts{Create: true, StartPoint: "--orphan"})
	if err == nil || !strings.Contains(err.Error(), "not a commit") {
		t.Fatalf("Switch -c feature --orphan = %v; want a refusal", err)
	}
	if got := gitOut(t, wd, "symbolic-ref", "--quiet", "--short", "HEAD"); got != "main" {
		t.Fatalf("HEAD = %q, want main", got)
	}
}

func TestReturnReAttaches(t *testing.T) {
	wd, sha := setupWorktree(t)
	if err := Checkout(context.Background(), wd, sha); err != nil {
		t.Fatal(err)
	}
	if err := Return(context.Background(), wd, ReturnOpts{}); err != nil {
		t.Fatalf("Return: %v", err)
	}
	out, _ := exec.Command("git", "-C", wd, "symbolic-ref", "--quiet", "--short", "HEAD").Output()
	if string(out) != "main\n" {
		t.Errorf("HEAD = %q, want main", out)
	}
}

func TestReturnRefusesDirtyWithoutDiscard(t *testing.T) {
	wd, sha := setupWorktree(t)
	Checkout(context.Background(), wd, sha)
	os.WriteFile(filepath.Join(wd, "dirty.txt"), []byte("oops"), 0o644)
	exec.Command("git", "-C", wd, "add", "dirty.txt").Run()
	if err := Return(context.Background(), wd, ReturnOpts{}); err == nil {
		t.Errorf("dirty worktree accepted without --discard")
	}
	if err := Return(context.Background(), wd, ReturnOpts{Discard: true}); err != nil {
		t.Errorf("--discard rejected: %v", err)
	}
}

func TestCheckoutReviewIDResolvesViaManifest(t *testing.T) {
	wd, sha := setupWorktree(t)
	m := &manifest.Manifest{
		Branch:    "main",
		BranchTip: sha,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: sha}},
	}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}
	if err := Checkout(context.Background(), wd, "R1"); err != nil {
		t.Fatalf("Checkout R1: %v", err)
	}
}

func TestSplitReviewExpr(t *testing.T) {
	cases := map[string]struct{ base, suffix string }{
		"R1":     {"R1", ""},
		"R142~1": {"R142", "~1"},
		"R7^":    {"R7", "^"},
		"R0@~3":  {"R0", "@~3"},
	}
	for in, want := range cases {
		b, s := splitReviewExpr(in)
		if b != want.base || s != want.suffix {
			t.Errorf("split(%q) = (%q,%q), want (%q,%q)", in, b, s, want.base, want.suffix)
		}
	}
}

func runGit(t *testing.T, wd string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", wd}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func addOriginMain(t *testing.T, wd string) {
	t.Helper()
	remote := filepath.Join(t.TempDir(), "origin.git")
	cmd := exec.Command("git", "init", "--bare", "-q", "-b", "main", remote)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init bare: %v\n%s", err, out)
	}
	runGit(t, wd, "remote", "add", "origin", remote)
	runGit(t, wd, "push", "-q", "origin", "main")
}

func writeFile(t *testing.T, wd, name, body string) {
	t.Helper()
	path := filepath.Join(wd, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func gitOut(t *testing.T, wd string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", wd}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func gitOutAllowErr(t *testing.T, wd string, args ...string) string {
	t.Helper()
	out, _ := exec.Command("git", append([]string{"-C", wd}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(out))
}
