package rangeparse

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// setupRepo creates a new git repo in a temp dir and returns its path.
// It configures the user identity needed for commits.
func setupRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	must := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	must("init", "-q", "-b", "main")
	must("config", "user.name", "t")
	must("config", "user.email", "t@x")
	return dir
}

// addCommit creates an empty commit with the given message and returns its SHA.
func addCommit(t *testing.T, dir, msg string) string {
	t.Helper()
	cmd := exec.Command("git", "-C", dir, "commit", "--allow-empty", "-m", msg)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("commit %q: %v\n%s", msg, err, out)
	}
	sha, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("rev-parse HEAD: %v", err)
	}
	return strings.TrimSpace(string(sha))
}

// saveManifest saves the manifest for testing.
func saveManifest(t *testing.T, dir string, m *manifest.Manifest) {
	t.Helper()
	if err := manifest.Save(dir, m); err != nil {
		t.Fatalf("manifest.Save: %v", err)
	}
}

// shaOf returns the full sha of a git ref in dir.
func shaOf(t *testing.T, dir, ref string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", ref).Output()
	if err != nil {
		t.Fatalf("rev-parse %q: %v", ref, err)
	}
	return strings.TrimSpace(string(out))
}

// TestResolveCNumRange resolves c1..c3 with 3 uncovered commits.
func TestResolveCNumRange(t *testing.T) {
	dir := setupRepo(t)
	// Create seed commit on main to serve as the default branch base.
	seed := addCommit(t, dir, "seed")

	// Set origin/main to point to seed so inferDefaultBranch finds it.
	exec.Command("git", "-C", dir, "update-ref", "refs/remotes/origin/main", seed).Run()

	c1 := addCommit(t, dir, "commit1")
	c2 := addCommit(t, dir, "commit2")
	_ = c2
	c3 := addCommit(t, dir, "commit3")

	// No manifest — uncovered base is merge-base with origin/main = seed.
	got, err := Resolve(context.Background(), dir, "c1..c3", 0)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	// c1 is the oldest uncovered commit; c3 is the newest.
	if !strings.HasSuffix(got, ".."+c3) {
		t.Errorf("tip = %q; want suffix ..%s", got, c3)
	}
	if !strings.HasPrefix(got, c1+"..") {
		t.Errorf("base = %q; want prefix %s..", got, c1)
	}
}

// TestResolveCNumSingle resolves a single positional c<n> to the range
// (parent(c<n>), c<n>]. So `create c1` resolves to seed..c1 — the
// one-commit range covering c1 itself.
func TestResolveCNumSingle(t *testing.T) {
	dir := setupRepo(t)
	seed := addCommit(t, dir, "seed")
	exec.Command("git", "-C", dir, "update-ref", "refs/remotes/origin/main", seed).Run()
	c1 := addCommit(t, dir, "commit1")

	got, err := Resolve(context.Background(), dir, "c1", 0)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	parts := strings.SplitN(got, "..", 2)
	if len(parts) != 2 {
		t.Fatalf("expected '..' in result %q", got)
	}
	if parts[0] != seed || parts[1] != c1 {
		t.Errorf("got %q; want %s..%s", got, seed, c1)
	}
}

// TestResolveCNumSingleCoversOnlyThatCommit verifies the bare-endpoint
// semantic: with 3 commits on the branch (c1, c2, c3) and HEAD at c3, the
// call `Resolve("c2")` returns the git range string `c1..c2`. In git
// rev-range syntax that range is exclusive on the left, so the only commit
// inside the slice is c2 — c1 is the *base sha* of the range string, not
// part of the review. "Through HEAD" must be written explicitly: c2..HEAD.
func TestResolveCNumSingleCoversOnlyThatCommit(t *testing.T) {
	dir := setupRepo(t)
	seed := addCommit(t, dir, "seed")
	exec.Command("git", "-C", dir, "update-ref", "refs/remotes/origin/main", seed).Run()
	c1 := addCommit(t, dir, "c1")
	c2 := addCommit(t, dir, "c2")
	_ = addCommit(t, dir, "c3")

	got, err := Resolve(context.Background(), dir, "c2", 0)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	parts := strings.SplitN(got, "..", 2)
	if parts[0] != c1 || parts[1] != c2 {
		t.Errorf("got %q; want %s..%s (range string base=c1, tip=c2; slice={c2})", got, c1, c2)
	}
}

// TestResolveCNumThroughHEAD verifies the explicit through-head form:
// `Resolve("c1..HEAD")` resolves both endpoints with unchanged A..B
// semantics — after c1, through HEAD inclusive (slice = {c2, c3}). This is
// how "everything above the previous review tip" is written now that a bare
// endpoint means a single commit.
func TestResolveCNumThroughHEAD(t *testing.T) {
	dir := setupRepo(t)
	seed := addCommit(t, dir, "seed")
	exec.Command("git", "-C", dir, "update-ref", "refs/remotes/origin/main", seed).Run()
	_ = addCommit(t, dir, "c1")
	_ = addCommit(t, dir, "c2")
	c3 := addCommit(t, dir, "c3")

	got, err := Resolve(context.Background(), dir, "c1..HEAD", 0)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	c1 := shaOf(t, dir, "HEAD~2")
	want := c1 + ".." + c3
	if got != want {
		t.Errorf("got %q; want %q", got, want)
	}
}

// TestResolveEmptyExprWithReviews resolves an empty expr when there is a
// manifest with reviews; base should be the topmost review tip.
func TestResolveEmptyExprWithReviews(t *testing.T) {
	dir := setupRepo(t)
	_ = addCommit(t, dir, "seed")
	r1tip := addCommit(t, dir, "review1-commit")
	head := addCommit(t, dir, "uncovered")

	// Save a manifest with one review whose tip is r1tip.
	saveManifest(t, dir, &manifest.Manifest{
		Branch:    "main",
		BranchTip: r1tip,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: r1tip},
		},
	})

	got, err := Resolve(context.Background(), dir, "", 0)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	want := r1tip + ".." + head
	if got != want {
		t.Errorf("got %q; want %q", got, want)
	}
}

// TestResolveEmptyExprNoReviews resolves an empty expr when there are no
// reviews; base should be the merge-base with origin/main.
func TestResolveEmptyExprNoReviews(t *testing.T) {
	dir := setupRepo(t)
	seed := addCommit(t, dir, "seed")
	exec.Command("git", "-C", dir, "update-ref", "refs/remotes/origin/main", seed).Run()
	_ = addCommit(t, dir, "uncovered1")
	head := addCommit(t, dir, "uncovered2")

	got, err := Resolve(context.Background(), dir, "", 0)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !strings.HasPrefix(got, seed+"..") {
		t.Errorf("got %q; want %s.. prefix", got, seed)
	}
	if !strings.HasSuffix(got, ".."+head) {
		t.Errorf("got %q; want ..%s suffix", got, head)
	}
}

// TestResolveEmptyExprNoReviewsNoDefaultBranch returns ErrUncoveredBaseUnknown
// when there are no reviews and no discoverable default branch.
func TestResolveEmptyExprNoReviewsNoDefaultBranch(t *testing.T) {
	dir := setupRepo(t)
	_ = addCommit(t, dir, "seed")
	// No origin remote, no manifest reviews.

	_, err := Resolve(context.Background(), dir, "", 0)
	if !errors.Is(err, ErrUncoveredBaseUnknown) {
		t.Errorf("err = %v; want ErrUncoveredBaseUnknown", err)
	}
}

// TestResolveEmptyExprNoUncoveredCommits returns ErrNoUncoveredCommits when
// the uncovered region is empty (all commits are already in reviews).
func TestResolveEmptyExprNoUncoveredCommits(t *testing.T) {
	dir := setupRepo(t)
	_ = addCommit(t, dir, "seed")
	tip := addCommit(t, dir, "reviewed-commit")

	// Manifest's last review tip equals HEAD, so nothing is uncovered.
	saveManifest(t, dir, &manifest.Manifest{
		Branch:    "main",
		BranchTip: tip,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: tip},
		},
	})

	_, err := Resolve(context.Background(), dir, "", 0)
	if !errors.Is(err, ErrNoUncoveredCommits) {
		t.Errorf("err = %v; want ErrNoUncoveredCommits", err)
	}
}

// TestResolveLast2 resolves --last 2 when exactly 2 commits are uncovered.
// In that case it returns the full uncovered range (same as a no-arg create).
func TestResolveLast2(t *testing.T) {
	dir := setupRepo(t)
	seed := addCommit(t, dir, "seed")
	exec.Command("git", "-C", dir, "update-ref", "refs/remotes/origin/main", seed).Run()
	_ = addCommit(t, dir, "a")
	_ = addCommit(t, dir, "b")
	head := shaOf(t, dir, "HEAD")

	got, err := Resolve(context.Background(), dir, "", 2)
	if err != nil {
		t.Fatalf("Resolve --last 2: %v", err)
	}
	want := seed + ".." + head
	if got != want {
		t.Errorf("got %q; want %q", got, want)
	}
}

// TestResolveLastMismatchErrors returns ErrLastMismatch when --last N differs
// from the actual uncovered commit count. Using HEAD~N blindly would create a
// gap between the previous review's tip and the new review's base.
func TestResolveLastMismatchErrors(t *testing.T) {
	dir := setupRepo(t)
	seed := addCommit(t, dir, "seed")
	exec.Command("git", "-C", dir, "update-ref", "refs/remotes/origin/main", seed).Run()
	_ = addCommit(t, dir, "a")
	_ = addCommit(t, dir, "b")
	_ = addCommit(t, dir, "c")

	// 3 uncovered commits, --last 1 should error.
	_, err := Resolve(context.Background(), dir, "", 1)
	if !errors.Is(err, ErrLastMismatch) {
		t.Errorf("err = %v; want ErrLastMismatch", err)
	}
}

// TestResolveLastWithExpr returns ErrConflictingArgs when both --last and expr are set.
func TestResolveLastWithExpr(t *testing.T) {
	dir := setupRepo(t)
	_ = addCommit(t, dir, "seed")

	_, err := Resolve(context.Background(), dir, "c1..c2", 1)
	if !errors.Is(err, ErrConflictingArgs) {
		t.Errorf("err = %v; want ErrConflictingArgs", err)
	}
}

// TestResolveCommitNumOutOfRange returns ErrCommitNumOutOfRange for c99 when
// the uncovered region has fewer than 99 commits.
func TestResolveCommitNumOutOfRange(t *testing.T) {
	dir := setupRepo(t)
	seed := addCommit(t, dir, "seed")
	exec.Command("git", "-C", dir, "update-ref", "refs/remotes/origin/main", seed).Run()
	_ = addCommit(t, dir, "one")

	_, err := Resolve(context.Background(), dir, "c99", 0)
	if !errors.Is(err, ErrCommitNumOutOfRange) {
		t.Errorf("err = %v; want ErrCommitNumOutOfRange", err)
	}
}

// TestResolveBareShaThroughRevParse verifies that a bare SHA falls through to
// git rev-parse and covers just that commit (consistent with the c<n>
// single-endpoint rule): range = (parent(sha), sha], even when more commits
// sit above it.
func TestResolveBareShaThroughRevParse(t *testing.T) {
	dir := setupRepo(t)
	seed := addCommit(t, dir, "seed")
	exec.Command("git", "-C", dir, "update-ref", "refs/remotes/origin/main", seed).Run()
	target := addCommit(t, dir, "target")
	_ = addCommit(t, dir, "above") // HEAD is above target; must NOT be covered

	got, err := Resolve(context.Background(), dir, target, 0)
	if err != nil {
		t.Fatalf("Resolve bare sha: %v", err)
	}
	parts := strings.SplitN(got, "..", 2)
	if len(parts) != 2 || parts[0] != seed || parts[1] != target {
		t.Errorf("got %q; want %s..%s", got, seed, target)
	}
}

// TestResolveHeadTildeRange resolves a HEAD~2..HEAD expression via git rev-parse.
func TestResolveHeadTildeRange(t *testing.T) {
	dir := setupRepo(t)
	_ = addCommit(t, dir, "seed")
	_ = addCommit(t, dir, "a")
	_ = addCommit(t, dir, "b")
	head := shaOf(t, dir, "HEAD")
	head2 := shaOf(t, dir, "HEAD~2")

	got, err := Resolve(context.Background(), dir, "HEAD~2..HEAD", 0)
	if err != nil {
		t.Fatalf("Resolve HEAD~2..HEAD: %v", err)
	}
	want := head2 + ".." + head
	if got != want {
		t.Errorf("got %q; want %q", got, want)
	}
}

// TestResolveEndpoint verifies ResolveEndpoint resolves a c<n> endpoint.
func TestResolveEndpoint(t *testing.T) {
	dir := setupRepo(t)
	seed := addCommit(t, dir, "seed")
	exec.Command("git", "-C", dir, "update-ref", "refs/remotes/origin/main", seed).Run()
	c1 := addCommit(t, dir, "commit1")

	got, err := ResolveEndpoint(context.Background(), dir, "c1")
	if err != nil {
		t.Fatalf("ResolveEndpoint: %v", err)
	}
	if got != c1 {
		t.Errorf("got %q; want %q", got, c1)
	}
}
