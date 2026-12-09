package repostate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
)

// A paused `gs revert` (REVERT_HEAD + an OpRevert gsstate) must surface a
// recovery banner that names the revert resume commands.
func TestDetectRevertBannerNamesRevertContinue(t *testing.T) {
	wd := initRepo(t)
	gd, err := gsstate.ResolveGitDir(wd)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gd, "REVERT_HEAD"), []byte("abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := gsstate.Write(wd, &gsstate.State{
		Kind:      gsstate.KindRebaseInProgress,
		Operation: gsstate.OpRevert,
		Revert:    &gsstate.RevertSnapshot{RevertBranch: "revert-feature"},
	}); err != nil {
		t.Fatal(err)
	}

	s, err := Detect(context.Background(), Opts{Workdir: wd, SkipServer: true})
	if err != nil {
		t.Fatal(err)
	}
	if s.InFlightOp != "revert" {
		t.Fatalf("InFlightOp = %q, want revert", s.InFlightOp)
	}
	err = s.MustBeClean()
	if err == nil {
		t.Fatal("expected a recovery error for an in-flight revert")
	}
	if !strings.Contains(err.Error(), "gs revert --continue") || !strings.Contains(err.Error(), "gs revert --abort") {
		t.Fatalf("banner = %q, want it to name gs revert --continue/--abort", err.Error())
	}
	if !strings.HasPrefix(err.Error(), "revert in progress") {
		t.Fatalf("banner = %q, want it to say revert in progress", err.Error())
	}
	if code := err.(*Recovery).Code; code != "revert_in_progress" {
		t.Fatalf("code = %q, want revert_in_progress", code)
	}
}
