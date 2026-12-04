package gitbehavior

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// refNames returns the sorted distinct ref names in the calls.
func refNames(calls []call) []string {
	var names []string
	for _, c := range calls {
		for _, l := range c.Lines {
			f := strings.Fields(l)
			if len(f) == 3 && !slices.Contains(names, f[2]) {
				names = append(names, f[2])
			}
		}
	}
	slices.Sort(names)
	return names
}

// The commit step, step 3: a rebase in a temporary worktree sends the hook
// names outside refs/ (the worktree's HEAD, ORIG_HEAD, REBASE_HEAD and
// CHERRY_PICK_HEAD), which the handler drops. A detached rebase sends
// nothing under refs/. Many of its calls delete names that do not exist
// (zeros on both sides), and side transactions it did not need arrive as
// "aborted" calls with no prepared call before them.
func TestWorktreeRebaseSendsNamesOutsideRefs(t *testing.T) {
	t.Parallel()
	requirePinnedGit(t)
	bare := newBare(t)
	base := commit(t, bare, "", map[string]string{"a.txt": "a\n"}, "base")
	onto := commit(t, bare, base, map[string]string{"b.txt": "b\n"}, "onto")
	pick := commit(t, bare, base, map[string]string{"c.txt": "c\n"}, "pick")
	clash := commit(t, bare, base, map[string]string{"b.txt": "clash\n"}, "clash")
	git(t, bare, "update-ref", "refs/heads/main", onto)
	wt := filepath.Join(t.TempDir(), "wt")
	git(t, bare, "worktree", "add", "--quiet", "--detach", wt, pick)

	h := newHook(t, "")
	git(t, wt, h.args("rebase", "--quiet", "--onto", onto, base)...)
	clean := h.calls(t)
	want := []string{"CHERRY_PICK_HEAD", "HEAD", "ORIG_HEAD", "REBASE_HEAD"}
	if got := refNames(clean); !slices.Equal(got, want) {
		t.Fatalf("clean rebase names %v, want %v\n%s", got, want, fmtCalls(clean))
	}
	var aborted, zeroZero int
	for _, c := range clean {
		if c.State == "aborted" {
			aborted++
		}
		for _, l := range c.Lines {
			if strings.HasPrefix(l, zeroOID+" "+zeroOID+" ") {
				zeroZero++
			}
		}
	}
	if aborted == 0 || zeroZero == 0 {
		t.Fatalf("clean rebase: %d aborted calls, %d zero-to-zero lines; want some of each\n%s",
			aborted, zeroZero, fmtCalls(clean))
	}

	// A conflict, then --abort, adds no new names.
	h.reset(t)
	git(t, wt, "checkout", "--quiet", "--detach", clash)
	if res := run(t, wt, "", nil, h.args("rebase", "--quiet", "--onto", onto, base)...); res.Code == 0 {
		t.Fatal("conflicting rebase succeeded")
	}
	git(t, wt, h.args("rebase", "--abort")...)
	if got := refNames(h.calls(t)); !slices.Equal(got, want) {
		t.Fatalf("conflicting rebase names %v, want %v\n%s", got, want, fmtCalls(h.calls(t)))
	}

	// Removing the worktree runs no hook.
	h.reset(t)
	git(t, bare, h.args("worktree", "remove", "--force", wt)...)
	wantCalls(t, "worktree remove", h.calls(t), nil)
}
