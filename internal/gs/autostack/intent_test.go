package autostack

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitFix(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func initRepoWithCommits(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitFix(t, dir, "init", "-q", "-b", "main")
	gitFix(t, dir, "config", "user.email", "t@t.t")
	gitFix(t, dir, "config", "user.name", "t")
	writeFileT(t, dir, "base.txt", "0\n")
	gitFix(t, dir, "add", "-A")
	gitFix(t, dir, "commit", "-q", "-m", "base")
	gitFix(t, dir, "checkout", "-q", "-b", "feature/add-rate-limit")
	writeFileT(t, dir, "a.txt", "1\n")
	gitFix(t, dir, "add", "-A")
	gitFix(t, dir, "commit", "-q", "-m", "add limiter primitive")
	writeFileT(t, dir, "b.txt", "2\n")
	gitFix(t, dir, "add", "-A")
	gitFix(t, dir, "commit", "-q", "-m", "wire into login")
	return dir
}

func writeFileT(t *testing.T, dir, rel, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestResolveRange(t *testing.T) {
	dir := initRepoWithCommits(t)
	base, head, err := resolveRange(context.Background(), dir, "main", "")
	if err != nil {
		t.Fatal(err)
	}
	wantBase := gitFix(t, dir, "rev-parse", "main")
	wantHead := gitFix(t, dir, "rev-parse", "HEAD")
	if base != wantBase || head != wantHead {
		t.Fatalf("range = %s..%s, want %s..%s", base, head, wantBase, wantHead)
	}
}

func TestDeriveIntent(t *testing.T) {
	dir := initRepoWithCommits(t)
	base := gitFix(t, dir, "rev-parse", "main")
	head := gitFix(t, dir, "rev-parse", "HEAD")
	intent := deriveIntent(context.Background(), dir, "feature/add-rate-limit", base, head)
	for _, must := range []string{"feature/add-rate-limit", "add limiter primitive", "wire into login"} {
		if !strings.Contains(intent, must) {
			t.Errorf("intent missing %q:\n%s", must, intent)
		}
	}
}
