package repostate

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// initRepo returns a fresh empty git repo (no commits) usable as workdir.
func initRepo(t *testing.T) string {
	t.Helper()
	wd := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "test"},
	} {
		c := exec.Command("git", append([]string{"-C", wd}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return wd
}

// initRepoWithCommit returns a repo with HEAD at one commit (an empty file).
func initRepoWithCommit(t *testing.T) string {
	t.Helper()
	wd := initRepo(t)
	if err := exec.Command("touch", filepath.Join(wd, "f")).Run(); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "f"},
		{"commit", "-q", "-m", "c0"},
	} {
		c := exec.Command("git", append([]string{"-C", wd}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return wd
}
