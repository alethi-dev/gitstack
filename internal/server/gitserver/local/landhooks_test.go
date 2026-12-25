package local

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
)

// commitStepCall is one call the lease's reference-transaction stub made
// to the commit step: its state header and the ref lines it sent.
type commitStepCall struct {
	state string
	names []string
}

// countCommitStepCalls puts a curl in front of the real one on PATH for
// the rest of t, which records each call the server's hook stubs make
// (the reference-transaction stub's to the commit step among them), and
// returns a reader of the commit step's calls so far.
func countCommitStepCalls(t *testing.T) func() []commitStepCall {
	t.Helper()
	real, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("no curl: the lease's hook stub needs it")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	shim := fmt.Sprintf(`#!/bin/sh
body=$(cat)
{
	printf 'call'
	for a in "$@"; do printf ' %%s' "$a"; done
	printf '\n%%s\n' "$body"
} >> %s
printf '%%s\n' "$body" | exec %s "$@"
`, shellQuoteT(log), shellQuoteT(real))
	if err := os.WriteFile(filepath.Join(dir, "curl"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() []commitStepCall {
		b, err := os.ReadFile(log)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		var calls []commitStepCall
		var cur *commitStepCall
		for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
			if args, ok := strings.CutPrefix(l, "call "); ok {
				cur = nil
				if !strings.Contains(args, "http://hook"+repocache.HookPath) {
					continue // a receive-pack hook's call
				}
				_, state, _ := strings.Cut(args, repocache.HookStateHeader+": ")
				state, _, _ = strings.Cut(state, " ")
				calls = append(calls, commitStepCall{state: state})
				cur = &calls[len(calls)-1]
				continue
			}
			if f := strings.SplitN(l, " ", 3); cur != nil && len(f) == 3 {
				cur.names = append(cur.names, f[2])
			}
		}
		return calls
	}
}

func shellQuoteT(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// A land that restacks the reviews above it rebases each in a temporary
// worktree of the cache, and git runs the reference-transaction hook for
// every HEAD the worktree and the rebase move. The commit step stores
// none of those names, so the hook stub answers them itself: every call
// that reaches the commit step names a stored ref, and the land still
// commits every ref it moves to the truth.
func TestRestackLandAsksTheCommitStepOnlyAboutStoredRefs(t *testing.T) {
	s := newLinearStack(t, 7)
	calls := countCommitStepCalls(t)
	res, err := s.stacks().Land(context.Background(), gitserver.LandRequest{Repo: s.repo, Branch: "feat",
		TargetReviewID: "R1", LanderULID: catchUpPusher, DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Restacked) != 6 {
		t.Fatalf("restacked %v, want the 6 reviews above R1", res.Restacked)
	}
	got := calls()
	if len(got) == 0 {
		t.Fatal("the land never reached the commit step")
	}
	for _, c := range got {
		stored := false
		for _, n := range c.names {
			stored = stored || repocache.Stored(n)
		}
		if !stored || (c.state != repocache.StatePrepared && c.state != repocache.StateCommitted && c.state != repocache.StateAborted) {
			t.Errorf("the commit step was asked about a %s transaction of %v, which it stores nothing of", c.state, c.names)
		}
	}
	t.Logf("%d calls to the commit step", len(got))

	truth := onCore(t).Truth(t, repoIDOf(s.bare))
	cache := coreDir(t, s.bare)
	for _, ref := range []string{"refs/heads/main", "refs/heads/feat", "refs/gitstack/branches/feat/manifest",
		"refs/gitstack/reviews/R2/patchsets/2", "refs/gitstack/reviews/R7/patchsets/2"} {
		if want := gittest.Git(t, cache, "rev-parse", ref); truth[ref] != want {
			t.Errorf("%s: truth %q, cache %q", ref, truth[ref], want)
		}
	}
}
