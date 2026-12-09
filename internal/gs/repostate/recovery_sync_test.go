package repostate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
)

// A paused sync-restack must surface a recovery banner that names the sync
// resume commands, not the commit/amend ones.
func TestDetectSyncRestackBannerNamesSyncContinue(t *testing.T) {
	wd := initRepo(t)
	gd, err := gsstate.ResolveGitDir(wd)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(gd, "rebase-merge"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := gsstate.Write(wd, &gsstate.State{
		Kind:       gsstate.KindRebaseInProgress,
		Operation:  gsstate.OpSyncRestack,
		BranchName: "feature",
	}); err != nil {
		t.Fatal(err)
	}

	s, err := Detect(context.Background(), Opts{Workdir: wd, SkipServer: true})
	if err != nil {
		t.Fatal(err)
	}
	if s.InFlightOp != "sync" {
		t.Fatalf("InFlightOp = %q, want sync", s.InFlightOp)
	}
	err = s.MustBeClean()
	if err == nil {
		t.Fatal("expected a recovery error for an in-flight sync-restack")
	}
	if !strings.Contains(err.Error(), "gs sync --continue") || !strings.Contains(err.Error(), "gs sync --abort") {
		t.Fatalf("banner = %q, want it to name gs sync --continue/--abort", err.Error())
	}
	if !strings.HasPrefix(err.Error(), "sync in progress") {
		t.Fatalf("banner = %q, want it to say sync in progress", err.Error())
	}
	if code := err.(*Recovery).Code; code != "sync_in_progress" {
		t.Fatalf("code = %q, want sync_in_progress", code)
	}
}
