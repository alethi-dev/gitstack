package decompose

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitFixture runs git commands in dir, failing the test on error.
func gitFixture(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func TestChangedFiles(t *testing.T) {
	dir := t.TempDir()
	gitFixture(t, dir, "init", "-q")
	gitFixture(t, dir, "config", "user.email", "t@t.t")
	gitFixture(t, dir, "config", "user.name", "t")
	// base commit: a.txt and gone.txt exist.
	writeFile(t, dir, "a.txt", "one\n")
	writeFile(t, dir, "gone.txt", "bye\n")
	writeFile(t, dir, "café.txt", "cafe\n")
	gitFixture(t, dir, "add", "-A")
	gitFixture(t, dir, "commit", "-q", "-m", "base")
	base := trimNL(gitFixture(t, dir, "rev-parse", "HEAD"))
	// head commit: modify a.txt and café.txt, add b.txt and my notes.txt,
	// delete gone.txt. Paths come back as they are, not C-quoted.
	writeFile(t, dir, "a.txt", "two\n")
	writeFile(t, dir, "café.txt", "café\n")
	writeFile(t, dir, "b.txt", "new\n")
	writeFile(t, dir, "my notes.txt", "new\n")
	gitFixture(t, dir, "rm", "-q", "gone.txt")
	gitFixture(t, dir, "add", "-A")
	gitFixture(t, dir, "commit", "-q", "-m", "head")
	head := trimNL(gitFixture(t, dir, "rev-parse", "HEAD"))

	got, err := ChangedFiles(context.Background(), dir, base, head)
	if err != nil {
		t.Fatalf("ChangedFiles: %v", err)
	}
	want := map[string]Status{"a.txt": Modified, "café.txt": Modified, "b.txt": Added, "my notes.txt": Added, "gone.txt": Deleted}
	if len(got) != len(want) {
		t.Fatalf("got %d changes, want %d: %+v", len(got), len(want), got)
	}
	for _, fc := range got {
		if want[fc.Path] != fc.Status {
			t.Errorf("%s: got %q want %q", fc.Path, fc.Status, want[fc.Path])
		}
	}
}

func writeFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func trimNL(s string) string { return strings.TrimSpace(s) }
