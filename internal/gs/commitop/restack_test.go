package commitop

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

func TestAmendFromNestedDirectoryUpdatesRootManifest(t *testing.T) {
	wd, _, oldTip := buildStack(t)
	nested := filepath.Join(wd, "marketing")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	gittest.WriteFile(t, wd, "c2.txt", "two amended\n")
	gittest.Git(t, wd, "add", "c2.txt")

	if _, err := Amend(context.Background(), Opts{Workdir: nested, NoEdit: true}); err != nil {
		t.Fatalf("Amend from nested directory: %v", err)
	}
	m, err := manifest.Load(wd)
	if err != nil {
		t.Fatal(err)
	}
	newTip := gittest.Git(t, wd, "rev-parse", "HEAD")
	if newTip == oldTip || m.BranchTip != newTip || m.Reviews[1].TipSHA != newTip {
		t.Fatalf("root manifest was not remapped: old=%s new=%s manifest=%+v", oldTip, newTip, m)
	}
	if _, err := os.Stat(filepath.Join(nested, manifest.Dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nested .gitstack created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(nested, ".gitignore")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("nested .gitignore changed: %v", err)
	}
}

// buildStack creates main(seed) → feature with commits c1, c2 and a manifest
// R1→c1, R2→c2. Returns the workdir plus c1 and c2 SHAs.
func buildStack(t *testing.T) (wd, c1, c2 string) {
	t.Helper()
	wd = setupWT(t) // main has a seed commit
	gittest.Git(t, wd, "checkout", "-q", "-b", "feature")
	gittest.WriteFile(t, wd, "c1.txt", "one\n")
	gittest.Git(t, wd, "add", "c1.txt")
	gittest.Git(t, wd, "commit", "-q", "-m", "c1")
	c1 = gittest.Git(t, wd, "rev-parse", "HEAD")
	gittest.WriteFile(t, wd, "c2.txt", "two\n")
	gittest.Git(t, wd, "add", "c2.txt")
	gittest.Git(t, wd, "commit", "-q", "-m", "c2")
	c2 = gittest.Git(t, wd, "rev-parse", "HEAD")
	m := &manifest.Manifest{
		Branch:    "feature",
		BranchTip: c2,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: c1},
			{ReviewID: "R2", TipSHA: c2},
		},
	}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatalf("manifest.Save: %v", err)
	}
	return wd, c1, c2
}

// advanceMain commits body to path on main and returns main's new SHA, leaving
// feature checked out.
func advanceMain(t *testing.T, wd, path, body string) string {
	t.Helper()
	gittest.Git(t, wd, "checkout", "-q", "main")
	gittest.WriteFile(t, wd, path, body)
	gittest.Git(t, wd, "add", path)
	gittest.Git(t, wd, "commit", "-q", "-m", "main advance")
	sha := gittest.Git(t, wd, "rev-parse", "HEAD")
	gittest.Git(t, wd, "checkout", "-q", "feature")
	return sha
}

func isAncestor(wd, ancestor, descendant string) bool {
	return exec.Command("git", "-C", wd, "merge-base", "--is-ancestor", ancestor, descendant).Run() == nil
}

func TestRestackOntoCleanMovesStackToNewBase(t *testing.T) {
	wd, _, _ := buildStack(t)
	b1 := advanceMain(t, wd, "unrelated.txt", "x\n")

	res, err := RestackOnto(context.Background(), wd, b1)
	if err != nil {
		t.Fatalf("RestackOnto: %v", err)
	}
	if len(res.Rebased) != 2 {
		t.Fatalf("Rebased = %v, want 2 reviews", res.Rebased)
	}
	if !isAncestor(wd, b1, "refs/heads/feature") {
		t.Fatalf("feature not rebased onto new base")
	}
	m, err := manifest.LoadForBranch(wd, "feature")
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}
	tip := gittest.Git(t, wd, "rev-parse", "refs/heads/feature")
	if m.BranchTip != tip {
		t.Fatalf("BranchTip %s != branch tip %s", m.BranchTip, tip)
	}
	for _, r := range m.Reviews {
		if !isAncestor(wd, b1, r.TipSHA) {
			t.Fatalf("review %s tip %s not on new base", r.ReviewID, r.TipSHA)
		}
	}
}

func TestRestackOntoNoopWhenBaseUnchanged(t *testing.T) {
	wd, _, c2 := buildStack(t)
	mainSHA := gittest.Git(t, wd, "rev-parse", "main")
	res, err := RestackOnto(context.Background(), wd, mainSHA)
	if err != nil {
		t.Fatalf("RestackOnto: %v", err)
	}
	if len(res.Rebased) != 0 {
		t.Fatalf("expected no-op, got Rebased=%v", res.Rebased)
	}
	if got := gittest.Git(t, wd, "rev-parse", "refs/heads/feature"); got != c2 {
		t.Fatalf("branch tip moved on a no-op: %s != %s", got, c2)
	}
}

func TestRestackConflictThenContinue(t *testing.T) {
	wd, _, _ := buildStack(t)
	// advance main touching the SAME file c1.txt → conflict when c1 replays
	b1 := advanceMain(t, wd, "c1.txt", "main-side\n")

	_, err := RestackOnto(context.Background(), wd, b1)
	if !errors.Is(err, ErrRebaseConflict) {
		t.Fatalf("want ErrRebaseConflict, got %v", err)
	}
	if !gsstate.RebaseInProgress(wd) {
		t.Fatalf("expected rebase-in-progress marker")
	}
	// resolve by writing a merged file and staging it
	gittest.WriteFile(t, wd, "c1.txt", "resolved\n")
	gittest.Git(t, wd, "add", "c1.txt")
	if _, err := Continue(context.Background(), wd); err != nil {
		t.Fatalf("Continue: %v", err)
	}
	if gsstate.RebaseInProgress(wd) {
		t.Fatalf("marker should be cleared after Continue")
	}
	m, err := manifest.LoadForBranch(wd, "feature")
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}
	tip := gittest.Git(t, wd, "rev-parse", "refs/heads/feature")
	if m.BranchTip != tip {
		t.Fatalf("BranchTip not remapped after Continue: %s vs %s", m.BranchTip, tip)
	}
	if !isAncestor(wd, b1, "refs/heads/feature") {
		t.Fatalf("feature not on new base after Continue")
	}
}

func TestRestackOntoKeepsAlreadyLandedCommitWithoutCorruption(t *testing.T) {
	wd, _, _ := buildStack(t)
	// main independently lands c1's EXACT change (c1.txt="one\n"), so replaying
	// c1 onto the new base produces an empty commit. --empty=keep must keep it
	// (count preserved) so the positional tip remap stays correct.
	b1 := advanceMain(t, wd, "c1.txt", "one\n")

	res, err := RestackOnto(context.Background(), wd, b1)
	if err != nil {
		t.Fatalf("RestackOnto: %v", err)
	}
	if len(res.Rebased) != 2 {
		t.Fatalf("Rebased = %v, want both reviews (no commit dropped)", res.Rebased)
	}
	if n := gittest.Git(t, wd, "rev-list", "--count", b1+"..refs/heads/feature"); n != "2" {
		t.Fatalf("commit count above new base = %s, want 2 (empty commit kept, not dropped)", n)
	}
	m, err := manifest.LoadForBranch(wd, "feature")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Reviews) != 2 || m.Reviews[0].TipSHA == m.Reviews[1].TipSHA {
		t.Fatalf("review tips collapsed onto the same commit (corruption): %+v", m.Reviews)
	}
	for _, r := range m.Reviews {
		if !isAncestor(wd, b1, r.TipSHA) {
			t.Fatalf("review %s tip %s not on the new base", r.ReviewID, r.TipSHA)
		}
	}
	if m.BranchTip != gittest.Git(t, wd, "rev-parse", "refs/heads/feature") {
		t.Fatal("manifest BranchTip not updated to the branch tip")
	}
}

func TestRestackAbortRestoresManifest(t *testing.T) {
	wd, _, c2 := buildStack(t)
	b1 := advanceMain(t, wd, "c1.txt", "conflict\n")
	if _, err := RestackOnto(context.Background(), wd, b1); !errors.Is(err, ErrRebaseConflict) {
		t.Fatalf("want conflict: %v", err)
	}
	if err := Abort(context.Background(), wd); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	if gsstate.RebaseInProgress(wd) {
		t.Fatalf("marker should be cleared after Abort")
	}
	m, err := manifest.LoadForBranch(wd, "feature")
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}
	if m.BranchTip != c2 {
		t.Fatalf("Abort did not restore BranchTip: got %s want %s", m.BranchTip, c2)
	}
}

// TestRemapManifestTipsMultiReview exercises the shared positional-remap
// helper on a multi-review stack: capture per-review offsets with
// CommitsAbove, rewrite history out-of-band (raw rebase onto a moved main),
// then RemapManifestTips onto the new branch tip. Each review must land on
// <new tip>~<offset> and BranchTip must follow the new tip. This is the exact
// convention both gs sync's restack and gs push's adoptCleanRestack arm
// --force-with-lease off.
func TestRemapManifestTipsMultiReview(t *testing.T) {
	wd, c1, c2 := buildStack(t) // feature: c1 (R1), c2 (R2) on main's seed
	oldMain := gittest.Git(t, wd, "rev-parse", "refs/heads/main")
	m, err := manifest.LoadForBranch(wd, "feature")
	if err != nil {
		t.Fatal(err)
	}

	commitsAbove, err := CommitsAbove(context.Background(), wd, m, m.BranchTip)
	if err != nil {
		t.Fatalf("CommitsAbove: %v", err)
	}
	if commitsAbove["R1"] != 1 || commitsAbove["R2"] != 0 {
		t.Fatalf("commitsAbove = %v, want R1:1 R2:0", commitsAbove)
	}

	// Rewrite the stack's history: main advances, feature is rebased onto it.
	b1 := advanceMain(t, wd, "unrelated.txt", "x\n")
	gittest.Git(t, wd, "rebase", "--onto", b1, oldMain, "feature")
	newTip := gittest.Git(t, wd, "rev-parse", "refs/heads/feature")
	if newTip == c2 {
		t.Fatal("rebase did not rewrite the stack")
	}

	if err := RemapManifestTips(context.Background(), wd, m, newTip, commitsAbove); err != nil {
		t.Fatalf("RemapManifestTips: %v", err)
	}
	if m.BranchTip != newTip {
		t.Fatalf("BranchTip = %s, want new tip %s", m.BranchTip, newTip)
	}
	if want := gittest.Git(t, wd, "rev-parse", newTip+"~1"); m.Reviews[0].TipSHA != want {
		t.Fatalf("R1 tip = %s, want %s (new tip~1)", m.Reviews[0].TipSHA, want)
	}
	if m.Reviews[1].TipSHA != newTip {
		t.Fatalf("R2 tip = %s, want new tip %s", m.Reviews[1].TipSHA, newTip)
	}
	if m.Reviews[0].TipSHA == c1 || m.Reviews[1].TipSHA == c2 {
		t.Fatal("review tips still point at pre-rebase commits")
	}
}

// TestRemapManifestTipsErrorLeavesManifestUntouched pins the helper's
// all-or-nothing contract: when any row's target ref fails to resolve, the
// manifest must come back byte-identical — no TipSHA changed, BranchTip
// unmoved. The ordering is load-bearing: R1 (iterated FIRST) has a valid
// offset that resolves fine, and R2 (iterated LATER) has an impossible offset,
// so a non-atomic single-pass implementation would have already mutated R1's
// TipSHA before hitting the error. This pins atomicity, not early-exit.
func TestRemapManifestTipsErrorLeavesManifestUntouched(t *testing.T) {
	wd, _, _ := buildStack(t) // feature: c1 (R1), c2 (R2) on main's seed
	m, err := manifest.LoadForBranch(wd, "feature")
	if err != nil {
		t.Fatal(err)
	}
	newTip := gittest.Git(t, wd, "rev-parse", "refs/heads/feature")

	// Deep-copy the manifest state we assert on before the call.
	wantTip := m.BranchTip
	wantReviews := append([]manifest.ManifestRow(nil), m.Reviews...)

	// R1: valid offset (resolves to newTip~1). R2: impossible offset — history
	// is only a few commits deep, so rev-parse <tip>~999 fails.
	commitsAbove := map[string]int{"R1": 1, "R2": 999}

	if err := RemapManifestTips(context.Background(), wd, m, newTip, commitsAbove); err == nil {
		t.Fatal("RemapManifestTips succeeded, want error for unresolvable tip~999")
	}
	if m.BranchTip != wantTip {
		t.Fatalf("BranchTip mutated on error: got %s, want %s", m.BranchTip, wantTip)
	}
	if len(m.Reviews) != len(wantReviews) {
		t.Fatalf("Reviews length changed on error: got %d, want %d", len(m.Reviews), len(wantReviews))
	}
	for i := range wantReviews {
		if m.Reviews[i] != wantReviews[i] {
			t.Fatalf("review %s mutated on error: got %+v, want %+v",
				wantReviews[i].ReviewID, m.Reviews[i], wantReviews[i])
		}
	}
}

// TestRemapManifestTipsSingleReview covers the single-review edge: the only
// review's tip IS the branch tip (offset 0), so the remap must resolve the
// new tip itself, never <tip>~1.
func TestRemapManifestTipsSingleReview(t *testing.T) {
	wd := setupWT(t)
	gittest.Git(t, wd, "checkout", "-q", "-b", "feature")
	gittest.WriteFile(t, wd, "only.txt", "one\n")
	gittest.Git(t, wd, "add", "only.txt")
	gittest.Git(t, wd, "commit", "-q", "-m", "only")
	tip := gittest.Git(t, wd, "rev-parse", "HEAD")
	m := &manifest.Manifest{
		Branch:    "feature",
		BranchTip: tip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}},
	}

	commitsAbove, err := CommitsAbove(context.Background(), wd, m, m.BranchTip)
	if err != nil {
		t.Fatalf("CommitsAbove: %v", err)
	}
	if commitsAbove["R1"] != 0 {
		t.Fatalf("commitsAbove[R1] = %d, want 0 (tip review)", commitsAbove["R1"])
	}

	// Rewrite the single commit (amend) and remap onto the new tip.
	gittest.Git(t, wd, "commit", "-q", "--amend", "-m", "only (amended)")
	newTip := gittest.Git(t, wd, "rev-parse", "HEAD")
	if newTip == tip {
		t.Fatal("amend did not rewrite the commit")
	}
	if err := RemapManifestTips(context.Background(), wd, m, newTip, commitsAbove); err != nil {
		t.Fatalf("RemapManifestTips: %v", err)
	}
	if m.Reviews[0].TipSHA != newTip {
		t.Fatalf("R1 tip = %s, want new tip %s", m.Reviews[0].TipSHA, newTip)
	}
	if m.BranchTip != newTip {
		t.Fatalf("BranchTip = %s, want new tip %s", m.BranchTip, newTip)
	}
}

// TestRestackOntoForkRefKeepsTrunkOut: a stack built on main that moves to a
// release branch replays only its own commits. Without the main fork ref the
// rebase would start at the release cut and carry main's newer commits onto
// the release branch.
func TestRestackOntoForkRefKeepsTrunkOut(t *testing.T) {
	wd := setupWT(t)
	gittest.Git(t, wd, "checkout", "-q", "-b", "release")
	gittest.WriteFile(t, wd, "rel.txt", "rel\n")
	gittest.Git(t, wd, "add", "rel.txt")
	gittest.Git(t, wd, "commit", "-q", "-m", "release fix")
	rel := gittest.Git(t, wd, "rev-parse", "HEAD")
	gittest.Git(t, wd, "checkout", "-q", "main")
	mainOnly := advanceMainOnly(t, wd)
	gittest.Git(t, wd, "checkout", "-q", "-b", "feature")
	var tips []string
	for _, f := range []string{"c1.txt", "c2.txt"} {
		gittest.WriteFile(t, wd, f, f+"\n")
		gittest.Git(t, wd, "add", f)
		gittest.Git(t, wd, "commit", "-q", "-m", f)
		tips = append(tips, gittest.Git(t, wd, "rev-parse", "HEAD"))
	}
	if err := manifest.Save(wd, &manifest.Manifest{Branch: "feature", BranchTip: tips[1],
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tips[0]}, {ReviewID: "R2", TipSHA: tips[1]}}}); err != nil {
		t.Fatal(err)
	}

	if _, err := RestackOnto(context.Background(), wd, rel, "main"); err != nil {
		t.Fatalf("RestackOnto: %v", err)
	}
	if !isAncestor(wd, rel, "refs/heads/feature") {
		t.Fatal("feature is not on the release branch")
	}
	if isAncestor(wd, mainOnly, "refs/heads/feature") {
		t.Fatal("the restack carried main's commit onto the release branch")
	}
	if n := gittest.Git(t, wd, "rev-list", "--count", rel+"..refs/heads/feature"); n != "2" {
		t.Fatalf("feature has %s commits above release, want the stack's 2", n)
	}
}

// advanceMainOnly commits one file on the checked-out main and returns it.
func advanceMainOnly(t *testing.T, wd string) string {
	t.Helper()
	gittest.WriteFile(t, wd, "main-only.txt", "m\n")
	gittest.Git(t, wd, "add", "main-only.txt")
	gittest.Git(t, wd, "commit", "-q", "-m", "main only")
	return gittest.Git(t, wd, "rev-parse", "HEAD")
}

// partialStack builds feature = c1, c2, c3 on main's seed, advances main
// (touching mainFile), and returns rebased copies of c1 and c2 on the new
// main: the state a server-side stack rebase leaves when it rebased R1 and
// R2 cleanly and stopped at R3. The manifest names the server tips for R1
// and R2 and the old c3 for R3.
func partialStack(t *testing.T, c3File, mainFile string) (wd string, c2, c3, s1, s2 string) {
	t.Helper()
	wd = setupWT(t)
	gittest.Git(t, wd, "checkout", "-q", "-b", "feature")
	var cs []string
	for _, f := range []string{"c1.txt", "c2.txt", c3File} {
		gittest.WriteFile(t, wd, f, "feature "+f+"\n")
		gittest.Git(t, wd, "add", f)
		gittest.Git(t, wd, "commit", "-q", "-m", f)
		cs = append(cs, gittest.Git(t, wd, "rev-parse", "HEAD"))
	}
	newMain := advanceMain(t, wd, mainFile, "main\n")
	// The server's rebased copies, made on a scratch branch.
	gittest.Git(t, wd, "checkout", "-q", "-b", "server", newMain)
	gittest.Git(t, wd, "cherry-pick", cs[0], cs[1])
	s2 = gittest.Git(t, wd, "rev-parse", "HEAD")
	s1 = gittest.Git(t, wd, "rev-parse", "HEAD~1")
	gittest.Git(t, wd, "checkout", "-q", "feature")
	if err := manifest.Save(wd, &manifest.Manifest{Branch: "feature", BranchTip: cs[2], Reviews: []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: s1}, {ReviewID: "R2", TipSHA: s2}, {ReviewID: "R3", TipSHA: cs[2]},
	}}); err != nil {
		t.Fatal(err)
	}
	return wd, cs[1], cs[2], s1, s2
}

func TestRestackUppersReplaysAboveTheServerTips(t *testing.T) {
	wd, c2, _, s1, s2 := partialStack(t, "c3.txt", "unrelated.txt")
	res, err := RestackUppers(context.Background(), wd, 1, c2, nil)
	if err != nil {
		t.Fatalf("RestackUppers: %v", err)
	}
	if len(res.Rebased) != 1 || res.Rebased[0] != "R3" {
		t.Errorf("Rebased = %v, want [R3]", res.Rebased)
	}
	tip := gittest.Git(t, wd, "rev-parse", "refs/heads/feature")
	if parent := gittest.Git(t, wd, "rev-parse", tip+"^"); parent != s2 {
		t.Errorf("R3's new parent = %s, want R2's server tip %s", parent, s2)
	}
	m, err := manifest.LoadForBranch(wd, "feature")
	if err != nil {
		t.Fatal(err)
	}
	if m.Reviews[0].TipSHA != s1 || m.Reviews[1].TipSHA != s2 || m.Reviews[2].TipSHA != tip || m.BranchTip != tip {
		t.Errorf("manifest after replay = %+v; want R1=%s R2=%s R3=%s", m, s1, s2, tip)
	}
}

func TestRestackUppersConflictAbortRestores(t *testing.T) {
	wd, c2, c3, _, _ := partialStack(t, "shared.txt", "shared.txt")
	snapshot := []byte(`{"branch":"feature","branch_tip":"` + c3 + `","reviews":[{"review_id":"R1","tip_sha":"` + c3 + `"}]}`)
	if _, err := RestackUppers(context.Background(), wd, 1, c2, snapshot); !errors.Is(err, ErrRebaseConflict) {
		t.Fatalf("RestackUppers = %v, want ErrRebaseConflict", err)
	}
	st, err := gsstate.Read(wd)
	if err != nil || st == nil || st.Operation != gsstate.OpSyncRestack || len(st.CommitsAbove) != 1 {
		t.Fatalf("gsstate after conflict = %+v, %v; want a sync restack that remaps only R3", st, err)
	}
	if err := Abort(context.Background(), wd); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	if got := gittest.Git(t, wd, "rev-parse", "refs/heads/feature"); got != c3 {
		t.Errorf("feature = %s after abort, want %s", got, c3)
	}
	m, err := manifest.LoadForBranch(wd, "feature")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Reviews) != 1 || m.Reviews[0].TipSHA != c3 {
		t.Errorf("manifest after abort = %+v, want the snapshot", m)
	}
}
