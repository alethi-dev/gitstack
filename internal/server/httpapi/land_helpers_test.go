package httpapi

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// seedTwoCommits initializes a bare repo and writes two commits on a feature
// branch, returning (baseSHA, c1SHA, c2SHA, c2TreeSHA). The base is an empty
// initial commit on main; c1 and c2 are sequential commits with one file each.
func seedTwoCommits(t *testing.T, bare string) (baseSHA, c1, c2, tipTree string) {
	t.Helper()
	mustRun := func(args ...string) string {
		cmd := newGitCmd(bare, args...)
		cmd.Env = append(cmd.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x",
			"GIT_AUTHOR_DATE=2026-05-17T10:00:00Z",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x",
			"GIT_COMMITTER_DATE=2026-05-17T10:00:00Z",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}

	// Initialize bare if not present.
	if err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).Run(); err != nil {
		t.Fatalf("git init: %v", err)
	}

	// base: empty tree commit
	emptyTree := "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	baseSHA = mustRun("commit-tree", emptyTree, "-m", "seed")
	mustRun("update-ref", "refs/heads/main", baseSHA)

	// c1: tree with one blob "a"
	blobA, _ := exec.Command("git", "--git-dir", bare, "hash-object", "-w", "--stdin").CombinedOutput()
	_ = blobA
	// Easier path: use mktree.
	// Create blob A via hash-object stdin.
	pipeBlob := func(content string) string {
		c := newGitCmd(bare, "hash-object", "-w", "--stdin")
		c.Stdin = strings.NewReader(content)
		out, err := c.Output()
		if err != nil {
			t.Fatalf("hash-object: %v", err)
		}
		return strings.TrimSpace(string(out))
	}
	mktree := func(entries string) string {
		c := newGitCmd(bare, "mktree")
		c.Stdin = strings.NewReader(entries)
		out, err := c.Output()
		if err != nil {
			t.Fatalf("mktree: %v", err)
		}
		return strings.TrimSpace(string(out))
	}

	bA := pipeBlob("a contents\n")
	tree1 := mktree("100644 blob " + bA + "\tfileA.txt\n")
	c1 = mustRun("commit-tree", tree1, "-p", baseSHA, "-m", "feat A first")

	bB := pipeBlob("b contents\n")
	tree2 := mktree("100644 blob " + bA + "\tfileA.txt\n100644 blob " + bB + "\tfileB.txt\n")
	c2 = mustRun("commit-tree", tree2, "-p", c1, "-m", "feat B second")
	tipTree = tree2
	return baseSHA, c1, c2, tipTree
}

func TestDefaultSquashMessageIncludesPerCommitSubjects(t *testing.T) {
	t.Parallel()
	bare := filepath.Join(t.TempDir(), "bare.git")
	baseSHA, c1, c2, _ := seedTwoCommits(t, bare)
	rev := &store.Review{
		ReviewID: "R1", Title: "land target",
		Patchsets: []store.Patchset{{
			Num: 1, Kind: "initial",
			BaseSHA: baseSHA, TipSHA: c2,
			CommitSHAs: []string{c1, c2},
		}},
	}
	got := landing.DefaultSquashMessage(context.Background(), bare, rev)
	wantPrefix := "land target\n\n"
	if !strings.HasPrefix(got, wantPrefix) {
		t.Errorf("missing title prefix; got: %q", got)
	}
	if !strings.Contains(got, "* feat A first") {
		t.Errorf("missing subject 1; got: %q", got)
	}
	if !strings.Contains(got, "* feat B second") {
		t.Errorf("missing subject 2; got: %q", got)
	}
}

func TestDefaultSquashMessageEmptyCommits(t *testing.T) {
	t.Parallel()
	rev := &store.Review{
		Title: "only title", Patchsets: []store.Patchset{{}},
	}
	got := landing.DefaultSquashMessage(context.Background(), t.TempDir(), rev)
	if got != "only title" {
		t.Errorf("got %q", got)
	}
}

func TestCommitTreeWithOptionsAttemptsSigning(t *testing.T) {
	t.Parallel()
	bare := filepath.Join(t.TempDir(), "bare.git")
	baseSHA, _, _, tipTree := seedTwoCommits(t, bare)

	_, err := landing.CommitTreeMessageWithOptions(context.Background(), bare, tipTree, baseSHA, "signed", gitcmd.CommitOptions{
		Signing: gitcmd.Signing{
			Enabled: true,
			Format:  "openpgp",
			Program: "false",
		},
	})
	if err == nil {
		t.Fatal("commitTreeMessageWithOptions succeeded; want signing failure from gpg.program=false")
	}
	if !strings.Contains(err.Error(), "gpg failed to sign") {
		t.Fatalf("commitTreeMessageWithOptions error = %v; want gpg signing failure", err)
	}
}

func TestBuildLandedCommitUsesRequestedCommitMessage(t *testing.T) {
	t.Parallel()
	bare := filepath.Join(t.TempDir(), "bare.git")
	baseSHA, c1, c2, tipTree := seedTwoCommits(t, bare)
	rev := &store.Review{
		ReviewID:   "R1",
		Title:      "land target",
		BranchName: "feature",
		BaseBranch: "main",
		Patchsets: []store.Patchset{{
			Num:        1,
			Kind:       "initial",
			BaseSHA:    baseSHA,
			TipSHA:     c2,
			TipTreeSHA: tipTree,
			CommitSHAs: []string{c1, c2},
		}},
	}
	for _, tc := range []struct {
		name      string
		kind      string
		message   string
		wantFirst string
	}{
		{name: "squash", kind: store.MergeKindSquash, message: "custom squash\n\nbody", wantFirst: "custom squash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := landing.BuildLandedCommitWithOptions(context.Background(), bare, rev, &rev.Patchsets[0], baseSHA, tc.kind, tc.message, gitcmd.CommitOptions{})
			if err != nil {
				t.Fatalf("buildLandedCommit: %v", err)
			}
			subject, err := exec.Command("git", "--git-dir", bare, "log", "-1", "--format=%s", got).Output()
			if err != nil {
				t.Fatalf("log subject: %v", err)
			}
			if strings.TrimSpace(string(subject)) != tc.wantFirst {
				t.Fatalf("subject = %q; want %q", strings.TrimSpace(string(subject)), tc.wantFirst)
			}
		})
	}
	// The retired merge kind builds nothing: history is linear.
	if got, err := landing.BuildLandedCommitWithOptions(context.Background(), bare, rev, &rev.Patchsets[0], baseSHA, store.MergeKindMerge, "m", gitcmd.CommitOptions{}); err == nil {
		t.Fatalf("merge kind built %s; want an error", got)
	}
}

// TestBuildLandedHistoryMessageAppliesToTargetNotBottom guards the squash-message
// mapping when landing a multi-review stack. `gs submit R<target>` lands the whole
// stack bottom-up through the target, carrying one caller message. That message
// belongs to the TARGET (the top review the user submitted); the reviews landing
// beneath it must keep their own default squash message. A prior bug applied the
// message to the FIRST (bottom) review instead, mislabeling that commit.
func TestBuildLandedHistoryMessageAppliesToTargetNotBottom(t *testing.T) {
	t.Parallel()
	bare := filepath.Join(t.TempDir(), "bare.git")
	baseSHA, c1, c2, tree2 := seedTwoCommits(t, bare)
	tree1Out, err := exec.Command("git", "--git-dir", bare, "rev-parse", c1+"^{tree}").Output()
	if err != nil {
		t.Fatalf("rev-parse tree1: %v", err)
	}
	tree1 := strings.TrimSpace(string(tree1Out))

	mkRev := func(id, title, tree, tip string) *store.Review {
		return &store.Review{
			ReviewID: id, Title: title, BranchName: "feature", BaseBranch: "main",
			Patchsets: []store.Patchset{{
				Num: 1, Kind: "initial",
				BaseSHA: baseSHA, TipSHA: tip, TipTreeSHA: tree,
				CommitSHAs: []string{tip},
			}},
		}
	}
	plan := &landing.Plan{
		BaseSnapshot: baseSHA,
		Landing: []*store.Review{
			mkRev("R1", "bottom review title", tree1, c1), // lands beneath the target
			mkRev("R2", "top review title", tree2, c2),    // the submitted target
		},
	}
	// A caller message distinct from either review's title (as the UI sends when
	// landing the target). It must land only on the target commit.
	reqMsg := "custom submit message"

	_, landed, err := landing.BuildLandedHistoryWithOptions(
		context.Background(), bare, plan, store.MergeKindSquash, reqMsg, gitcmd.CommitOptions{})
	if err != nil {
		t.Fatalf("BuildLandedHistoryWithOptions: %v", err)
	}
	if len(landed) != 2 {
		t.Fatalf("landed %d reviews, want 2", len(landed))
	}
	subject := func(sha string) string {
		out, err := exec.Command("git", "--git-dir", bare, "log", "-1", "--format=%s", sha).Output()
		if err != nil {
			t.Fatalf("log %s: %v", sha, err)
		}
		return strings.TrimSpace(string(out))
	}
	if got := subject(landed[0].CommitSHA); got != "bottom review title" {
		t.Errorf("bottom review subject = %q; want its own title - the caller message must not leak onto it", got)
	}
	if got := subject(landed[1].CommitSHA); got != reqMsg {
		t.Errorf("target review subject = %q; want the caller message %q", got, reqMsg)
	}
}

// TestBuildLandedCommitStampsCurrentDate guards against the land path stamping a
// fixed date on landed commits (it once hardcoded GIT_AUTHOR_DATE/GIT_COMMITTER_DATE
// to 2026-05-17, so every landed commit reported May regardless of when it landed).
func TestBuildLandedCommitStampsCurrentDate(t *testing.T) {
	t.Parallel()
	bare := filepath.Join(t.TempDir(), "bare.git")
	baseSHA, c1, c2, tipTree := seedTwoCommits(t, bare)
	rev := &store.Review{
		ReviewID:   "R1",
		Title:      "land target",
		BranchName: "feature",
		BaseBranch: "main",
		Patchsets: []store.Patchset{{
			Num: 1, Kind: "initial",
			BaseSHA: baseSHA, TipSHA: c2, TipTreeSHA: tipTree,
			CommitSHAs: []string{c1, c2},
		}},
	}
	start := time.Now().Add(-2 * time.Minute)
	got, err := landing.BuildLandedCommitWithOptions(context.Background(), bare, rev, &rev.Patchsets[0], baseSHA, store.MergeKindSquash, "land it", gitcmd.CommitOptions{})
	if err != nil {
		t.Fatalf("buildLandedCommit: %v", err)
	}
	for _, code := range []string{"%aI", "%cI"} { // author date, committer date
		out, err := exec.Command("git", "--git-dir", bare, "show", "-s", "--format="+code, got).Output()
		if err != nil {
			t.Fatalf("show %s: %v", code, err)
		}
		when, err := time.Parse(time.RFC3339, strings.TrimSpace(string(out)))
		if err != nil {
			t.Fatalf("parse %s %q: %v", code, out, err)
		}
		if when.Before(start) || when.After(time.Now().Add(2*time.Minute)) {
			t.Errorf("landed commit %s = %s; want ~now (not the old hardcoded 2026-05-17)", code, when.Format(time.RFC3339))
		}
	}
}

func TestRebaseSliceOntoTrivialFastForward(t *testing.T) {
	t.Parallel()
	bare := filepath.Join(t.TempDir(), "bare.git")
	baseSHA, _, c2, _ := seedTwoCommits(t, bare)
	patchset := &store.Patchset{
		BaseSHA: baseSHA, TipSHA: c2,
	}
	got, err := landing.RebaseSliceOntoWithOptions(context.Background(), bare, patchset, baseSHA, gitcmd.CommitOptions{})
	if err != nil {
		t.Fatalf("rebaseSliceOnto: %v", err)
	}
	if got != c2 {
		t.Errorf("trivial rebase should return original tip; got %s want %s", got, c2)
	}
}

func TestRebaseSliceOntoReplaysOnNewBase(t *testing.T) {
	t.Parallel()
	bare := filepath.Join(t.TempDir(), "bare.git")
	baseSHA, c1, c2, _ := seedTwoCommits(t, bare)
	// Build a divergent base commit on main that doesn't conflict with c1/c2.
	mustRun := func(args ...string) string {
		cmd := newGitCmd(bare, args...)
		cmd.Env = append(cmd.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x",
			"GIT_AUTHOR_DATE=2026-05-17T10:00:00Z",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x",
			"GIT_COMMITTER_DATE=2026-05-17T10:00:00Z",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	pipeBlob := func(content string) string {
		c := newGitCmd(bare, "hash-object", "-w", "--stdin")
		c.Stdin = strings.NewReader(content)
		out, err := c.Output()
		if err != nil {
			t.Fatalf("hash-object: %v", err)
		}
		return strings.TrimSpace(string(out))
	}
	mktree := func(entries string) string {
		c := newGitCmd(bare, "mktree")
		c.Stdin = strings.NewReader(entries)
		out, err := c.Output()
		if err != nil {
			t.Fatalf("mktree: %v", err)
		}
		return strings.TrimSpace(string(out))
	}
	bX := pipeBlob("unrelated\n")
	tX := mktree("100644 blob " + bX + "\tunrelated.txt\n")
	newBase := mustRun("commit-tree", tX, "-p", baseSHA, "-m", "unrelated base move")

	patchset := &store.Patchset{BaseSHA: baseSHA, TipSHA: c2, CommitSHAs: []string{c1, c2}}
	got, err := landing.RebaseSliceOntoWithOptions(context.Background(), bare, patchset, newBase, gitcmd.CommitOptions{})
	if err != nil {
		t.Fatalf("rebaseSliceOnto: %v", err)
	}
	if got == c2 {
		t.Errorf("expected new tip SHA after replay; got original %s", got)
	}
	// The rebased tip's first parent (-1) and the second-to-tip should preserve subjects.
	subjects, err := exec.Command("git", "--git-dir", bare, "log", "--format=%s", "-2", got).Output()
	if err != nil {
		t.Fatalf("log: %v", err)
	}
	out := string(subjects)
	if !strings.Contains(out, "feat A first") || !strings.Contains(out, "feat B second") {
		t.Errorf("rebased history missing original subjects; got: %q", out)
	}
}

func TestBuildLandedCommitRebaseUsesPatchsetTip(t *testing.T) {
	t.Parallel()
	bare := filepath.Join(t.TempDir(), "bare.git")
	baseSHA, c1, c2, _ := seedTwoCommits(t, bare)
	rev := &store.Review{
		Title: "rebase target",
		Patchsets: []store.Patchset{{
			BaseSHA: baseSHA, TipSHA: c2, CommitSHAs: []string{c1, c2},
		}},
	}
	got, err := landing.BuildLandedCommitWithOptions(context.Background(), bare, rev, &rev.Patchsets[0], baseSHA, store.MergeKindRebase, "", gitcmd.CommitOptions{})
	if err != nil {
		t.Fatalf("buildLandedCommit: %v", err)
	}
	if got != c2 {
		t.Errorf("rebase landed commit should be slice tip when base unchanged; got %s want %s", got, c2)
	}
}

// gitInitAncestry makes a bare repo with two linear commits c1<-c2 and a sibling c3 off c1.
func gitInitAncestry(t *testing.T) (bare, c1, c2, c3 string) {
	t.Helper()
	bare = t.TempDir() + "/a.git"
	run := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"--git-dir", bare}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "--bare")
	emptyTree := run("hash-object", "-w", "-t", "tree", "/dev/null")
	c1 = run("commit-tree", emptyTree, "-m", "c1")
	c2 = run("commit-tree", emptyTree, "-p", c1, "-m", "c2")
	c3 = run("commit-tree", emptyTree, "-p", c1, "-m", "c3")
	return
}

func TestGitIsAncestor(t *testing.T) {
	t.Parallel()
	bare, c1, c2, c3 := gitInitAncestry(t)
	ctx := context.Background()
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{c1, c2, true},  // c1 is ancestor of c2
		{c2, c1, false}, // c2 is not ancestor of c1
		{c2, c3, false}, // siblings
		{c1, c1, true},  // self
	} {
		got, err := landing.GitIsAncestor(ctx, bare, tc.a, tc.b)
		if err != nil {
			t.Fatalf("landing.GitIsAncestor(%s,%s): %v", tc.a, tc.b, err)
		}
		if got != tc.want {
			t.Errorf("landing.GitIsAncestor(%s,%s)=%v want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

// commitFile writes path=content into a commit that inherits all files from parent
// (or starts empty if parent==""), then adds/replaces the specified file.
// Returns the new commit SHA. One git fast-import writes the whole commit.
func commitFile(t *testing.T, bare, parent, path, content string) string {
	t.Helper()
	files := map[string]string{path: content}
	return gittest.WriteCommits(t, bare, gittest.Commit{Parent: parent, Files: files, Message: "c"})[0]
}

func TestTryRebaseSliceCleanAndConflict(t *testing.T) {
	t.Parallel()
	bare := t.TempDir() + "/a.git"
	if err := exec.Command("git", "--git-dir", bare, "init", "--bare").Run(); err != nil {
		t.Fatalf("git init: %v", err)
	}
	ctx := context.Background()

	base0 := commitFile(t, bare, "", "f.txt", "base\n")
	// review slice: base0 -> tipA (edits f.txt)
	tipA := commitFile(t, bare, base0, "f.txt", "review\n")
	// new base that does NOT touch f.txt -> clean rebase
	newBaseClean := commitFile(t, bare, base0, "other.txt", "x\n")
	ps := &store.Patchset{BaseSHA: base0, TipSHA: tipA}

	tip, conflicts, err := landing.TryRebaseSliceWithOptions(ctx, bare, ps, newBaseClean, gitcmd.CommitOptions{})
	if err != nil {
		t.Fatalf("clean rebase err: %v", err)
	}
	if len(conflicts) != 0 || tip == "" {
		t.Fatalf("clean rebase: tip=%q conflicts=%v", tip, conflicts)
	}

	// new base that DOES touch f.txt differently -> conflict
	newBaseConflict := commitFile(t, bare, base0, "f.txt", "mainline\n")
	tip2, conflicts2, err2 := landing.TryRebaseSliceWithOptions(ctx, bare, ps, newBaseConflict, gitcmd.CommitOptions{})
	if err2 != nil {
		t.Fatalf("conflict rebase should not hard-error: %v", err2)
	}
	if len(conflicts2) == 0 {
		t.Fatalf("expected conflict files, got none (tip=%q)", tip2)
	}
	found := false
	for _, f := range conflicts2 {
		if f == "f.txt" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected f.txt in conflicts, got %v", conflicts2)
	}
}
