package gsstate

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
)

func initRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "--initial-branch=main", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	return dir
}

func TestResolveGitDirInPlainRepo(t *testing.T) {
	work := initRepo(t)
	gd, err := ResolveGitDir(work)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(work, ".git")
	if gd != want {
		t.Errorf("git dir = %q; want %q", gd, want)
	}
}

func TestWriteReadDelete(t *testing.T) {
	work := initRepo(t)
	want := State{
		Kind:          KindRebaseInProgress,
		Operation:     OpAmendReplace,
		NewSHA:        "def456",
		ReviewID:      "R2",
		BranchName:    "feat",
		OrigBranchTip: "abc123",
	}
	if err := Write(work, &want); err != nil {
		t.Fatal(err)
	}
	got, err := Read(work)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("round-trip: got %+v want %+v", got, want)
	}
	if err := Delete(work); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(work); !os.IsNotExist(err) {
		t.Errorf("after delete, Read err = %v; want IsNotExist", err)
	}
}

func TestRebaseInProgressFalseEmpty(t *testing.T) {
	work := initRepo(t)
	if RebaseInProgress(work) {
		t.Errorf("RebaseInProgress true on fresh repo")
	}
}

func TestRebaseInProgressTrueWhenDirExists(t *testing.T) {
	work := initRepo(t)
	gd, _ := ResolveGitDir(work)
	if err := os.MkdirAll(filepath.Join(gd, "rebase-merge"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !RebaseInProgress(work) {
		t.Errorf("RebaseInProgress false when rebase-merge/ exists")
	}
}

func TestRevertSnapshotRoundTrip(t *testing.T) {
	work := initRepo(t)
	want := State{
		Kind:      KindRebaseInProgress,
		Operation: OpRevert,
		Revert: &RevertSnapshot{
			RepoName:         "acme/widgets",
			RevertBranch:     "revert-feat",
			OriginalBranch:   "main",
			OriginalTip:      "abc123",
			OriginalAttached: true,
			Targets: []RevertTarget{
				{ReviewID: "R3", Title: "top", MergeKind: "squash", LandedSHA: "aaa"},
				{ReviewID: "R1", Title: "bottom", MergeKind: "merge", LandedSHA: "bbb"},
			},
			Done:       1,
			CommitSHAs: []string{"ccc"},
		},
	}
	if err := Write(work, &want); err != nil {
		t.Fatal(err)
	}
	got, err := Read(work)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("round-trip: got %+v want %+v", got, want)
	}
}

func TestRevertInProgressFalseEmpty(t *testing.T) {
	work := initRepo(t)
	if RevertInProgress(work) {
		t.Errorf("RevertInProgress true on fresh repo")
	}
}

func TestRevertInProgressTrueWhenRevertHeadExists(t *testing.T) {
	work := initRepo(t)
	gd, _ := ResolveGitDir(work)
	if err := os.WriteFile(filepath.Join(gd, "REVERT_HEAD"), []byte("abc123\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !RevertInProgress(work) {
		t.Errorf("RevertInProgress false when REVERT_HEAD exists")
	}
}

func TestBisectStart(t *testing.T) {
	work := initRepo(t)
	if _, ok := BisectStart(work); ok {
		t.Fatal("BisectStart true on fresh repo")
	}
	gd, _ := ResolveGitDir(work)
	if err := os.WriteFile(filepath.Join(gd, "BISECT_START"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if start, ok := BisectStart(work); !ok || start != "feature" {
		t.Fatalf("BisectStart = %q, %v; want feature, true", start, ok)
	}
}
