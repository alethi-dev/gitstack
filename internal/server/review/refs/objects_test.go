package refs

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initBareForTest(t *testing.T) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "bare.git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	return bare
}

func TestHashObjectWritesBlob(t *testing.T) {
	bare := initBareForTest(t)
	sha, err := HashObject(context.Background(), bare, []byte("hello world\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(sha) != 40 {
		t.Errorf("sha len = %d; want 40", len(sha))
	}
	out, err := exec.Command("git", "--git-dir", bare, "cat-file", "-p", sha).Output()
	if err != nil {
		t.Fatalf("cat-file: %v", err)
	}
	if string(out) != "hello world\n" {
		t.Errorf("contents = %q", out)
	}
}

func TestHashObjectIsDeterministic(t *testing.T) {
	bare := initBareForTest(t)
	body := []byte(`{"op":"comment_created"}` + "\n")
	a, _ := HashObject(context.Background(), bare, body)
	b, _ := HashObject(context.Background(), bare, body)
	if a != b {
		t.Errorf("HashObject not deterministic: %s vs %s", a, b)
	}
}

func TestHashObjectEmpty(t *testing.T) {
	bare := initBareForTest(t)
	sha, err := HashObject(context.Background(), bare, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sha, "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391") {
		t.Errorf("empty blob sha = %q", sha)
	}
}

func TestMakeTreeSingleFile(t *testing.T) {
	bare := initBareForTest(t)
	blob, _ := HashObject(context.Background(), bare, []byte(`{"op":"x"}`))
	tree, err := MakeTree(context.Background(), bare, []TreeEntry{
		{Name: "op-001.json", Mode: "100644", SHA: blob},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(tree) != 40 {
		t.Errorf("tree sha len = %d", len(tree))
	}
	out, _ := exec.Command("git", "--git-dir", bare, "ls-tree", tree).Output()
	if !strings.Contains(string(out), "op-001.json") {
		t.Errorf("tree missing op-001.json: %q", out)
	}
}

func TestMakeTreeMultipleFiles(t *testing.T) {
	bare := initBareForTest(t)
	a, _ := HashObject(context.Background(), bare, []byte("A"))
	b, _ := HashObject(context.Background(), bare, []byte("B"))
	c, _ := HashObject(context.Background(), bare, []byte("C"))
	tree, err := MakeTree(context.Background(), bare, []TreeEntry{
		{Name: "op-001.json", Mode: "100644", SHA: a},
		{Name: "op-002.json", Mode: "100644", SHA: b},
		{Name: "op-003.json", Mode: "100644", SHA: c},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, _ := exec.Command("git", "--git-dir", bare, "ls-tree", tree).Output()
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 3 {
		t.Errorf("entries = %d; want 3", len(lines))
	}
	if !strings.Contains(lines[0], "op-001.json") || !strings.Contains(lines[2], "op-003.json") {
		t.Errorf("entries not sorted: %q", out)
	}
}

func TestMakeTreeNestedTreeEntry(t *testing.T) {
	bare := initBareForTest(t)
	blob, _ := HashObject(context.Background(), bare, []byte("package auth\n"))
	subTree, err := MakeTree(context.Background(), bare, []TreeEntry{
		{Name: "user.go", SHA: blob},
	})
	if err != nil {
		t.Fatal(err)
	}
	root, err := MakeTree(context.Background(), bare, []TreeEntry{
		{Name: "main.go", SHA: blob},
		{Name: "auth", SHA: subTree, Type: TreeEntryTree},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("git", "--git-dir", bare, "ls-tree", root).Output()
	if err != nil {
		t.Fatalf("ls-tree: %v", err)
	}
	s := string(out)
	if !strings.Contains(s, "040000 tree "+subTree+"\tauth") {
		t.Errorf("root tree missing tree entry for auth:\n%s", s)
	}
	if !strings.Contains(s, "100644 blob "+blob+"\tmain.go") {
		t.Errorf("root tree missing blob entry for main.go:\n%s", s)
	}
	// The nested file is reachable through the subdirectory.
	nested, err := exec.Command("git", "--git-dir", bare, "ls-tree", "-r", root).Output()
	if err != nil {
		t.Fatalf("ls-tree -r: %v", err)
	}
	if !strings.Contains(string(nested), "auth/user.go") {
		t.Errorf("recursive listing missing auth/user.go:\n%s", nested)
	}
}

func TestMakeTreeRejectsUnknownType(t *testing.T) {
	bare := initBareForTest(t)
	blob, _ := HashObject(context.Background(), bare, []byte("x"))
	if _, err := MakeTree(context.Background(), bare, []TreeEntry{
		{Name: "thing", SHA: blob, Type: "commit"},
	}); err == nil {
		t.Errorf("unknown entry type accepted")
	}
}

func TestMakeTreeRejectsEmpty(t *testing.T) {
	bare := initBareForTest(t)
	if _, err := MakeTree(context.Background(), bare, nil); err == nil {
		t.Errorf("empty tree accepted")
	}
}

func TestMakeTreeRejectsBadName(t *testing.T) {
	bare := initBareForTest(t)
	blob, _ := HashObject(context.Background(), bare, []byte("x"))
	bad := []string{"", "../escape", "with space.json", "with/slash.json"}
	for _, n := range bad {
		if _, err := MakeTree(context.Background(), bare, []TreeEntry{
			{Name: n, Mode: "100644", SHA: blob},
		}); err == nil {
			t.Errorf("name %q accepted", n)
		}
	}
}

func TestCommitTreeOverridesAuthorAndCommitter(t *testing.T) {
	bare := initBareForTest(t)
	blob, _ := HashObject(context.Background(), bare, []byte(`{"op":"x"}`))
	tree, _ := MakeTree(context.Background(), bare, []TreeEntry{
		{Name: "op-001.json", Mode: "100644", SHA: blob},
	})

	sha, err := CommitTree(context.Background(), bare, CommitTreeArgs{
		Tree:           tree,
		Parent:         "",
		AuthorName:     "user-" + testULID,
		AuthorEmail:    testULID + "@users.gitstack",
		AuthorWhen:     "2026-05-09T12:00:00Z",
		CommitterName:  "gitstack-server",
		CommitterEmail: "server@gitstack",
		CommitterWhen:  "2026-05-09T12:00:01Z",
		Message:        "submit review: 1 op",
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("git", "--git-dir", bare, "cat-file", "-p", sha).Output()
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, "author user-"+testULID) {
		t.Errorf("missing author override:\n%s", s)
	}
	if !strings.Contains(s, "committer gitstack-server") {
		t.Errorf("missing committer override:\n%s", s)
	}
	if !strings.Contains(s, "submit review: 1 op") {
		t.Errorf("missing message:\n%s", s)
	}
}

func TestCommitTreeChainsOnParent(t *testing.T) {
	bare := initBareForTest(t)
	a, _ := HashObject(context.Background(), bare, []byte("A"))
	treeA, _ := MakeTree(context.Background(), bare, []TreeEntry{
		{Name: "op-001.json", Mode: "100644", SHA: a},
	})
	parent, err := CommitTree(context.Background(), bare, CommitTreeArgs{
		Tree:       treeA,
		AuthorName: "u", AuthorEmail: "u@x", AuthorWhen: "2026-05-09T12:00:00Z",
		CommitterName: "s", CommitterEmail: "s@x", CommitterWhen: "2026-05-09T12:00:00Z",
		Message: "first",
	})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := HashObject(context.Background(), bare, []byte("B"))
	treeB, _ := MakeTree(context.Background(), bare, []TreeEntry{
		{Name: "op-001.json", Mode: "100644", SHA: b},
	})
	child, err := CommitTree(context.Background(), bare, CommitTreeArgs{
		Tree:       treeB,
		Parent:     parent,
		AuthorName: "u", AuthorEmail: "u@x", AuthorWhen: "2026-05-09T12:00:01Z",
		CommitterName: "s", CommitterEmail: "s@x", CommitterWhen: "2026-05-09T12:00:01Z",
		Message: "second",
	})
	if err != nil {
		t.Fatal(err)
	}
	out, _ := exec.Command("git", "--git-dir", bare, "rev-list", "--parents", "-n", "1", child).Output()
	if !strings.Contains(strings.TrimSpace(string(out)), parent) {
		t.Errorf("child %s does not list parent %s; rev-list = %q", child, parent, out)
	}
}

func TestUpdateRefCreatesNewRef(t *testing.T) {
	bare := initBareForTest(t)
	sha := makeOpCommit(t, bare, "")

	err := UpdateRef(context.Background(), bare,
		"refs/reviews/Iaaaa1111aaaa1111aaaa1111aaaa1111aaaa1111/users/"+testULID,
		sha, "")
	if err != nil {
		t.Fatal(err)
	}
	out, _ := exec.Command("git", "--git-dir", bare, "rev-parse",
		"refs/reviews/Iaaaa1111aaaa1111aaaa1111aaaa1111aaaa1111/users/"+testULID).Output()
	if strings.TrimSpace(string(out)) != sha {
		t.Errorf("ref tip = %q want %q", out, sha)
	}
}

func TestUpdateRefAdvancesCAS(t *testing.T) {
	bare := initBareForTest(t)
	refName := "refs/reviews/Ibbbb2222bbbb2222bbbb2222bbbb2222bbbb2222/users/" + testULID
	first := makeOpCommit(t, bare, "")
	if err := UpdateRef(context.Background(), bare, refName, first, ""); err != nil {
		t.Fatal(err)
	}
	second := makeOpCommit(t, bare, first)
	if err := UpdateRef(context.Background(), bare, refName, second, first); err != nil {
		t.Fatal(err)
	}
	out, _ := exec.Command("git", "--git-dir", bare, "rev-parse", refName).Output()
	if strings.TrimSpace(string(out)) != second {
		t.Errorf("ref = %q want %q", out, second)
	}
}

func TestUpdateRefDetectsNonFastForward(t *testing.T) {
	bare := initBareForTest(t)
	refName := "refs/reviews/Icccc3333cccc3333cccc3333cccc3333cccc3333/users/" + testULID
	first := makeOpCommit(t, bare, "")
	UpdateRef(context.Background(), bare, refName, first, "")

	second := makeOpCommit(t, bare, first)
	err := UpdateRef(context.Background(), bare, refName, second, "")
	if !errors.Is(err, ErrNonFastForward) {
		t.Errorf("err = %v; want ErrNonFastForward", err)
	}
}

func makeOpCommit(t *testing.T, bare, parent string) string {
	t.Helper()
	blob, err := HashObject(context.Background(), bare, []byte(`{"op":"test"}`))
	if err != nil {
		t.Fatal(err)
	}
	tree, err := MakeTree(context.Background(), bare, []TreeEntry{
		{Name: "op-001.json", Mode: "100644", SHA: blob},
	})
	if err != nil {
		t.Fatal(err)
	}
	sha, err := CommitTree(context.Background(), bare, CommitTreeArgs{
		Tree:       tree,
		Parent:     parent,
		AuthorName: "u", AuthorEmail: "u@x", AuthorWhen: "2026-05-09T12:00:00Z",
		CommitterName: "s", CommitterEmail: "s@x", CommitterWhen: "2026-05-09T12:00:00Z",
		Message: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	return sha
}

// ForceUpdateRefs moves its refs in one transaction: a target git refuses
// leaves every other ref where it was.
func TestForceUpdateRefsMovesAllOrNone(t *testing.T) {
	ctx := context.Background()
	bare := initBareForTest(t)
	at := func(ref string) string {
		out, _ := exec.Command("git", "--git-dir", bare, "rev-parse", "--verify", "--quiet", ref).Output()
		return strings.TrimSpace(string(out))
	}
	one := makeOpCommit(t, bare, "")
	two := makeOpCommit(t, bare, one)
	const a, b = "refs/gitstack/reviews/R1/patchsets/1", "refs/gitstack/reviews/R2/patchsets/1"

	if err := ForceUpdateRefs(ctx, bare, nil); err != nil {
		t.Fatalf("no targets: %v", err)
	}
	if err := ForceUpdateRefs(ctx, bare, []RefTarget{{Ref: a, SHA: one}, {Ref: b, SHA: one}}); err != nil {
		t.Fatal(err)
	}
	if at(a) != one || at(b) != one {
		t.Fatalf("a, b = %q, %q; want both at %s", at(a), at(b), one)
	}
	for name, bad := range map[string]string{
		"missing object": "1111111111111111111111111111111111111111",
		"empty":          "",
		"line break":     two + "\ndelete " + a,
	} {
		if err := ForceUpdateRefs(ctx, bare, []RefTarget{{Ref: a, SHA: two}, {Ref: b, SHA: bad}}); err == nil {
			t.Errorf("%s: no error", name)
		}
		if at(a) != one || at(b) != one {
			t.Fatalf("%s: a, b = %q, %q; want neither moved", name, at(a), at(b))
		}
	}
}
