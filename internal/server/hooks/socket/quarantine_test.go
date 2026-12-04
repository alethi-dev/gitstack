package socket

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// A repo under a folder whose name holds ':', '"' and '\': git commands
// run with the quarantine's environment still read the repo's objects as
// one alternate, write into the quarantine, and Migrate moves the new
// objects into the repo.
func TestQuarantineWithAnOddRepoPath(t *testing.T) {
	ctx := context.Background()
	parent := filepath.Join(t.TempDir(), `a:b"c\d`)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	bare := filepath.Join(parent, "repo.git")
	git := func(env []string, stdin string, args ...string) string {
		t.Helper()
		cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare, Env: env}, args...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if out, err := gitcmd.Command(ctx, gitcmd.Options{}, "init", "--quiet", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	old := git(nil, "in the repo\n", "hash-object", "-w", "--stdin")

	q, err := NewQuarantine(bare)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Remove()
	git(q.Env(), "", "cat-file", "-e", old) // read through the alternate
	if v := q.envMap()["GIT_ALTERNATE_OBJECT_DIRECTORIES"]; !strings.HasPrefix(v, `"`) {
		t.Fatalf("the hook environment's alternate is unquoted: %q", v)
	}
	added := git(q.Env(), "quarantined\n", "hash-object", "-w", "--stdin")
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "cat-file", "-e", added)
	if cmd.Run() == nil {
		t.Fatal("the quarantined object reached the repo before Migrate")
	}
	if err := q.Migrate(); err != nil {
		t.Fatal(err)
	}
	git(nil, "", "cat-file", "-e", added)
}
