package stackbase

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

const sha = "0123456789abcdef0123456789abcdef01234567"

func newRepo(t *testing.T) string {
	t.Helper()
	wd := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", "--initial-branch=main", wd).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	return wd
}

func TestResolveOrder(t *testing.T) {
	ctx := context.Background()
	wd := newRepo(t)

	if got := ForManifest(ctx, wd, "origin", "feat", nil); got != "main" {
		t.Errorf("no manifest, no pending: base = %q, want the default main", got)
	}

	if err := SetPending(wd, "feat", "release/1.x"); err != nil {
		t.Fatal(err)
	}
	if got := ForManifest(ctx, wd, "origin", "feat", nil); got != "release/1.x" {
		t.Errorf("pending: base = %q, want release/1.x", got)
	}
	if got := ForManifest(ctx, wd, "origin", "other", nil); got != "main" {
		t.Errorf("another branch's pending base leaked: %q", got)
	}

	carved := &manifest.Manifest{Branch: "feat", BranchTip: sha, Base: "release/2.x",
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: sha}}}
	if got := ForManifest(ctx, wd, "origin", "feat", carved); got != "release/2.x" {
		t.Errorf("manifest base: base = %q, want release/2.x over the pending one", got)
	}

	// A stack with reviews and no base follows the default: a pending base
	// only seeds a branch's first review.
	carved.Base = ""
	if got := ForManifest(ctx, wd, "origin", "feat", carved); got != "main" {
		t.Errorf("carved stack without base: base = %q, want main", got)
	}

	if err := ClearPending(wd, "feat"); err != nil {
		t.Fatal(err)
	}
	if got := Pending(wd, "feat"); got != "" {
		t.Errorf("pending after clear = %q", got)
	}
}

func TestSetPendingRejectsBadNames(t *testing.T) {
	wd := newRepo(t)
	if err := SetPending(wd, "feat", "-x"); err == nil {
		t.Error("accepted an option-shaped base")
	}
}

func TestCheckBuiltOn(t *testing.T) {
	ctx := context.Background()
	wd := newRepo(t)
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", wd, "-c", "user.name=t", "-c", "user.email=t@x"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	commit := func(msg string) string {
		git("commit", "-q", "--allow-empty", "-m", msg)
		return strings.TrimSpace(git("rev-parse", "HEAD"))
	}
	cut := commit("seed")
	git("checkout", "-q", "-b", "release")
	git("update-ref", "refs/remotes/origin/release", commit("release fix"))
	git("checkout", "-q", "main")
	git("update-ref", "refs/remotes/origin/main", commit("main only"))
	_ = cut

	// Built on main: refused for release, fine for main itself.
	git("checkout", "-q", "-b", "on-main", "origin/main")
	commit("work")
	if err := CheckBuiltOn(ctx, wd, "HEAD", "release", "main"); err == nil || !strings.Contains(err.Error(), "gs worktree add <branch> --base origin/release") {
		t.Errorf("branch on main targeting release: err = %v, want the built-on refusal", err)
	}
	if err := CheckBuiltOn(ctx, wd, "HEAD", "main", "main"); err != nil {
		t.Errorf("trunk base refused: %v", err)
	}
	// Built on release: fine.
	git("checkout", "-q", "-b", "on-release", "origin/release")
	commit("work")
	if err := CheckBuiltOn(ctx, wd, "HEAD", "release", "main"); err != nil {
		t.Errorf("branch on release refused: %v", err)
	}
}

func TestForkRefs(t *testing.T) {
	ctx := context.Background()
	wd := newRepo(t)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", wd, "-c", "user.name=t", "-c", "user.email=t@x"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("commit", "-q", "--allow-empty", "-m", "seed")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	git("update-ref", "refs/remotes/origin/release", "HEAD")

	got := ForkRefs(ctx, wd, "origin", "feat", "release", "", "main", "gone", "release")
	want := []string{"refs/remotes/origin/main", "refs/remotes/origin/release"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("ForkRefs = %v, want %v (trunk first, no duplicates, missing refs skipped)", got, want)
	}
	if got := ForkRefs(ctx, wd, "origin", "release", "release"); strings.Join(got, " ") != "refs/remotes/origin/main" {
		t.Errorf("ForkRefs for the base's own branch = %v, want only origin/main", got)
	}
}
