package gitcmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestWorktreeRootFromNestedDirectory(t *testing.T) {
	root := t.TempDir()
	runWorktreeGit(t, root, "init", "-q")
	nested := filepath.Join(root, "marketing", "campaign")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := WorktreeRoot(nested)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(root)
	if got != want {
		t.Fatalf("WorktreeRoot() = %q, want %q", got, want)
	}
}

func TestWorktreeRootPreservesTrailingPathCharacters(t *testing.T) {
	for _, suffix := range []string{" ", "\n"} {
		t.Run(fmt.Sprintf("suffix_%q", suffix), func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "repo"+suffix)
			if err := os.Mkdir(root, 0o755); err != nil {
				t.Fatal(err)
			}
			runWorktreeGit(t, root, "init", "-q")

			got, err := WorktreeRoot(root)
			if err != nil {
				t.Fatal(err)
			}
			want, err := filepath.EvalSymlinks(root)
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("WorktreeRoot() = %q, want %q", got, want)
			}
		})
	}
}

func TestWorktreeRootUsesLinkedWorktreeRoot(t *testing.T) {
	primary := t.TempDir()
	runWorktreeGit(t, primary, "init", "-q")
	runWorktreeGit(t, primary, "config", "user.email", "test@example.com")
	runWorktreeGit(t, primary, "config", "user.name", "Test")
	runWorktreeGit(t, primary, "commit", "--allow-empty", "-m", "initial")
	linked := filepath.Join(t.TempDir(), "linked")
	runWorktreeGit(t, primary, "worktree", "add", "-q", "-b", "feature", linked)
	nested := filepath.Join(linked, "src", "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := WorktreeRoot(nested)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(linked)
	if got != want {
		t.Fatalf("WorktreeRoot() = %q, want linked worktree %q", got, want)
	}
}

func TestStateRootFallsBackOutsideRepository(t *testing.T) {
	dir := t.TempDir()
	got, err := StateRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got != dir {
		t.Fatalf("StateRoot() = %q, want %q", got, dir)
	}
}

func TestStateRootUsesValidBareRepository(t *testing.T) {
	dir := t.TempDir()
	runWorktreeGit(t, dir, "init", "--bare", "-q")

	got, err := StateRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got != dir {
		t.Fatalf("StateRoot() = %q, want %q", got, dir)
	}
}

func TestStateRootDoesNotFallBackInsideRepositoryWhenGitFails(t *testing.T) {
	root := t.TempDir()
	runWorktreeGit(t, root, "init", "-q")
	nested := filepath.Join(root, "nested")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	withoutWorkingGit(t)

	if got, err := StateRoot(nested); err == nil {
		t.Fatalf("StateRoot() = %q, nil; want error", got)
	}
}

func TestStateRootDoesNotFallBackInsideRepositoryWhenGitIsUnavailable(t *testing.T) {
	root := t.TempDir()
	runWorktreeGit(t, root, "init", "-q")
	nested := filepath.Join(root, "nested")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())

	if got, err := StateRoot(nested); err == nil {
		t.Fatalf("StateRoot() = %q, nil; want error", got)
	}
}

func TestStateRootDoesNotFallBackForBareShapedDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "HEAD"), []byte("not a ref\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "objects"), 0o755); err != nil {
		t.Fatal(err)
	}

	if got, err := StateRoot(dir); err == nil {
		t.Fatalf("StateRoot() = %q, nil; want error", got)
	}
}

func TestStateRootRejectsMalformedBareProbeRecord(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "objects"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \" $* \" in\n  *--show-toplevel*) exit 0;;\n  *--is-bare-repository*) printf 'true\\n\\n'; exit 0;;\nesac\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	if got, err := StateRoot(dir); err == nil {
		t.Fatalf("StateRoot() = %q, nil; want error", got)
	}
}

func withoutWorkingGit(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	git := filepath.Join(dir, "git")
	if err := os.WriteFile(git, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

func runWorktreeGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}
