package gitbehavior

import (
	"slices"
	"strings"
	"testing"
)

// looseRefs builds a bare repo with three loose refs, one of them pointing
// straight at a blob the way review meta refs do, and returns the repo, the
// commit and the blob.
func looseRefs(t *testing.T) (bare, c, meta string) {
	t.Helper()
	bare = newBare(t)
	c = commit(t, bare, "", map[string]string{"a.txt": "a\n"}, "one")
	meta = blob(t, bare, "meta\n")
	git(t, bare, "update-ref", "refs/heads/main", c)
	git(t, bare, "update-ref", "refs/heads/topic", c)
	git(t, bare, "update-ref", "refs/gitstack/reviews/R1/meta", meta)
	return bare, c, meta
}

// prepared returns the lines of every prepared call, in order.
func prepared(calls []call) []string {
	var out []string
	for _, c := range calls {
		if c.State == "prepared" {
			out = append(out, c.Lines...)
		}
	}
	return out
}

// Rule 7 ("Git never tidies a cache on its own"): gc packs refs, and in git
// 2.39 the hook sees that as one transaction creating every packed ref from
// zero, then one transaction per loose ref deleting it. Each delete line is
// byte for byte the line a compare-and-swap delete (update-ref -d <ref>
// <old>) sends for that ref, so a hook cannot tell housekeeping from a real
// delete. (The real delete of HEAD's branch also sends a line for HEAD,
// which gc does not; the handler drops HEAD either way.)
func TestGCSendsPackedRefsThenADeletePerLooseRef(t *testing.T) {
	t.Parallel()
	requirePinnedGit(t)
	bare, c, meta := looseRefs(t)
	h := newHook(t, "")
	git(t, bare, h.args("gc", "--quiet")...)

	got := h.calls(t)
	want := pair(
		line(zeroOID, meta, "refs/gitstack/reviews/R1/meta"),
		line(zeroOID, c, "refs/heads/main"),
		line(zeroOID, c, "refs/heads/topic"),
	)
	if len(got) < 2 {
		t.Fatalf("gc: hook calls %s", fmtCalls(got))
	}
	wantCalls(t, "gc packed-refs transaction", got[:2], want)

	// Then a prepared+committed pair per loose ref, each a single delete.
	deletes := got[2:]
	var gcLines []string
	for i := 0; i < len(deletes); i += 2 {
		if i+1 >= len(deletes) {
			t.Fatalf("gc: unpaired call %s", deletes[i])
		}
		wantCalls(t, "gc loose delete", deletes[i:i+2], pair(deletes[i].Lines...))
		if len(deletes[i].Lines) != 1 {
			t.Fatalf("gc: delete call carries %d lines, want 1: %s", len(deletes[i].Lines), deletes[i])
		}
		gcLines = append(gcLines, deletes[i].Lines[0])
	}
	slices.Sort(gcLines)
	wantDeletes := []string{
		line(meta, zeroOID, "refs/gitstack/reviews/R1/meta"),
		line(c, zeroOID, "refs/heads/main"),
		line(c, zeroOID, "refs/heads/topic"),
	}
	if !slices.Equal(gcLines, wantDeletes) {
		t.Fatalf("gc delete lines\n got: %q\nwant: %q", gcLines, wantDeletes)
	}

	// The same deletes made for real, in a twin repo.
	twin, tc, tmeta := looseRefs(t)
	if tc != c || tmeta != meta {
		t.Fatalf("twin repo differs: %s %s vs %s %s", tc, tmeta, c, meta)
	}
	real := newHook(t, "")
	git(t, twin, real.args("update-ref", "-d", "refs/heads/main", c)...)
	git(t, twin, real.args("update-ref", "-d", "refs/heads/topic", c)...)
	git(t, twin, real.args("update-ref", "-d", "refs/gitstack/reviews/R1/meta", meta)...)
	var realLines []string
	for _, l := range prepared(real.calls(t)) {
		if l == line(c, zeroOID, "HEAD") {
			continue // the deleted branch is HEAD's; gc sends no HEAD line
		}
		realLines = append(realLines, l)
	}
	slices.Sort(realLines)
	if !slices.Equal(realLines, gcLines) {
		t.Fatalf("gc deletes differ from real deletes\n  gc: %q\nreal: %q", gcLines, realLines)
	}

	// Nothing was actually lost: the refs are packed now.
	for _, ref := range []string{"refs/heads/main", "refs/heads/topic", "refs/gitstack/reviews/R1/meta"} {
		if !refExists(t, bare, ref) {
			t.Fatalf("%s gone after gc", ref)
		}
	}
}

// Rule 7: pack-refs --all, which gc runs and which runs on its own too,
// does the same as gc: the newly packed refs as creates, then a delete per
// loose ref. Refs that were already packed are not sent again.
func TestPackRefsSendsPackedRefsThenADeletePerLooseRef(t *testing.T) {
	t.Parallel()
	requirePinnedGit(t)
	bare, c, _ := looseRefs(t)
	git(t, bare, "pack-refs", "--all")
	git(t, bare, "update-ref", "refs/heads/loose", c)

	h := newHook(t, "")
	git(t, bare, h.args("pack-refs", "--all")...)
	want := append(pair(line(zeroOID, c, "refs/heads/loose")),
		pair(line(c, zeroOID, "refs/heads/loose"))...)
	wantCalls(t, "pack-refs --all", h.calls(t), want)
}

// Risks, "the hook behaves differently than expected": deleting a ref that
// is only in packed-refs runs the hook twice, once for the packed-refs file
// and once for the loose side, both prepared before either commits. The
// packed-refs call always carries zeros for the old value, even when the
// caller gave one; only the second call has it. The design treats the
// duplicate as harmless (a line already applied is done) and takes $old
// from the cache, never from the line.
func TestPackedRefDeleteCallsTheHookTwice(t *testing.T) {
	t.Parallel()
	requirePinnedGit(t)
	bare, c, _ := looseRefs(t)
	git(t, bare, "pack-refs", "--all")

	h := newHook(t, "")
	git(t, bare, h.args("update-ref", "-d", "refs/heads/topic", c)...)
	packed := line(zeroOID, zeroOID, "refs/heads/topic")
	l := line(c, zeroOID, "refs/heads/topic")
	wantCalls(t, "packed delete with old value", h.calls(t), []call{
		{State: "prepared", Lines: []string{packed}},
		{State: "prepared", Lines: []string{l}},
		{State: "committed", Lines: []string{packed}},
		{State: "committed", Lines: []string{l}},
	})

	// Without an old value both calls carry zeros for old. Deleting HEAD's
	// branch adds a HEAD line to the loose-side call only.
	h.reset(t)
	git(t, bare, h.args("update-ref", "-d", "refs/heads/main")...)
	l = line(zeroOID, zeroOID, "refs/heads/main")
	head := line(zeroOID, zeroOID, "HEAD")
	wantCalls(t, "packed delete without old value", h.calls(t), []call{
		{State: "prepared", Lines: []string{l}},
		{State: "prepared", Lines: []string{l, head}},
		{State: "committed", Lines: []string{l}},
		{State: "committed", Lines: []string{l, head}},
	})
}

// The commit step's committed callback (repocache handOver): deleting a
// ref that is both packed and loose, as a cache holds one after a cold fill
// packed it and a later write moved it, runs the hook twice as for a packed
// ref, and git commits the packed side first, while the loose file still
// holds the old value. Only the loose side's committed call finds the ref
// gone, so the commit step checks the cache once that one commits.
func TestPackedAndLooseRefDeleteCommitsThePackedSideFirst(t *testing.T) {
	t.Parallel()
	requirePinnedGit(t)
	bare, c1, _ := looseRefs(t)
	git(t, bare, "pack-refs", "--all")
	c2 := commit(t, bare, c1, map[string]string{"a.txt": "b\n"}, "two")
	git(t, bare, "update-ref", "refs/heads/topic", c2) // loose c2 over packed c1

	h := newHook(t, `printf '# topic %s\n' "$(git for-each-ref --format='%(objectname)' refs/heads/topic)" >> "$log"`)
	git(t, bare, h.args("update-ref", "-d", "refs/heads/topic", c2)...)
	packed := line(zeroOID, zeroOID, "refs/heads/topic")
	l := line(c2, zeroOID, "refs/heads/topic")
	wantCalls(t, "packed and loose delete", h.calls(t), []call{
		{State: "prepared", Lines: []string{packed, "# topic " + c2}},
		{State: "prepared", Lines: []string{l, "# topic " + c2}},
		{State: "committed", Lines: []string{packed, "# topic " + c2}},
		{State: "committed", Lines: []string{l, "# topic "}},
	})
}

// The commit step, "$old is the cache's current value, not the value the
// caller passed": an update or delete with no old value (forced) sends an
// all-zero old value, even when the ref exists. Updating the branch HEAD
// names also sends a line for HEAD itself, which the handler drops (step 3).
func TestForcedUpdatePassesZeroOld(t *testing.T) {
	t.Parallel()
	requirePinnedGit(t)
	bare := newBare(t)
	c1 := commit(t, bare, "", map[string]string{"a.txt": "1\n"}, "one")
	c2 := commit(t, bare, c1, map[string]string{"a.txt": "2\n"}, "two")
	git(t, bare, "update-ref", "refs/heads/main", c1)
	git(t, bare, "update-ref", "refs/heads/topic", c1)

	h := newHook(t, "")
	git(t, bare, h.args("update-ref", "refs/heads/topic", c2)...)
	wantCalls(t, "forced update", h.calls(t), pair(line(zeroOID, c2, "refs/heads/topic")))

	h.reset(t)
	git(t, bare, h.args("update-ref", "refs/heads/topic", c1, c2)...)
	wantCalls(t, "update with old value", h.calls(t), pair(line(c2, c1, "refs/heads/topic")))

	h.reset(t)
	git(t, bare, h.args("update-ref", "refs/heads/main", c2)...)
	wantCalls(t, "forced update of HEAD's branch", h.calls(t), pair(
		line(zeroOID, c2, "refs/heads/main"),
		line(zeroOID, c2, "HEAD"),
	))

	// A forced delete of a loose ref also sends zeros for old, after an
	// "aborted" call for the packed-refs side transaction it did not need.
	h.reset(t)
	git(t, bare, h.args("update-ref", "-d", "refs/heads/topic")...)
	z := line(zeroOID, zeroOID, "refs/heads/topic")
	wantCalls(t, "forced loose delete", h.calls(t), append(
		[]call{{State: "aborted", Lines: []string{z}}}, pair(z)...))
}

// The repo cache, sync step 5: symbolic-ref runs no hook in git 2.39, so
// HEAD is set by sync and is never a ref row.
func TestSymbolicRefRunsNoHook(t *testing.T) {
	t.Parallel()
	requirePinnedGit(t)
	bare := newBare(t)
	c := commit(t, bare, "", map[string]string{"a.txt": "a\n"}, "one")
	git(t, bare, "update-ref", "refs/heads/other", c)

	h := newHook(t, "")
	git(t, bare, h.args("symbolic-ref", "HEAD", "refs/heads/other")...)
	wantCalls(t, "symbolic-ref", h.calls(t), nil)
	if got := git(t, bare, "symbolic-ref", "HEAD"); got != "refs/heads/other" {
		t.Fatalf("HEAD = %q, want refs/heads/other", got)
	}
}

// The commit step, "A refusal kills the git command": a prepared hook that
// exits non-zero makes update-ref die with exit 128 and "ref updates
// aborted by hook", git then runs the hook once more as "aborted", and the
// ref does not move.
func TestRefusingPreparedHookAbortsTheCommand(t *testing.T) {
	t.Parallel()
	requirePinnedGit(t)
	bare := newBare(t)
	c1 := commit(t, bare, "", map[string]string{"a.txt": "1\n"}, "one")
	c2 := commit(t, bare, c1, map[string]string{"a.txt": "2\n"}, "two")
	git(t, bare, "update-ref", "refs/heads/topic", c1)

	h := newHook(t, `[ "$state" = prepared ] && exit 1; exit 0`)
	res := run(t, bare, "", nil, h.args("update-ref", "refs/heads/topic", c2, c1)...)
	if res.Code != 128 || res.Stderr != "fatal: ref updates aborted by hook\n" {
		t.Fatalf("refused update-ref: exit %d, stderr %q", res.Code, res.Stderr)
	}
	l := line(c1, c2, "refs/heads/topic")
	wantCalls(t, "refused update", h.calls(t), []call{
		{State: "prepared", Lines: []string{l}},
		{State: "aborted", Lines: []string{l}},
	})
	if got := git(t, bare, "rev-parse", "refs/heads/topic"); got != c1 {
		t.Fatalf("refs/heads/topic moved to %s after a refusal", got)
	}

	// A create is refused the same way and leaves no ref.
	res = run(t, bare, "", nil, h.args("update-ref", "refs/heads/new", c2)...)
	if res.Code != 128 || !strings.Contains(res.Stderr, "ref updates aborted by hook") {
		t.Fatalf("refused create: exit %d, stderr %q", res.Code, res.Stderr)
	}
	if refExists(t, bare, "refs/heads/new") {
		t.Fatal("refs/heads/new created despite the refusal")
	}
}

// The repo cache, sync step 4: one update-ref --stdin transaction cannot
// delete refs/heads/a and create refs/heads/a/b, so sync applies deletes
// and creates as two transactions.
func TestOneTransactionCannotDeleteAndCreateNested(t *testing.T) {
	t.Parallel()
	requirePinnedGit(t)
	bare := newBare(t)
	c := commit(t, bare, "", map[string]string{"a.txt": "a\n"}, "one")
	git(t, bare, "update-ref", "refs/heads/a", c)

	res := run(t, bare, "delete refs/heads/a\ncreate refs/heads/a/b "+c+"\n", nil, "update-ref", "--stdin")
	want := "fatal: cannot lock ref 'refs/heads/a/b': 'refs/heads/a' exists; cannot create 'refs/heads/a/b'\n"
	if res.Code != 128 || res.Stderr != want {
		t.Fatalf("one transaction: exit %d, stderr %q", res.Code, res.Stderr)
	}
	if !refExists(t, bare, "refs/heads/a") || refExists(t, bare, "refs/heads/a/b") {
		t.Fatal("the failed transaction changed refs")
	}

	gitWith(t, bare, "delete refs/heads/a\n", nil, "update-ref", "--stdin")
	gitWith(t, bare, "create refs/heads/a/b "+c+"\n", nil, "update-ref", "--stdin")
	if refExists(t, bare, "refs/heads/a") || !refExists(t, bare, "refs/heads/a/b") {
		t.Fatal("two transactions did not swap refs/heads/a for refs/heads/a/b")
	}
}
