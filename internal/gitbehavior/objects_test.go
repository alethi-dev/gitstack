package gitbehavior

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// objectIDs is the id column of rev-list --objects output.
func objectIDs(out string) []string {
	var ids []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if l == "" {
			continue
		}
		id, _, _ := strings.Cut(l, " ")
		ids = append(ids, id)
	}
	return ids
}

// The commit step, step 5: the objects to upload are
// `rev-list --objects <new targets> --not <stored targets>`, and targets
// may be blobs or trees (review meta refs point straight at blobs). git
// 2.39 accepts blob and tree tips on both sides, and fails when an object
// it reaches is missing, which is the connectivity check the step relies
// on.
func TestRevListObjectsTakesBlobAndTreeTips(t *testing.T) {
	t.Parallel()
	requirePinnedGit(t)
	bare := newBare(t)
	c := commit(t, bare, "", map[string]string{"a.txt": "a\n", "d/e.txt": "e\n"}, "one")
	tree := git(t, bare, "rev-parse", c+"^{tree}")
	sub := git(t, bare, "rev-parse", c+":d")
	a := git(t, bare, "rev-parse", c+":a.txt")
	e := git(t, bare, "rev-parse", c+":d/e.txt")
	meta := blob(t, bare, "meta\n")
	git(t, bare, "update-ref", "refs/gitstack/reviews/R1/meta", meta)
	git(t, bare, "update-ref", "refs/probe/tree", tree)

	cases := []struct {
		name string
		args []string
		want []string
	}{
		{"blob tip", []string{meta}, []string{meta}},
		{"blob ref", []string{"refs/gitstack/reviews/R1/meta"}, []string{meta}},
		{"tree tip", []string{"refs/probe/tree"}, []string{tree, a, sub, e}},
		{"commit not a subtree", []string{c, "--not", sub}, []string{c, tree, a}},
		{"commit not a blob", []string{c, "--not", meta}, []string{c, tree, a, sub, e}},
		{"blob not itself", []string{meta, "--not", meta}, nil},
		{"commit not its tree", []string{c, "--not", tree}, []string{c}},
	}
	for _, tc := range cases {
		got := objectIDs(git(t, bare, append([]string{"rev-list", "--objects"}, tc.args...)...))
		if strings.Join(got, " ") != strings.Join(tc.want, " ") {
			t.Errorf("%s: rev-list --objects %v\n got %v\nwant %v", tc.name, tc.args, got, tc.want)
		}
	}

	// A missing blob fails the walk, even though rev-list never needs a
	// blob's contents.
	if err := os.Remove(filepath.Join(bare, "objects", a[:2], a[2:])); err != nil {
		t.Fatal(err)
	}
	res := run(t, bare, "", nil, "rev-list", "--objects", c, "--not", meta)
	if res.Code != 128 || res.Stderr != "fatal: missing blob object '"+a+"'\n" {
		t.Fatalf("missing blob: exit %d, stderr %q", res.Code, res.Stderr)
	}
}
