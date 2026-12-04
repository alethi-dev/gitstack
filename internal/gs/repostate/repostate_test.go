package repostate

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

func TestDetect_Clean(t *testing.T) {
	wd := initRepo(t)
	s, err := Detect(context.Background(), Opts{Workdir: wd, SkipServer: true})
	if err != nil {
		t.Fatal(err)
	}
	if s.Any() {
		t.Fatalf("expected clean; got %+v", s)
	}
}

func TestDetect_InFlight_RebaseDir(t *testing.T) {
	wd := initRepo(t)
	gd, err := gsstate.ResolveGitDir(wd)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(gd, "rebase-merge"), 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := Detect(context.Background(), Opts{Workdir: wd, SkipServer: true})
	if err != nil {
		t.Fatal(err)
	}
	if !s.InFlight {
		t.Fatalf("expected InFlight; got %+v", s)
	}
}

// A restack git finished but gs refused to remap (issue #314) has no
// rebase dir, yet it is still in flight until --continue or --abort; a
// state from an older gs, which records no branch tip, is not.
func TestDetect_InFlight_RestackLeftOpen(t *testing.T) {
	wd := initRepo(t)
	if err := gsstate.Write(wd, &gsstate.State{Kind: gsstate.KindRebaseInProgress, Operation: gsstate.OpAmendReplace}); err != nil {
		t.Fatal(err)
	}
	if s, err := Detect(context.Background(), Opts{Workdir: wd, SkipServer: true}); err != nil || s.InFlight {
		t.Fatalf("legacy state: InFlight = %v (err %v); want false", s.InFlight, err)
	}
	if err := gsstate.Write(wd, &gsstate.State{Kind: gsstate.KindRebaseInProgress, Operation: gsstate.OpAmendReplace, OrigBranchTip: "abc"}); err != nil {
		t.Fatal(err)
	}
	s, err := Detect(context.Background(), Opts{Workdir: wd, SkipServer: true})
	if err != nil {
		t.Fatal(err)
	}
	if !s.InFlight || s.InFlightOp != "amend" {
		t.Fatalf("expected an in-flight amend; got %+v", s)
	}
}

func TestDetect_WrongPosition(t *testing.T) {
	// Two commits on main; review at tip; detach HEAD to the older commit so
	// HEAD is neither at any review tip nor at the branch tip.
	wd := initRepoWithCommit(t)
	first, err := headSHA(context.Background(), wd)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", wd, "commit", "--allow-empty", "-q", "-m", "c1").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
	tip, err := headSHA(context.Background(), wd)
	if err != nil {
		t.Fatal(err)
	}
	m := &manifest.Manifest{
		Branch:    "main",
		BranchTip: tip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}},
	}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", wd, "checkout", "-q", "--detach", first).CombinedOutput(); err != nil {
		t.Fatalf("git checkout: %v\n%s", err, out)
	}
	s, err := Detect(context.Background(), Opts{Workdir: wd, SkipServer: true})
	if err != nil {
		t.Fatal(err)
	}
	if !s.WrongPosition {
		t.Fatalf("expected WrongPosition; got %+v", s)
	}
}

func TestDetect_HeadAtBranchTipIsCorrectPosition(t *testing.T) {
	// Stack-building case: HEAD is at the git branch tip but the manifest's
	// only review points at an older sha (the carve hasn't reached HEAD yet).
	// Gate must not trip — gs review --create itself needs to run here.
	wd := initRepoWithCommit(t)
	// Add a second commit above the carved review so HEAD differs from the
	// review tip.
	for _, args := range [][]string{
		{"commit", "--allow-empty", "-q", "-m", "c1"},
	} {
		c := exec.Command("git", append([]string{"-C", wd}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	head, err := headSHA(context.Background(), wd)
	if err != nil {
		t.Fatal(err)
	}
	// Manifest carved at the older commit (HEAD's parent).
	parent, err := headSHA(context.Background(), wd)
	if err != nil {
		t.Fatal(err)
	}
	_ = parent
	older := strings.Repeat("a", 40)
	_ = older
	m := &manifest.Manifest{
		Branch:    "main",
		BranchTip: head, // last review tip must equal branch_tip per Validate
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: head}},
	}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}
	// Now amend HEAD so the git branch tip moves past the recorded review.
	if out, err := exec.Command("git", "-C", wd, "commit", "--allow-empty", "-q", "-m", "c2").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
	s, err := Detect(context.Background(), Opts{Workdir: wd, SkipServer: true})
	if err != nil {
		t.Fatal(err)
	}
	if s.WrongPosition {
		t.Fatalf("HEAD at branch tip but manifest review older should NOT be WrongPosition; got %+v", s)
	}
}

func TestDetect_HeadAtReviewTipIsCorrectPosition(t *testing.T) {
	wd := initRepoWithCommit(t)
	head, err := headSHA(context.Background(), wd)
	if err != nil {
		t.Fatal(err)
	}
	m := &manifest.Manifest{
		Branch:    "main",
		BranchTip: head,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: head},
		},
	}
	if err := manifest.Save(wd, m); err != nil {
		t.Fatal(err)
	}
	s, err := Detect(context.Background(), Opts{Workdir: wd, SkipServer: true})
	if err != nil {
		t.Fatal(err)
	}
	if s.WrongPosition {
		t.Fatalf("did not expect WrongPosition; got %+v", s)
	}
}

func TestDetect_PushRejectedSidecarTriggers(t *testing.T) {
	wd := initRepo(t)
	if err := manifest.SavePushRejected(wd, &manifest.PushRejected{Reason: "x"}); err != nil {
		t.Fatal(err)
	}
	s, err := Detect(context.Background(), Opts{Workdir: wd, SkipServer: true})
	if err != nil {
		t.Fatal(err)
	}
	if !s.PushRejected {
		t.Fatalf("expected PushRejected; got %+v", s)
	}
}

func TestMustBeClean_InFlightProducesRecoveryErr(t *testing.T) {
	s := State{InFlight: true, InFlightReviewID: "R2", InFlightOp: "commit"}
	err := s.MustBeClean()
	if err == nil {
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), "rebase in progress") {
		t.Fatalf("want 'rebase in progress' in %q", err)
	}
	if !strings.Contains(err.Error(), "gs commit --continue") {
		t.Fatalf("want suggested next command in %q", err)
	}
}

func TestMustBeClean_PrecedenceInFlightOverPushRejected(t *testing.T) {
	s := State{InFlight: true, PushRejected: true}
	err := s.MustBeClean()
	if err == nil || !strings.Contains(err.Error(), "rebase in progress") {
		t.Fatalf("InFlight should shadow; got %v", err)
	}
}

func TestMustBeClean_WrongPositionNext(t *testing.T) {
	s := State{WrongPosition: true}
	err := s.MustBeClean()
	if err == nil || !strings.Contains(err.Error(), "gs top") {
		t.Fatalf("want gs top in %v", err)
	}
}

func TestMustBeClean_CleanReturnsNil(t *testing.T) {
	s := State{}
	if err := s.MustBeClean(); err != nil {
		t.Fatalf("clean state should be nil; got %v", err)
	}
}

// TestMustBeCleanForForcedPush: the PushRejected latch exists to route a
// failed push through gs sync, but an explicit `gs push --force` is itself a
// recovery command — latching it out made --force unreachable exactly when it
// was needed (issue #242). The forced variant ignores PushRejected only; every
// other flag still gates.
func TestMustBeCleanForForcedPush(t *testing.T) {
	if err := (State{PushRejected: true}).MustBeCleanForForcedPush(); err != nil {
		t.Fatalf("PushRejected must not block a forced push; got %v", err)
	}
	if err := (State{InFlight: true, PushRejected: true}).MustBeCleanForForcedPush(); err == nil {
		t.Fatal("InFlight must still block a forced push")
	}
	if err := (State{WrongPosition: true}).MustBeCleanForForcedPush(); err == nil {
		t.Fatal("WrongPosition must still block a forced push")
	}
}
