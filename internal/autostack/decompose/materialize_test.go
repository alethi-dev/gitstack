package decompose

import (
	"context"
	"testing"
)

// buildBaseHead creates a repo where base has a.txt+gone.txt and head
// modifies a.txt, adds b.txt and "café notes.txt", deletes gone.txt.
// Returns dir, base, head.
func buildBaseHead(t *testing.T) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	gitFixture(t, dir, "init", "-q")
	gitFixture(t, dir, "config", "user.email", "t@t.t")
	gitFixture(t, dir, "config", "user.name", "t")
	writeFile(t, dir, "a.txt", "one\n")
	writeFile(t, dir, "gone.txt", "bye\n")
	gitFixture(t, dir, "add", "-A")
	gitFixture(t, dir, "commit", "-q", "-m", "base")
	base := trimNL(gitFixture(t, dir, "rev-parse", "HEAD"))
	writeFile(t, dir, "a.txt", "two\n")
	writeFile(t, dir, "b.txt", "new\n")
	writeFile(t, dir, "café notes.txt", "new\n")
	gitFixture(t, dir, "rm", "-q", "gone.txt")
	gitFixture(t, dir, "add", "-A")
	gitFixture(t, dir, "commit", "-q", "-m", "head")
	head := trimNL(gitFixture(t, dir, "rev-parse", "HEAD"))
	return dir, base, head
}

func TestMaterializeAndVerifyUnion(t *testing.T) {
	ctx := context.Background()
	dir, base, head := buildBaseHead(t)
	changed, err := ChangedFiles(ctx, dir, base, head)
	if err != nil {
		t.Fatal(err)
	}
	cut := Cut{Units: []Unit{
		{Title: "modify a, drop gone", Files: []string{"a.txt", "gone.txt"}},
		{Title: "add b and the notes", Files: []string{"b.txt", "café notes.txt"}},
	}}
	if err := cut.Validate(changed); err != nil {
		t.Fatal(err)
	}
	stack, cleanup, err := Materialize(ctx, dir, base, head, changed, cut)
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	defer cleanup()

	if len(stack.Commits) != 2 {
		t.Fatalf("got %d commits, want 2", len(stack.Commits))
	}
	ok, err := VerifyUnion(ctx, dir, stack.Commits[len(stack.Commits)-1], head)
	if err != nil {
		t.Fatalf("VerifyUnion: %v", err)
	}
	if !ok {
		t.Errorf("union diff != original: stack tip tree differs from head")
	}
}

func TestVerifyUnionDetectsDifference(t *testing.T) {
	ctx := context.Background()
	dir, base, head := buildBaseHead(t)
	ok, err := VerifyUnion(ctx, dir, base, head) // base vs head obviously differ
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Error("VerifyUnion(base, head) = true, want false")
	}
}
