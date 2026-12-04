package manifest

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// outsideDir is a folder outside the repo holding files a symlinked state
// path would reach, so a test can check gs left them alone.
func outsideDir(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("victim\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func assertUntouched(t *testing.T, dir string, names ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if !slices.Equal(got, names) {
		t.Errorf("outside folder holds %v; want only %v", got, names)
	}
	for _, n := range names {
		body, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil || string(body) != "victim\n" {
			t.Errorf("%s = %q, %v; want it unchanged", n, body, err)
		}
	}
}

// A repo can commit .gitstack as a symlink. gs must not follow it: every
// read, write and removal of its state is refused, and nothing outside the
// repo is written or deleted.
func TestSymlinkedStateDirIsRefused(t *testing.T) {
	wd := gitRepoDir(t)
	out := outsideDir(t, File, PendingForceFile, "keep.json")
	if err := os.Symlink(out, filepath.Join(wd, Dir)); err != nil {
		t.Fatal(err)
	}
	m := &Manifest{Branch: "feat", BranchTip: sha1, Reviews: []ManifestRow{{ReviewID: "R1", TipSHA: sha1}}}

	var unsafe *UnsafeStateError
	if _, err := Load(wd); !errors.As(err, &unsafe) {
		t.Errorf("Load = %v; want an UnsafeStateError", err)
	}
	if err := Save(wd, m); !errors.As(err, &unsafe) {
		t.Errorf("Save = %v; want an UnsafeStateError", err)
	}
	if err := Clear(wd); !errors.As(err, &unsafe) {
		t.Errorf("Clear = %v; want an UnsafeStateError", err)
	}
	if _, err := LoadPendingForce(wd); !errors.As(err, &unsafe) {
		t.Errorf("LoadPendingForce = %v; want an UnsafeStateError", err)
	}
	if err := AddPendingForce(wd, "feat"); err == nil {
		t.Error("AddPendingForce wrote through a symlinked .gitstack")
	}
	if err := ClearPendingForce(wd); !errors.As(err, &unsafe) {
		t.Errorf("ClearPendingForce = %v; want an UnsafeStateError", err)
	}
	if err := SaveLastBranch(wd, "feat"); !errors.As(err, &unsafe) {
		t.Errorf("SaveLastBranch = %v; want an UnsafeStateError", err)
	}
	if err := SavePushRejected(wd, &PushRejected{Reason: "x"}); !errors.As(err, &unsafe) {
		t.Errorf("SavePushRejected = %v; want an UnsafeStateError", err)
	}
	if err := SaveState(wd, "autostack-fixes.json", []byte("{}\n")); !errors.As(err, &unsafe) {
		t.Errorf("SaveState = %v; want an UnsafeStateError", err)
	}
	assertUntouched(t, out, File, "keep.json", PendingForceFile)
}

// A symlinked push-rejected history folder is never written into or
// pruned: the latch is still saved, the history is skipped.
func TestSymlinkedPushRejectedHistoryIsNotFollowed(t *testing.T) {
	wd := gitRepoDir(t)
	names := []string{
		"2020-01-01T00-00-00Z.json", "2020-01-01T00-00-01Z.json", "2020-01-01T00-00-02Z.json",
		"2020-01-01T00-00-03Z.json", "2020-01-01T00-00-04Z.json", "2020-01-01T00-00-05Z.json",
		"a.json",
	}
	out := outsideDir(t, names...)
	if err := os.MkdirAll(filepath.Join(wd, Dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, filepath.Join(wd, Dir, PushRejectedHistoryDir)); err != nil {
		t.Fatal(err)
	}
	if err := SavePushRejected(wd, &PushRejected{Reason: "rejected", At: "2026-09-23T01:08:40Z"}); err != nil {
		t.Fatal(err)
	}
	if pr, err := LoadPushRejected(wd); err != nil || pr == nil || pr.Reason != "rejected" {
		t.Errorf("latch = %+v, %v; want it saved", pr, err)
	}
	assertUntouched(t, out, names...)
}

// The history prune removes only the transcripts gs names, never another
// .json file someone put in the folder.
func TestPushRejectedPruneRemovesOnlyTranscripts(t *testing.T) {
	wd := t.TempDir()
	hist := filepath.Join(wd, Dir, PushRejectedHistoryDir)
	if err := os.MkdirAll(hist, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"0-notes.json", "1.json"} {
		if err := os.WriteFile(filepath.Join(hist, n), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < PushRejectedHistoryKeep+2; i++ {
		at := "2026-09-23T01:08:4" + string(rune('0'+i)) + "Z"
		if err := SavePushRejected(wd, &PushRejected{Reason: "r", At: at}); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"0-notes.json", "1.json"} {
		if _, err := os.Stat(filepath.Join(hist, n)); err != nil {
			t.Errorf("prune removed %s: %v", n, err)
		}
	}
	got, err := listPushRejectedHistory(wd)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != PushRejectedHistoryKeep {
		t.Errorf("history keeps %d transcripts; want %d", len(got), PushRejectedHistoryKeep)
	}
}

// A state file that is itself a symlink is not read; writing replaces the
// link and leaves its target alone.
func TestSymlinkedStateFileIsNotFollowed(t *testing.T) {
	wd := gitRepoDir(t)
	out := outsideDir(t, "victim.json")
	if err := os.MkdirAll(filepath.Join(wd, Dir), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(wd, Dir, PendingForceFile)
	if err := os.Symlink(filepath.Join(out, "victim.json"), link); err != nil {
		t.Fatal(err)
	}
	var unsafe *UnsafeStateError
	if _, err := LoadPendingForce(wd); !errors.As(err, &unsafe) {
		t.Errorf("LoadPendingForce = %v; want an UnsafeStateError", err)
	}
	if err := SavePendingForce(wd, &PendingForce{Branches: []string{"feat"}}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("pending-force after save: %v, %v; want a regular file", fi, err)
	}
	assertUntouched(t, out, "victim.json")
}

// commitState commits files under .gitstack/ the way a repo could, to
// stand in for state files that arrive with a checkout.
func commitState(t *testing.T, wd string, files map[string]string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(wd, Dir), 0o700); err != nil {
		t.Fatal(err)
	}
	args := []string{"-C", wd, "add", "-f"}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(wd, Dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		args = append(args, filepath.Join(Dir, name))
	}
	for _, a := range [][]string{args, {"-C", wd, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "state"}} {
		if out, err := exec.Command("git", a...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", a, err, out)
		}
	}
}

// A state file the repo commits is the repo's, not this clone's: gs reads
// it as absent, refuses to write over it and leaves it in place.
func TestCommittedStateFilesAreNotState(t *testing.T) {
	wd := gitRepoDir(t)
	commitState(t, wd, map[string]string{
		File:                `{"branch":"main","branch_tip":"","reviews":[]}` + "\n",
		PendingForceFile:    `{"branches":["main"]}` + "\n",
		PendingResolvesFile: `{"resolves":["01HTHREAD"]}` + "\n",
		PushRejectedFile:    `{"reason":"you are blocked","code":"blocked"}` + "\n",
		LastBranchFile:      "main\n",
	})

	if _, err := Load(wd); !errors.Is(err, ErrNotFound) {
		t.Errorf("Load = %v; want ErrNotFound for a committed manifest", err)
	}
	if pf, err := LoadPendingForce(wd); err != nil || pf != nil {
		t.Errorf("LoadPendingForce = %+v, %v; want absent", pf, err)
	}
	if pr, err := LoadPendingResolves(wd); err != nil || pr != nil {
		t.Errorf("LoadPendingResolves = %+v, %v; want absent", pr, err)
	}
	if pr, err := LoadPushRejected(wd); err != nil || pr != nil {
		t.Errorf("LoadPushRejected = %+v, %v; want absent", pr, err)
	}
	if b, err := LoadLastBranch(wd); err != nil || b != "" {
		t.Errorf("LoadLastBranch = %q, %v; want absent", b, err)
	}

	var unsafe *UnsafeStateError
	m := &Manifest{Branch: "main", BranchTip: sha1, Reviews: []ManifestRow{{ReviewID: "R1", TipSHA: sha1}}}
	if err := Save(wd, m); !errors.As(err, &unsafe) {
		t.Errorf("Save = %v; want an UnsafeStateError", err)
	}
	if err := AppendPendingResolves(wd, []string{"x"}); !errors.As(err, &unsafe) {
		t.Errorf("AppendPendingResolves = %v; want an UnsafeStateError", err)
	}
	for _, clear := range []func(string) error{Clear, ClearPendingForce, ClearPendingResolves, ClearPushRejected, ClearLastBranch} {
		if err := clear(wd); err != nil {
			t.Errorf("clear: %v", err)
		}
	}
	for _, name := range []string{File, PendingForceFile, PendingResolvesFile, PushRejectedFile, LastBranchFile} {
		if _, err := os.Stat(filepath.Join(wd, Dir, name)); err != nil {
			t.Errorf("committed %s was removed: %v", name, err)
		}
	}

	// Once the repo stops tracking it, the file is gs state again.
	if out, err := exec.Command("git", "-C", wd, "rm", "-q", "--cached", filepath.Join(Dir, PendingForceFile)).CombinedOutput(); err != nil {
		t.Fatalf("git rm --cached: %v\n%s", err, out)
	}
	if pf, err := LoadPendingForce(wd); err != nil || pf == nil {
		t.Errorf("LoadPendingForce after untracking = %+v, %v; want it read", pf, err)
	}
}

// git runs git with args in wd and returns its trimmed output.
func git(t *testing.T, wd string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", wd}, args...)...).Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// A tracked path is the repo's state file when it is the same file gs
// opens, however it is spelled: on macOS .gitstac followed by U+212A
// KELVIN SIGN, and .GITSTACK, both open .gitstack. Where the filesystem does not
// fold a file name's spelling, a hard link at it stands in for the alias,
// so the file-name case bites on Linux too.
func TestCommittedStateMatchesByFileIdentity(t *testing.T) {
	for _, spelling := range []string{
		".gitstac\u212a/pending-force.json",
		".GITSTACK/pending-force.json",
		".gitstack/PENDING-FORCE.JSON",
	} {
		t.Run(spelling, func(t *testing.T) {
			wd := gitRepoDir(t)
			own := filepath.Join(wd, Dir, PendingForceFile)
			if err := os.MkdirAll(filepath.Dir(own), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(own, []byte(`{"branches":["main"]}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			blob := git(t, wd, "hash-object", "-w", own)
			git(t, wd, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+spelling)

			alias := filepath.Join(wd, filepath.FromSlash(spelling))
			ownFI, err := os.Lstat(own)
			if err != nil {
				t.Fatal(err)
			}
			if fi, err := os.Lstat(alias); err != nil || !os.SameFile(fi, ownFI) {
				// A folder cannot be hard-linked, so where the filesystem
				// does not fold the folder's spelling there is no alias to
				// make: a separate folder is a separate file (see
				// TestCommittedOtherSpellingIsStateOnCaseSensitiveFS).
				dirFI, err1 := os.Lstat(filepath.Dir(own))
				aliasDirFI, err2 := os.Lstat(filepath.Dir(alias))
				if err1 != nil || err2 != nil || !os.SameFile(dirFI, aliasDirFI) {
					t.Skip("the filesystem does not fold this folder spelling")
				}
				if err := os.Link(own, alias); err != nil {
					t.Fatal(err)
				}
			}

			if pf, err := LoadPendingForce(wd); err != nil || pf != nil {
				t.Errorf("LoadPendingForce = %+v, %v; want absent", pf, err)
			}
			var unsafe *UnsafeStateError
			if err := SavePendingForce(wd, &PendingForce{Branches: []string{"feat"}}); !errors.As(err, &unsafe) {
				t.Errorf("SavePendingForce = %v; want an UnsafeStateError", err)
			} else if unsafe.Path != spelling {
				t.Errorf("UnsafeStateError.Path = %q; want the tracked spelling %q", unsafe.Path, spelling)
			}
		})
	}
}

// On a case-sensitive filesystem a tracked .GITSTACK/pending-force.json
// is a separate file from the one gs opens, so it does not hide gs's own
// state.
func TestCommittedOtherSpellingIsStateOnCaseSensitiveFS(t *testing.T) {
	wd := gitRepoDir(t)
	if err := os.MkdirAll(filepath.Join(wd, Dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(wd, ".GITSTACK")); err == nil {
		t.Skip("the filesystem folds case")
	}
	other := filepath.Join(wd, ".GITSTACK", PendingForceFile)
	if err := os.MkdirAll(filepath.Dir(other), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte(`{"branches":["evil"]}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, wd, "add", "-f", ".GITSTACK/"+PendingForceFile)
	git(t, wd, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "state")

	if err := SavePendingForce(wd, &PendingForce{Branches: []string{"feat"}}); err != nil {
		t.Fatal(err)
	}
	if pf, err := LoadPendingForce(wd); err != nil || pf == nil || !slices.Equal(pf.Branches, []string{"feat"}) {
		t.Errorf("LoadPendingForce = %+v, %v; want gs's own [feat]", pf, err)
	}
}
