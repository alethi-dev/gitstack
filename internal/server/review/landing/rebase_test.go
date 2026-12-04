package landing

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestRollbackRebasePersist exercises the record surgery that runs when a
// top-review rebase loses the final branch CAS: the just-appended patchset is
// popped, the needs-rebase flags are restored, and the patchset pin is
// deleted. The race window itself (ref moving between the pre-check and the
// CAS inside one RebaseReview call) has no injection seam, so the surgery is
// tested directly (issue #242).
func TestRollbackRebasePersist(t *testing.T) {
	bare := t.TempDir() + "/" + repotest.ID("acme", "land") + ".git" // named for a repo id: its records are on Postgres (reviewdbtest)
	if err := exec.Command("git", "--git-dir", bare, "init", "--bare").Run(); err != nil {
		t.Fatalf("git init: %v", err)
	}
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
		cmd.Env = append(cmd.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	emptyTree := git("hash-object", "-w", "-t", "tree", "/dev/null")
	c1 := git("commit-tree", emptyTree, "-m", "c1")
	c2 := git("commit-tree", emptyTree, "-p", c1, "-m", "c2")

	ctx := context.Background()
	rec := &store.Review{
		ReviewID: "R1", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		CreatedAt: "2026-05-17T10:00:00Z",
		Patchsets: []store.Patchset{
			{Num: 1, Kind: "initial", TipSHA: c1},
			{Num: 2, Kind: store.PatchsetKindRebase, TipSHA: c2},
		},
	}
	if _, err := storetest.SaveReview(ctx, bare, rec, ""); err != nil {
		t.Fatal(err)
	}
	if err := store.WritePatchsetPin(ctx, bare, "R1", 2, c2); err != nil {
		t.Fatal(err)
	}

	rollbackRebasePersist(ctx, storetest.MustOpen(t, bare), bare, "R1", 2, rebaseFlags{
		NeedsRebase: true, OntoSHA: c1, ConflictFiles: []string{"f.txt"},
	})

	got, _, err := storetest.LoadReview(ctx, bare, "R1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Patchsets) != 1 || got.Patchsets[0].Num != 1 {
		t.Fatalf("patchsets after rollback = %+v; want only patchset 1", got.Patchsets)
	}
	if !got.NeedsRebase || got.RebaseOntoSHA != c1 || len(got.RebaseConflictFiles) != 1 {
		t.Errorf("needs-rebase flags not restored: %+v", got)
	}
	pinRef, _ := refs.PatchsetRef("R1", 2)
	if _, err := refs.ReadTip(ctx, bare, pinRef); !errors.Is(err, refs.ErrNoSuchRef) {
		t.Errorf("patchset pin survived the rollback (err=%v); a phantom pin keeps an unadopted commit reachable", err)
	}

	// Idempotence on a record that never appended (patchset Num mismatch): the
	// rollback must not pop a patchset it did not create.
	rollbackRebasePersist(ctx, storetest.MustOpen(t, bare), bare, "R1", 7, rebaseFlags{})
	got, _, err = storetest.LoadReview(ctx, bare, "R1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Patchsets) != 1 {
		t.Fatalf("rollback with a foreign patchset num popped a patchset it did not append: %+v", got.Patchsets)
	}
}

func TestOntoRevSpec(t *testing.T) {
	sha := strings.Repeat("ab", 20)
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{sha, sha + "^{commit}", true},
		{"main", "refs/heads/main^{commit}", true},
		{"refs/heads/main", "refs/heads/main^{commit}", true},
		{"feat/-x", "refs/heads/feat/-x^{commit}", true},
		{"", "", false},
		{"-x", "", false},
		{"--output=pwned", "", false},
		{"refs/heads/-x", "", false},
		{"a b", "", false},
		{"ABCDEF", "refs/heads/ABCDEF^{commit}", true},
	}
	for _, c := range cases {
		got, ok := ontoRevSpec(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("ontoRevSpec(%q) = (%q, %v), want (%q, %v)", c.in, got, ok, c.want, c.ok)
		}
	}
}
