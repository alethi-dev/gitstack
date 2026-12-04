package decompose

import (
	"context"
	"testing"
)

// In this fixture, head adds need.txt and uses.txt. The fake build succeeds
// only when need.txt is present. So a cut ordering uses.txt BEFORE need.txt
// has a first prefix that "fails to build", and the reverse order builds clean.
func buildPrefixFixture(t *testing.T) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	gitFixture(t, dir, "init", "-q")
	gitFixture(t, dir, "config", "user.email", "t@t.t")
	gitFixture(t, dir, "config", "user.name", "t")
	writeFile(t, dir, "root.txt", "root\n")
	gitFixture(t, dir, "add", "-A")
	gitFixture(t, dir, "commit", "-q", "-m", "base")
	base := trimNL(gitFixture(t, dir, "rev-parse", "HEAD"))
	writeFile(t, dir, "need.txt", "dep\n")
	writeFile(t, dir, "uses.txt", "consumer\n")
	gitFixture(t, dir, "add", "-A")
	gitFixture(t, dir, "commit", "-q", "-m", "head")
	head := trimNL(gitFixture(t, dir, "rev-parse", "HEAD"))
	return dir, base, head
}

func TestCheckPrefixes(t *testing.T) {
	ctx := context.Background()
	dir, base, head := buildPrefixFixture(t)
	changed, err := ChangedFiles(ctx, dir, base, head)
	if err != nil {
		t.Fatal(err)
	}
	// fake build: succeed iff need.txt exists in the worktree.
	build := []string{"sh", "-c", "test -f need.txt"}

	// Bad ordering: consumer first.
	badCut := Cut{Units: []Unit{
		{Title: "uses", Files: []string{"uses.txt"}},
		{Title: "need", Files: []string{"need.txt"}},
	}}
	stack, cleanup, err := Materialize(ctx, dir, base, head, changed, badCut)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	results, err := CheckPrefixes(ctx, stack, badCut, build)
	if err != nil {
		t.Fatal(err)
	}
	if results[0].Built {
		t.Errorf("prefix 0 (uses before need) should fail to build")
	}
	if !results[1].Built {
		t.Errorf("prefix 1 (need present) should build")
	}
}
