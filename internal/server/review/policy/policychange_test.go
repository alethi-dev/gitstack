package policy

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// deleted marks a path writeCommit deletes.
const deleted = "\x00deleted"

// writeCommit writes one commit on parent changing files (path -> body,
// or deleted) and returns its id.
func writeCommit(t *testing.T, bare, parent, msg string, files map[string]string) string {
	t.Helper()
	var in strings.Builder
	fmt.Fprintf(&in, "reset refs/heads/fixture\nfrom %s\n", parent)
	fmt.Fprintf(&in, "commit refs/heads/fixture\nmark :1\nauthor A <a@example.com> 1700000000 +0000\ncommitter A <a@example.com> 1700000000 +0000\ndata %d\n%s\n", len(msg)+1, msg)
	for p, body := range files {
		if body == deleted {
			fmt.Fprintf(&in, "D %s\n", p)
			continue
		}
		fmt.Fprintf(&in, "M 100644 inline %s\ndata %d\n%s\n", p, len(body), body)
	}
	in.WriteString("\nget-mark :1\n")
	return strings.TrimSpace(gittest.FastImport(t, bare, in.String()))
}

// ReviewPolicyChange says whether the slice changes policy.star, on
// either side of a rename, and hands over the review's own version of it.
func TestReviewPolicyChangeScript(t *testing.T) {
	bare := initBare(t)
	root := gittest.WriteCommits(t, bare, gittest.Commit{Ref: "refs/heads/main", Message: "root", Files: map[string]string{"README": "hi\n"}})[0]
	add := writeCommit(t, bare, root, "add", map[string]string{policyscript.Path: "v1\n"})
	modify := writeCommit(t, bare, add, "modify", map[string]string{policyscript.Path: "v2\n"})
	renameOut := writeCommit(t, bare, modify, "rename out", map[string]string{policyscript.Path: deleted, ".gitstack/old.star": "v2\n"})
	renameIn := writeCommit(t, bare, renameOut, "rename in", map[string]string{".gitstack/old.star": deleted, policyscript.Path: "v2\n"})
	del := writeCommit(t, bare, renameIn, "delete", map[string]string{policyscript.Path: deleted})
	other := writeCommit(t, bare, del, "other", map[string]string{"README": "bye\n"})
	ctx := context.Background()
	for _, tt := range []struct {
		name      string
		base, tip string
		touches   bool
		script    []byte
	}{
		{"add", root, add, true, []byte("v1\n")},
		{"modify", add, modify, true, []byte("v2\n")},
		{"rename away", modify, renameOut, true, nil},
		{"rename to", renameOut, renameIn, true, []byte("v2\n")},
		{"delete", renameIn, del, true, nil},
		{"other file", del, other, false, nil},
	} {
		rev := &store.Review{ReviewID: "R1", BaseBranch: "main", Patchsets: []store.Patchset{{Num: 1, BaseSHA: tt.base, TipSHA: tt.tip}}}
		got, err := ReviewPolicyChange(ctx, bare, rev)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if got.TouchesScript != tt.touches || !bytes.Equal(got.NewScript, tt.script) || (got.NewScript == nil) != (tt.script == nil) {
			t.Errorf("%s: TouchesScript = %v, NewScript = %q; want %v, %q", tt.name, got.TouchesScript, got.NewScript, tt.touches, tt.script)
		}
		if len(got.Commits) != 1 || got.Commits[0].SHA != tt.tip {
			t.Errorf("%s: Commits = %+v", tt.name, got.Commits)
		}
	}

	// The stack runs from where the tip leaves main (root) to the tip.
	rev := &store.Review{ReviewID: "R1", BaseBranch: "main", Patchsets: []store.Patchset{{Num: 1, BaseSHA: add, TipSHA: modify}}}
	got, err := ReviewPolicyChange(ctx, bare, rev)
	if err != nil {
		t.Fatal(err)
	}
	if want := []policyscript.File{{Path: policyscript.Path, Status: "added", Added: 1, Size: 3}}; !reflect.DeepEqual(got.StackFiles, want) {
		t.Errorf("StackFiles = %+v; want %+v", got.StackFiles, want)
	}
	if want := []policyscript.File{{Path: policyscript.Path, Status: "modified", Added: 1, Removed: 1, Size: 3}}; !reflect.DeepEqual(got.Files, want) {
		t.Errorf("Files = %+v; want %+v", got.Files, want)
	}
	if got.Diffs[policyscript.Path].Added[0] != "v2" {
		t.Errorf("Diffs = %+v", got.Diffs)
	}

	rev.BaseBranch = "--output=pwned"
	if _, err := ReviewPolicyChange(ctx, bare, rev); err == nil {
		t.Error("an option-shaped base branch resolved")
	}
	if _, err := os.Stat(filepath.Join(bare, "pwned")); err == nil {
		t.Error("git read the base branch as an option")
	}
	if got, err := ReviewPolicyChange(ctx, bare, &store.Review{ReviewID: "R1"}); err != nil || !reflect.DeepEqual(got, ReviewChange{}) {
		t.Errorf("no patchsets = %+v, %v", got, err)
	}
}

// A patchset that records its base is read once; what a caller does to
// the result never reaches the memo. One without a recorded base is read
// every time.
func TestReviewPolicyChangeMemo(t *testing.T) {
	bare := initBare(t)
	ids := gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Message: "root", Files: map[string]string{"README": "hi\n"}},
		gittest.Commit{Parent: ":1", Message: "tip\n\nSigned-off-by: A <a@example.com>", Files: map[string]string{policyscript.Path: "v1\n", "a.txt": "a\n"}},
	)
	root, tip := ids[0], ids[1]
	ctx := context.Background()
	rev := &store.Review{ReviewID: "R1", Patchsets: []store.Patchset{{Num: 1, BaseSHA: root, TipSHA: tip}}}
	first, err := ReviewPolicyChange(ctx, bare, rev)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := ReviewPolicyChange(ctx, bare, rev)
	first.Files[0].Path = "changed"
	first.StackFiles[0].Path = "changed"
	first.NewScript[0] = 'X'
	first.Diffs["a.txt"].Added[0] = "changed"
	first.Commits[0].Trailers["Signed-off-by"][0] = "changed"

	// The memo answers even with the repository gone.
	if err := os.RemoveAll(bare); err != nil {
		t.Fatal(err)
	}
	got, err := ReviewPolicyChange(ctx, bare, rev)
	if err != nil {
		t.Fatalf("memoized read: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("memoized = %+v\nwant %+v", got, want)
	}
}

// A patchset with no recorded base is memoized by the range it resolves
// to (from the merge base with its base branch), which names the change
// as a recorded base would: both read the same Key.
func TestReviewPolicyChangeUnrecordedBaseMemoizedByRange(t *testing.T) {
	bare := initBare(t)
	ids := gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Message: "root", Files: map[string]string{"README": "hi\n"}},
		gittest.Commit{Parent: ":1", Message: "tip", Files: map[string]string{"a.txt": "a\n"}},
	)
	rev := &store.Review{ReviewID: "R1", BaseBranch: "main", Patchsets: []store.Patchset{{Num: 1, TipSHA: ids[1]}}}
	got, err := ReviewPolicyChange(context.Background(), bare, rev)
	if err != nil || len(got.Files) != 1 || got.Files[0].Path != "a.txt" || got.Key == "" {
		t.Fatalf("change = %+v, %v", got, err)
	}
	changeMemo.mu.Lock()
	before := len(changeMemo.m)
	changeMemo.mu.Unlock()
	recorded := &store.Review{ReviewID: "R1", BaseBranch: "main", Patchsets: []store.Patchset{{Num: 1, BaseSHA: ids[0], TipSHA: ids[1]}}}
	again, err := ReviewPolicyChange(context.Background(), bare, recorded)
	if err != nil || !reflect.DeepEqual(again, got) {
		t.Fatalf("recorded base = %+v, %v; want %+v", again, err, got)
	}
	changeMemo.mu.Lock()
	after := len(changeMemo.m)
	changeMemo.mu.Unlock()
	if after != before {
		t.Errorf("memo grew from %d to %d entries; want a hit", before, after)
	}
}

// With the base branch's tip given, the stack base is memoized by the
// review's tip and it: a second read runs no git.
func TestReviewPolicyChangeAtMemoizesTheStackBase(t *testing.T) {
	bare := initBare(t)
	ids := gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Message: "root", Files: map[string]string{"README": "hi\n"}},
		gittest.Commit{Parent: ":1", Message: "tip", Files: map[string]string{"a.txt": "a\n"}},
	)
	rev := &store.Review{ReviewID: "R1", BaseBranch: "main", Patchsets: []store.Patchset{{Num: 1, BaseSHA: ids[0], TipSHA: ids[1]}}}
	first, err := ReviewPolicyChangeAt(context.Background(), bare, rev, ids[0])
	if err != nil || first.Key == "" {
		t.Fatalf("change = %+v, %v", first, err)
	}
	count := gittest.CountGit(t, bare)
	again, err := ReviewPolicyChangeAt(context.Background(), bare, rev, ids[0])
	if err != nil || !reflect.DeepEqual(again, first) {
		t.Fatalf("again = %+v, %v; want %+v", again, err, first)
	}
	if ran := count(); len(ran) != 0 {
		t.Errorf("a memoized change ran git: %q", ran)
	}
}

// The memo is bounded by the bytes it holds and cleared when full.
func TestChangeMemoBound(t *testing.T) {
	m := &changeMemoT{m: map[string]ReviewChange{}}
	big := ReviewChange{NewScript: make([]byte, changeMemoMaxBytes/2+1)}
	m.put("a", big)
	m.put("a", big) // a replaced entry is counted once
	if _, ok := m.get("a"); !ok || len(m.m) != 1 {
		t.Fatalf("memo = %d entries; want a", len(m.m))
	}
	m.put("b", big)
	if _, ok := m.get("a"); ok {
		t.Error("a full memo kept its old entries")
	}
	if _, ok := m.get("b"); !ok || m.bytes != big.size() {
		t.Errorf("memo holds %d bytes; want b alone", m.bytes)
	}
	m.put("c", ReviewChange{NewScript: make([]byte, changeMemoMaxBytes+1)})
	if _, ok := m.get("c"); ok {
		t.Error("an entry over the bound was kept")
	}
}
