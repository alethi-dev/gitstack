package repocache

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// The commit step end to end: update-ref in the cache, with the hook on,
// stores the objects in the bucket and the ref row in Postgres, and the
// cache's version follows Postgres's on git's committed callback.
func TestUpdateRefGoesThroughTheCommitStep(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)

	c1 := commitIn(t, w.Dir(), "", map[string]string{"a.txt": "a\n", "d/b.txt": "b\n"}, "one")
	s.must(t, w, "", "update-ref", "refs/heads/main", c1, zeroOID)
	refs, v := e.truth(t, repo)
	if refs["refs/heads/main"] != c1 || v != 1 {
		t.Fatalf("truth after the first write: %v at %d", refs, v)
	}
	if st := diskStateOf(t, w.Dir()); st != (cacheState{Version: 1}) {
		t.Fatalf("cache state %+v, want version 1, clean", st)
	}

	// The second write uploads only what the first did not.
	c2 := commitIn(t, w.Dir(), c1, map[string]string{"a.txt": "a2\n"}, "two")
	s.must(t, w, "", "update-ref", "refs/heads/main", c2, c1)
	s.must(t, w, "", "update-ref", "refs/heads/topic", c1) // already stored: no upload
	ctx := context.Background()
	sn, err := e.refs.Snapshot(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	packs, _ := sn.LivePacks(ctx)
	sn.Close(ctx)
	if len(packs) != 2 || packs[0].Objects != 5 || packs[1].Objects != 3 {
		t.Fatalf("packs %+v, want 5 objects then 3 (commit, tree, blob)", packs)
	}
	if st := diskStateOf(t, w.Dir()); st != (cacheState{Version: 3}) {
		t.Fatalf("cache state %+v, want version 3, clean", st)
	}
	if rep := e.wantIntact(t, repo); rep.Refs != 2 || rep.Packs != 2 || rep.Version != 3 {
		t.Fatalf("integrity report %+v", rep)
	}
}

const zeroOID = "0000000000000000000000000000000000000000"

// Rule 6: a ref change from a git command that carries no lease token, or
// the token of an operation that has ended, is refused, never let through.
func TestTheHookFailsClosed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "a"}, "one")

	r := s.run(t, nil, w.Dir(), "", "update-ref", "refs/heads/main", c1)
	if r.code != 128 || !strings.Contains(r.err, "no write lease") {
		t.Fatalf("no token: exit %d %q", r.code, r.err)
	}
	dir := w.Dir()
	end(t, w)
	r = s.run(t, w, dir, "", "update-ref", "refs/heads/main", c1)
	if r.code != 128 || !strings.Contains(r.err, "no write lease") {
		t.Fatalf("ended operation's token: exit %d %q", r.code, r.err)
	}
	if got := cacheRefsOf(t, dir); len(got) != 0 {
		t.Fatalf("refused writes moved cache refs: %v", got)
	}
	if refs, v := e.truth(t, repo); len(refs) != 0 || v != 0 {
		t.Fatalf("refused writes reached Postgres: %v at %d", refs, v)
	}
}

// Step 3: names outside refs/ and the per-worktree refs are not stored,
// and a transaction left with nothing is accepted as is.
func TestUnstoredNamesAreDropped(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "a"}, "one")
	for _, ref := range []string{"ORIG_HEAD", "REBASE_HEAD", "refs/worktree/x", "refs/rewritten/onto", "refs/bisect/bad"} {
		s.must(t, w, "", "update-ref", ref, c1)
	}
	if refs, v := e.truth(t, repo); len(refs) != 0 || v != 0 {
		t.Fatalf("unstored names reached Postgres: %v at %d", refs, v)
	}
	// Moving HEAD's branch sends a HEAD line too; only the branch is a row.
	s.must(t, w, "", "update-ref", "refs/heads/main", c1)
	if refs, _ := e.truth(t, repo); len(refs) != 1 || refs["refs/heads/main"] != c1 {
		t.Fatalf("truth %v", refs)
	}
}

// Step 4: one git command may delete at most the cap's distinct refs
// (DefaultDeleteCap, 50), counted across all its transactions (gc and
// pack-refs send one per ref), unless the operation declared a bulk
// delete. An operation that deletes refs over many commands is not capped
// as a whole. The test sets a cap of 5: each command is a hook call, and
// the counting does not depend on the number.
func TestDeleteCapCountsPerGitCommand(t *testing.T) {
	t.Parallel()
	const deleteCap = 5
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{cs: []CommitStepOption{WithDeleteCap(deleteCap)}})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "a"}, "one")
	// Three runs of one past the cap and 7 more: the bulk delete leaves
	// those and the one the first run's refusal kept.
	const total = 3*(deleteCap+1) + 7
	var create strings.Builder
	for i := range total {
		fmt.Fprintf(&create, "create refs/heads/b%03d %s\n", i, c1)
	}
	s.must(t, w, create.String(), "update-ref", "--stdin")
	left := total

	// One past the cap of single-ref transactions from one process: the
	// last is refused.
	var oneProcess strings.Builder
	for i := range deleteCap + 1 {
		fmt.Fprintf(&oneProcess, "start\ndelete refs/heads/b%03d\ncommit\n", i)
	}
	s.refused(t, w, ReasonTooManyDeletes, oneProcess.String(), "update-ref", "--stdin")
	left -= deleteCap
	if refs, _ := e.truth(t, repo); len(refs) != left {
		t.Fatalf("%d refs left after one process deleted %d, want %d", len(refs), deleteCap, left)
	}

	// One past the cap of deletes spread across separate commands, in the
	// same operation.
	for i := deleteCap + 1; i < 2*(deleteCap+1); i++ {
		s.must(t, w, "", "update-ref", "-d", fmt.Sprintf("refs/heads/b%03d", i))
	}
	left -= deleteCap + 1
	if refs, _ := e.truth(t, repo); len(refs) != left {
		t.Fatalf("%d refs left after %d separate deletes, want %d", len(refs), deleteCap+1, left)
	}

	// One transaction of one past the cap is refused.
	var batch strings.Builder
	for i := 2 * (deleteCap + 1); i < 3*(deleteCap+1); i++ {
		fmt.Fprintf(&batch, "delete refs/heads/b%03d\n", i)
	}
	s.refused(t, w, ReasonTooManyDeletes, batch.String(), "update-ref", "--stdin")
	end(t, w)

	// A declared bulk delete is not capped.
	bulk := s.begin(t, repo, WriteOptions{BulkDelete: true})
	defer end(t, bulk)
	s.must(t, bulk, batch.String(), "update-ref", "--stdin")
	if refs, _ := e.truth(t, repo); len(refs) != 8 {
		t.Fatalf("%d refs left after the bulk delete, want 8", len(refs))
	}
}

// A commit step made without WithDeleteCap caps a command at
// DefaultDeleteCap deletes: one transaction of one more is refused, and
// one of exactly that many lands.
func TestDeleteCapDefault(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "a"}, "one")
	var create, over, upTo strings.Builder
	for i := range DefaultDeleteCap + 1 {
		fmt.Fprintf(&create, "create refs/heads/b%03d %s\n", i, c1)
		fmt.Fprintf(&over, "delete refs/heads/b%03d\n", i)
		if i < DefaultDeleteCap {
			fmt.Fprintf(&upTo, "delete refs/heads/b%03d\n", i)
		}
	}
	s.must(t, w, create.String(), "update-ref", "--stdin")
	s.refused(t, w, ReasonTooManyDeletes, over.String(), "update-ref", "--stdin")
	s.must(t, w, upTo.String(), "update-ref", "--stdin")
	if refs, _ := e.truth(t, repo); len(refs) != 1 {
		t.Fatalf("%d refs left after deleting %d of %d, want 1", len(refs), DefaultDeleteCap, DefaultDeleteCap+1)
	}
}

// Rule 7: housekeeping under a lease never reaches the commit step, so no
// ref row changes, even though gc and pack-refs would send a delete for
// every loose ref through the hook (internal/gitbehavior
// TestGCSendsPackedRefsThenADeletePerLooseRef). The contrast case runs the
// same gc with the hook forced on, outside gitcmd: the truth loses the
// refs, and the commit step at least refuses to call the cache current.
func TestHousekeepingChangesNoRow(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "1"}, "one")
	s.must(t, w, "create refs/heads/main "+c1+"\ncreate refs/heads/topic "+c1+"\ncreate refs/gitstack/reviews/R1/meta "+c1+"\n", "update-ref", "--stdin")
	before, v := e.truth(t, repo)
	calls := s.calls.Load()
	for _, args := range [][]string{{"pack-refs", "--all"}, {"gc", "--quiet"}, {"repack", "-adq"}, {"maintenance", "run", "--task=pack-refs"}} {
		s.must(t, w, "", args...)
	}
	after, v2 := e.truth(t, repo)
	if v2 != v || !maps.Equal(after, before) {
		t.Fatalf("housekeeping changed the truth: %v at %d -> %v at %d", before, v, after, v2)
	}
	if n := s.calls.Load() - calls; n != 0 {
		t.Fatalf("housekeeping made %d hook calls", n)
	}
	if st := diskStateOf(t, w.Dir()); st != (cacheState{Version: v}) {
		t.Fatalf("cache state %+v", st)
	}
	e.wantMatch(t, repo, w.Dir())

	// The contrast: loose refs again, then gc with the hook forced on.
	s.must(t, w, "update refs/heads/main "+c1+"\nupdate refs/heads/topic "+c1+"\n", "update-ref", "--stdin")
	s.must(t, w, "", "update-ref", "refs/heads/loose", c1)
	cmd := exec.Command("git", "-c", "core.hooksPath="+s.hooks, "-c", "gc.auto=0", "--git-dir", w.Dir(), "pack-refs", "--all")
	cmd.Env = append(gitcmd.BaseEnv(), gitcmd.LeaseTokenEnv+"="+w.Token())
	if r := finish(t, cmd, ""); r.code != 0 {
		t.Fatalf("pack-refs with the hook: %d %s", r.code, r.err)
	}
	if refs, _ := e.truth(t, repo); refs["refs/heads/loose"] != "" {
		t.Skip("this git does not send pack-refs' loose deletes through the hook")
	}
	if _, ok := cacheRefsOf(t, w.Dir())["refs/heads/loose"]; !ok {
		t.Fatal("pack-refs dropped a ref from the cache")
	}
	if st := diskStateOf(t, w.Dir()); !st.Dirty {
		t.Fatalf("the truth lost refs the cache kept, and the cache claims to be current: %+v", st)
	}
	// The lost delete is logged with the value to restore, recorded, and
	// fails the integrity check; nothing patches the truth back.
	if log := s.log.String(); !strings.Contains(log, "level=ERROR") || !strings.Contains(log, "ref=refs/heads/loose") || !strings.Contains(log, "old="+c1) {
		t.Fatalf("no error log naming the ref and its old value:\n%s", log)
	}
	anomalies, err := e.refs.Anomalies(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, a := range anomalies {
		found = found || (a.Name == "refs/heads/loose" && a.Old == c1 && a.Kind == refstore.AnomalyDeleteNotApplied)
	}
	if !found {
		t.Fatalf("anomalies %+v, want refs/heads/loose at %s", anomalies, c1)
	}
	_, err = CheckIntegrity(context.Background(), e.refs, e.objs, repo, t.TempDir())
	if !errors.Is(err, ErrIntegrity) || !strings.Contains(err.Error(), "refs/heads/loose") {
		t.Fatalf("integrity with an open anomaly: %v", err)
	}
	if refs, _ := e.truth(t, repo); refs["refs/heads/loose"] != "" {
		t.Fatal("the truth was patched from the cache")
	}
}

// A forced update sends zeros as the old value; the commit step takes
// $old from the cache instead, so the compare-and-swap still holds.
func TestForcedUpdateComparesWithTheCache(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "1"}, "one")
	c2 := commitIn(t, w.Dir(), c1, map[string]string{"a": "2"}, "two")
	s.must(t, w, "", "update-ref", "refs/heads/topic", c1)
	s.must(t, w, "", "update-ref", "refs/heads/topic", c2) // forced: old is all zeros
	s.must(t, w, "", "update-ref", "-d", "refs/heads/topic")
	refs, v := e.truth(t, repo)
	if len(refs) != 0 || v != 3 {
		t.Fatalf("truth %v at %d", refs, v)
	}
}

// git 2.39 sends a packed ref's delete through the hook twice, both
// prepared before either commits. The second is already done: one version.
func TestPackedRefDeleteIsOneVersion(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "1"}, "one")
	s.must(t, w, "", "update-ref", "refs/heads/main", c1)
	s.must(t, w, "", "update-ref", "refs/heads/topic", c1)
	plain(t, w.Dir(), "", "pack-refs", "--all") // hooks off, as rule 7 requires
	s.must(t, w, "", "update-ref", "-d", "refs/heads/topic", c1)
	refs, v := e.truth(t, repo)
	if len(refs) != 1 || v != 3 {
		t.Fatalf("truth %v at %d, want main alone at 3", refs, v)
	}
	if st := diskStateOf(t, w.Dir()); st != (cacheState{Version: 3}) {
		t.Fatalf("cache state %+v, want version 3, clean", st)
	}
}

// git 2.39 deletes a ref that is both packed and loose (a cold fill packs
// every ref; a later write leaves a loose one on top) in two transactions,
// both prepared before either commits, and commits the packed side first:
// at that callback the loose file still holds the old value, and only the
// second removes it (internal/gitbehavior pins the order and the files).
// The delete lands as one clean version, with no anomaly. The hook calls
// are made by hand in git 2.39's order, so the test holds on any git.
func TestPackedAndLooseRefDeleteLandsClean(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "1"}, "one")
	c2 := commitIn(t, w.Dir(), c1, map[string]string{"a": "2"}, "two")
	s.must(t, w, "", "update-ref", "refs/heads/main", c1)
	s.must(t, w, "", "update-ref", "refs/heads/topic", c1)
	plain(t, w.Dir(), "", "pack-refs", "--all") // hooks off, as rule 7 requires
	s.must(t, w, "", "update-ref", "refs/heads/topic", c2, c1)
	if _, v := e.truth(t, repo); v != 3 {
		t.Fatalf("truth at %d before the delete, want 3", v)
	}

	ctx := context.Background()
	call := func(state, lines string) {
		t.Helper()
		if err := s.cs.Handle(ctx, HookRequest{Token: w.Token(), State: state, GitDir: w.Dir(), Command: "git-1", Lines: lines}); err != nil {
			t.Fatalf("%s %q: %v", state, lines, err)
		}
	}
	zero := strings.Repeat("0", 40)
	packedSide := zero + " " + zero + " refs/heads/topic\n"
	looseSide := c2 + " " + zero + " refs/heads/topic\n"
	call(StatePrepared, packedSide)
	call(StatePrepared, looseSide)
	// git finishes the packed side: packed-refs loses topic, the loose
	// file stays until the loose side commits.
	packedFile := filepath.Join(w.Dir(), "packed-refs")
	raw, err := os.ReadFile(packedFile)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, l := range strings.SplitAfter(string(raw), "\n") {
		if !strings.HasSuffix(l, " refs/heads/topic\n") {
			kept = append(kept, l)
		}
	}
	if err := os.WriteFile(packedFile, []byte(strings.Join(kept, "")), 0o644); err != nil {
		t.Fatal(err)
	}
	call(StateCommitted, packedSide)
	if err := os.Remove(filepath.Join(w.Dir(), "refs", "heads", "topic")); err != nil {
		t.Fatal(err)
	}
	call(StateCommitted, looseSide)

	refs, v := e.truth(t, repo)
	if len(refs) != 1 || refs["refs/heads/main"] != c1 || v != 4 {
		t.Fatalf("truth %v at %d, want main alone at 4", refs, v)
	}
	anomalies, err := e.refs.Anomalies(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(anomalies) != 0 {
		t.Fatalf("anomalies %+v, want none: git deleted the ref", anomalies)
	}
	if st := diskStateOf(t, w.Dir()); st != (cacheState{Version: 4}) {
		t.Fatalf("cache state %+v, want version 4, clean", st)
	}
}

// Step 5: an object the new ref reaches but the cache lacks fails rev-list,
// and the write is refused before anything is uploaded.
func TestMissingObjectIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a.txt": "lost\n"}, "one")
	blob := plain(t, w.Dir(), "", "rev-parse", c1+":a.txt")
	if err := os.Remove(filepath.Join(w.Dir(), "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	s.refused(t, w, ReasonObjectMissing, "", "update-ref", "refs/heads/main", c1)
	if got := e.bucketPacks(t, repo); len(got) != 0 {
		t.Fatalf("refused write uploaded %v", got)
	}
}

// A push: receive-pack's transactions write pending-push rows, one per ref
// transaction (so one per ref without --atomic), and the operation
// finishes them.
func TestReceivePackWritesPendingPushes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)

	src := filepath.Join(t.TempDir(), "src.git")
	plain(t, "", "", "init", "--quiet", "--bare", src)
	c1 := commitIn(t, src, "", map[string]string{"a": "1"}, "one")
	c2 := commitIn(t, src, c1, map[string]string{"b": "2"}, "two")
	plain(t, src, "", "update-ref", "refs/heads/main", c2)
	plain(t, src, "", "update-ref", "refs/heads/other", c1)

	push := func(args ...string) result {
		// Rule 7 for receive-pack: no automatic gc in the hooked process.
		rp := "git -c core.hooksPath=" + s.hooks + " -c receive.autogc=false -c gc.auto=0 receive-pack"
		cmd := exec.Command("git", append([]string{"push", "--porcelain", "--receive-pack=" + rp, w.Dir()}, args...)...)
		cmd.Dir = src
		cmd.Env = append(gitcmd.BaseEnv(), gitcmd.LeaseTokenEnv+"="+w.Token(), ReceivePackEnv+"=1",
			"GITSTACK_PUSHER_ULID=01HZY3K7Q8W9X0V1T2S3R4P5N6", "GITSTACK_PUSH_TOKEN=push-1", "GITSTACK_TRACEPARENT=not-kept")
		return finish(t, cmd, "")
	}
	if r := push("refs/heads/main", "refs/heads/other"); r.code != 0 {
		t.Fatalf("push: %d\n%s", r.code, r.err)
	}
	// git before 2.51 (production's 2.39) runs a plain push as one
	// transaction per ref; later git batches it into one.
	plainRows := 1
	if gitPushesRefByRef(t) {
		plainRows = 2
	}
	if got := len(w.PendingPushes()); got != plainRows {
		t.Fatalf("%d pending pushes after a plain two-ref push, want %d", got, plainRows)
	}
	ctx := context.Background()
	rows, err := e.refs.PendingPushes(ctx, repo, -time.Hour)
	if err != nil || len(rows) != plainRows {
		t.Fatalf("pending rows %v %v", rows, err)
	}
	// Each row keeps the push's environment post-receive reads, and only
	// that.
	for _, row := range rows {
		if want := map[string]string{"GITSTACK_PUSHER_ULID": "01HZY3K7Q8W9X0V1T2S3R4P5N6", "GITSTACK_PUSH_TOKEN": "push-1"}; !maps.Equal(row.Env, want) {
			t.Fatalf("pending row env %v, want %v", row.Env, want)
		}
	}
	if err := w.FinishPushes(ctx); err != nil {
		t.Fatal(err)
	}
	c3 := commitIn(t, src, c2, map[string]string{"c": "3"}, "three")
	plain(t, src, "", "update-ref", "refs/heads/main", c3)
	plain(t, src, "", "update-ref", "refs/heads/other", c3)
	if r := push("--atomic", "refs/heads/main", "refs/heads/other"); r.code != 0 {
		t.Fatalf("atomic push: %d\n%s", r.code, r.err)
	}
	if got := len(w.PendingPushes()); got != 1 {
		t.Fatalf("%d pending pushes after an atomic push, want 1", got)
	}
	// Post-receive's own update-ref calls are no receive-pack: no row.
	s.must(t, w, "", "update-ref", "refs/gitstack/pushes/1", c3)
	if got := len(w.PendingPushes()); got != 1 {
		t.Fatalf("an update-ref wrote a pending push")
	}
	e.wantMatch(t, repo, w.Dir())
	e.wantIntact(t, repo)
}

// Fault injection: the server dies between the upload and the Postgres
// transaction. The write did not happen: the refs are the old ones, the
// uploaded file is an orphan no row lists, and a retry uploads under a
// fresh name.
func TestCrashBetweenUploadAndTransaction(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	crash := true
	s := e.server(t, "a", serverOpts{cs: []CommitStepOption{WithCrashPoints(func(p CrashPoint) error {
		if crash && p == CrashAfterUpload {
			return errors.New("server killed after the upload")
		}
		return nil
	})}})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "1"}, "one")
	s.refused(t, w, ReasonStore, "", "update-ref", "refs/heads/main", c1)
	if refs, v := e.truth(t, repo); len(refs) != 0 || v != 0 {
		t.Fatalf("truth moved: %v at %d", refs, v)
	}
	if got := cacheRefsOf(t, w.Dir()); len(got) != 0 {
		t.Fatalf("cache moved: %v", got)
	}
	orphans := e.bucketPacks(t, repo)
	if len(orphans) != 1 || len(e.rowPacks(t, repo)) != 0 {
		t.Fatalf("bucket %v, rows %v: want one orphan upload", orphans, e.rowPacks(t, repo))
	}

	crash = false
	s.must(t, w, "", "update-ref", "refs/heads/main", c1)
	rows := e.rowPacks(t, repo)
	if len(rows) != 1 || rows[0] == orphans[0] || len(e.bucketPacks(t, repo)) != 2 {
		t.Fatalf("retry: rows %v, bucket %v; want a second, fresh name", rows, e.bucketPacks(t, repo))
	}
	e.wantIntact(t, repo)
}

// Fault injection: the server dies between the Postgres commit and git's
// local update. The truth moved and the cache did not. The server is gone,
// so no aborted callback reaches it: only the dirty mark the commit step
// wrote to disk before answering tells the next server on this folder to
// reread every ref.
func TestCrashBetweenTransactionAndGit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var s *server
	s = e.server(t, "a", serverOpts{cs: []CommitStepOption{WithCrashPoints(func(p CrashPoint) error {
		if p == CrashAfterCommit {
			s.dead.Store(true)
			return errors.New("server killed after the commit")
		}
		return nil
	})}})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	t.Cleanup(func() { w.End(context.Background()) })
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "1"}, "one")
	if r := s.run(t, w, w.Dir(), "", "update-ref", "refs/heads/main", c1); !hookRefused(r) {
		t.Fatalf("update-ref through a dying server: exit %d %s", r.code, r.err)
	}
	if refs, v := e.truth(t, repo); refs["refs/heads/main"] != c1 || v != 1 {
		t.Fatalf("truth %v at %d, want main at c1, version 1", refs, v)
	}
	dir := w.Dir()
	if got := cacheRefsOf(t, dir); len(got) != 0 {
		t.Fatalf("cache moved: %v", got)
	}
	if st := diskStateOf(t, dir); st != (cacheState{Version: 0, Dirty: true}) {
		t.Fatalf("cache state on disk %+v, want version 0, dirty", st)
	}

	// A new server process on the same cache folder.
	next := e.server(t, "a2", serverOpts{root: filepath.Dir(dir)})
	res, err := next.m.Sync(context.Background(), repo)
	if err != nil || !res.Full {
		t.Fatalf("sync: %+v %v, want a full sync", res, err)
	}
	e.wantMatch(t, repo, dir)
	if st := diskStateOf(t, dir); st != (cacheState{Version: 1}) {
		t.Fatalf("cache state %+v after the sync", st)
	}
	e.wantIntact(t, repo)
}

// A moved ref under a live lease is retryable: Explain resyncs the cache,
// which the operation's own writes never do, so the retry starts from the
// truth instead of failing the same way forever. Here the first write's
// reply was lost after Postgres committed it.
func TestRefMovedRetryAfterResync(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	crash := true
	s := e.server(t, "a", serverOpts{cs: []CommitStepOption{WithCrashPoints(func(p CrashPoint) error {
		if crash && p == CrashAfterCommit {
			crash = false
			return errors.New("reply lost")
		}
		return nil
	})}})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "1"}, "one")
	c2 := commitIn(t, w.Dir(), c1, map[string]string{"a": "2"}, "two")
	ctx := context.Background()
	if r := s.run(t, w, w.Dir(), "", "update-ref", "refs/heads/main", c1); !hookRefused(r) {
		t.Fatalf("first write: %d %s", r.code, r.err)
	}
	if err := w.Explain(ctx, errors.New("exit 128")); err == nil {
		t.Fatal("no refusal explained")
	}

	attempts := 0
	for {
		attempts++
		old := cacheRefsOf(t, w.Dir())["refs/heads/main"]
		if old == "" {
			old = zeroOID
		}
		r := s.run(t, w, w.Dir(), "", "update-ref", "refs/heads/main", c2, old)
		if r.code == 0 {
			break
		}
		err := w.Explain(ctx, errors.New(r.err))
		if !errors.Is(err, ErrRetry) || attempts > 3 {
			t.Fatalf("attempt %d: %v", attempts, err)
		}
	}
	if attempts != 1 {
		t.Logf("landed on attempt %d", attempts)
	}
	if refs, _ := e.truth(t, repo); refs["refs/heads/main"] != c2 {
		t.Fatalf("main = %s, want c2", refs["refs/heads/main"])
	}
	e.wantMatch(t, repo, w.Dir())
}

// A cache behind the truth under a live lease means the cache and the
// truth disagree about what is stored; it is refused as ErrInconsistent,
// not as a retryable moved ref. The upload's rev-list excludes the
// cache's own refs, so it shows when the new objects reach into what the
// cache lacks: here a commit on top of the truth's ghost.
func TestCacheBehindUnderALiveLeaseIsNotRetryable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	ghost := strings.Repeat("ab", 20)
	if _, err := e.refs.Commit(context.Background(), refstore.CommitRequest{Lease: w.Lease(),
		Updates: []refstore.Update{{Name: "refs/heads/ghost", New: ghost}}}); err != nil {
		t.Fatal(err)
	}
	tree := plain(t, w.Dir(), "", "hash-object", "-t", "tree", "-w", "--stdin")
	c1 := plain(t, w.Dir(), "tree "+tree+"\nparent "+ghost+"\nauthor a <a@x> 0 +0000\ncommitter a <a@x> 0 +0000\n\none\n",
		"hash-object", "-t", "commit", "-w", "--stdin")
	r := s.run(t, w, w.Dir(), "", "update-ref", "refs/heads/main", c1)
	if !hookRefused(r) {
		t.Fatalf("write: %d %s", r.code, r.err)
	}
	err := w.Refusal()
	var ref *Refusal
	if !errors.As(err, &ref) || ref.Reason != ReasonCacheBehind || !errors.Is(err, ErrInconsistent) ||
		errors.Is(err, ErrRetry) || errors.Is(err, refstore.ErrRefMoved) {
		t.Fatalf("refusal %v, want cache behind, ErrInconsistent, not retryable", err)
	}
}

// The upload leaves out what the cache's stored refs reach, and only
// that: a commit only refs/bisect/ holds (a ref the truth does not store)
// goes up with the branch built on it, so the truth stays whole, while
// what main already reached is not sent again.
func TestUploadExcludesOnlyStoredRefs(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	a := commitIn(t, w.Dir(), "", map[string]string{"a": "1"}, "a")
	s.must(t, w, "", "update-ref", "refs/heads/main", a)
	b := commitIn(t, w.Dir(), a, map[string]string{"b": "2"}, "b")
	s.must(t, w, "", "update-ref", "refs/bisect/b", b)
	c := commitIn(t, w.Dir(), b, map[string]string{"c": "3"}, "c")
	s.must(t, w, "", "update-ref", "refs/heads/main", c, a)
	e.wantIntact(t, repo)
	sn, err := e.refs.Snapshot(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	packs, err := sn.LivePacks(context.Background())
	sn.Close(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	objects := 0
	for _, p := range packs {
		objects += p.Objects
	}
	// a's commit, tree and blob, then b's and c's: nine, none twice.
	if len(packs) != 2 || objects != 9 {
		t.Fatalf("%d packs of %d objects, want 2 of 9: %+v", len(packs), objects, packs)
	}
}

// The upload excludes only branches, tags and the moved refs' old values,
// not the review pins: a branch built on a commit only a pin reaches
// sends that commit again, and the truth stays whole, while what main
// reaches is still left out.
func TestUploadDoesNotExcludeReviewPins(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	a := commitIn(t, w.Dir(), "", map[string]string{"a": "1"}, "a")
	s.must(t, w, "", "update-ref", "refs/heads/main", a)
	b := commitIn(t, w.Dir(), a, map[string]string{"b": "2"}, "b")
	s.must(t, w, "", "update-ref", "refs/gitstack/reviews/R1/patchsets/1", b)
	c := commitIn(t, w.Dir(), b, map[string]string{"c": "3"}, "c")
	s.must(t, w, "", "update-ref", "refs/heads/topic", c)
	e.wantIntact(t, repo)
	sn, err := e.refs.Snapshot(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	packs, err := sn.LivePacks(context.Background())
	sn.Close(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	objects := 0
	for _, p := range packs {
		objects += p.Objects
	}
	// a's three objects, b's three, then b's and c's: b's go up twice,
	// a's once.
	if len(packs) != 3 || objects != 12 {
		t.Fatalf("%d packs of %d objects, want 3 of 12: %+v", len(packs), objects, packs)
	}
}

// Fault injection: a failed upload refuses the write and records nothing.
func TestFailedUploadIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "1"}, "one")
	e.objs.FailPuts(1)
	s.refused(t, w, ReasonUpload, "", "update-ref", "refs/heads/main", c1)
	if refs, _ := e.truth(t, repo); len(refs) != 0 {
		t.Fatalf("truth moved: %v", refs)
	}
	s.must(t, w, "", "update-ref", "refs/heads/main", c1)
	e.wantIntact(t, repo)
}

// Fault injection: the lease is lost in the middle of an operation. A
// server that paused past its lease's expiry, while another server took
// the lease and wrote, is refused by the fencing check, and its write
// never lands.
func TestLeaseLostMidOperation(t *testing.T) {
	// Not parallel: the lease TTL is short, and parallel tests run only
	// after the serial ones, so this one runs on an idle machine.
	e := newEnv(t)
	// a never renews: it is paused.
	a := e.server(t, "a", serverOpts{ttl: 2 * time.Second, renew: time.Hour})
	b := e.server(t, "b", serverOpts{})
	repo := e.newRepo(t)
	wa := a.begin(t, repo)
	defer end(t, wa)
	c1 := commitIn(t, wa.Dir(), "", map[string]string{"a": "1"}, "one")
	a.must(t, wa, "create refs/heads/main "+c1+"\ncreate refs/heads/topic "+c1+"\n", "update-ref", "--stdin")

	// b takes the expired lease and deletes topic: no new objects, so a's
	// cache still has everything the truth stores.
	time.Sleep(2200 * time.Millisecond)
	wb := b.begin(t, repo)
	b.must(t, wb, "", "update-ref", "-d", "refs/heads/topic", c1)
	end(t, wb)

	// a's next write is refused: its lease expired.
	ca := commitIn(t, wa.Dir(), c1, map[string]string{"a": "late"}, "late a")
	if !errors.Is(wa.Err(), refstore.ErrLeaseLost) {
		t.Fatalf("a's lease error after expiry: %v", wa.Err())
	}
	r := a.run(t, wa, wa.Dir(), "", "update-ref", "refs/heads/main", ca, c1)
	if r.code != -1 || !strings.Contains(r.err, "lease lost") {
		t.Fatalf("git under an expired lease: %d %q", r.code, r.err)
	}

	// Once b has stored objects a's cache lacks, a is still refused for
	// its lost lease.
	wb = b.begin(t, repo)
	cb := commitIn(t, wb.Dir(), c1, map[string]string{"b": "b"}, "from b")
	b.must(t, wb, "", "update-ref", "refs/heads/main", cb, c1)
	end(t, wb)
	if r := a.run(t, wa, wa.Dir(), "", "update-ref", "refs/heads/main", ca, c1); r.code == 0 {
		t.Fatal("a wrote under a lost lease")
	}
	if refs, _ := e.truth(t, repo); refs["refs/heads/main"] != cb || len(refs) != 1 {
		t.Fatalf("truth %v, want main at b's commit alone", refs)
	}
	e.wantIntact(t, repo)
}

// A failed renewal marks the lease lost: the operation stops at its next
// git command, which never starts.
func TestFailedRenewalStopsTheNextCommand(t *testing.T) {
	// Not parallel: the lease TTL is short, and parallel tests run only
	// after the serial ones, so this one runs on an idle machine.
	e := newEnv(t)
	a := e.server(t, "a", serverOpts{ttl: 300 * time.Millisecond, renew: 200 * time.Millisecond})
	repo := e.newRepo(t)
	w := a.begin(t, repo)
	defer end(t, w)
	// Another server takes the lease as if a's had expired.
	ctx := context.Background()
	if err := e.refs.ReleaseLease(ctx, w.Lease()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.refs.AcquireLease(ctx, repo, "thief", time.Minute); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for w.Err() == nil && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !errors.Is(w.Err(), refstore.ErrLeaseLost) {
		t.Fatalf("lease error %v", w.Err())
	}
	r := a.run(t, w, w.Dir(), "", "update-ref", "refs/heads/main", zeroOID)
	if r.code != -1 || !strings.Contains(r.err, "lease lost") {
		t.Fatalf("git under a lost lease: %d %q", r.code, r.err)
	}
}

// Fault injection: two servers writing one repo. The lease serializes
// them; each starts from a synced cache, so every compare-and-swap holds,
// and the history is one line of every commit.
func TestTwoServersWritingOneRepo(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	servers := []*server{e.server(t, "a", serverOpts{}), e.server(t, "b", serverOpts{})}
	repo := e.newRepo(t)
	const rounds = 6
	errs := make(chan error, 2*rounds)
	done := make(chan struct{})
	for i, s := range servers {
		go func() {
			defer func() { done <- struct{}{} }()
			for r := range rounds {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				w, err := s.m.BeginWrite(ctx, repo, WriteOptions{})
				cancel()
				if err != nil {
					errs <- err
					return
				}
				old := cacheRefsOf(t, w.Dir())["refs/heads/main"]
				parent := old
				c := commitIn(t, w.Dir(), parent, map[string]string{fmt.Sprintf("s%d-%d", i, r): "x"}, "w")
				if old == "" {
					old = zeroOID
				}
				res := s.run(t, w, w.Dir(), "", "update-ref", "refs/heads/main", c, old)
				if res.code != 0 {
					errs <- fmt.Errorf("server %d round %d: %s (%v)", i, r, res.err, w.Refusal())
				}
				if err := w.End(context.Background()); err != nil {
					errs <- err
				}
			}
		}()
	}
	<-done
	<-done
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	refs, _ := e.truth(t, repo)
	for _, s := range servers {
		if _, err := s.m.Sync(context.Background(), repo); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(s.m.opts.Root, repo+".git")
		e.wantMatch(t, repo, dir)
		if n := plain(t, dir, "", "rev-list", "--count", refs["refs/heads/main"]); n != fmt.Sprint(2*rounds) {
			t.Fatalf("main has %s commits, want %d", n, 2*rounds)
		}
	}
	e.wantIntact(t, repo)
}

// Rule 4: a stale cache causes a refusal, never an overwrite. A row moved
// behind this cache's back (a writer the cache never saw) makes the
// compare-and-swap fail; the truth keeps its value.
func TestStaleCacheIsRefusedNotOverwritten(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "1"}, "one")
	c2 := commitIn(t, w.Dir(), c1, map[string]string{"a": "2"}, "two")
	c3 := commitIn(t, w.Dir(), c1, map[string]string{"a": "3"}, "three")
	s.must(t, w, "", "update-ref", "refs/heads/main", c1)
	// Push c2's objects as a side write would, then move the row directly.
	s.must(t, w, "", "update-ref", "refs/heads/side", c2)
	if _, err := e.refs.Commit(context.Background(), refstore.CommitRequest{Lease: w.Lease(),
		Updates: []refstore.Update{{Name: "refs/heads/main", Old: c1, New: c2}}}); err != nil {
		t.Fatal(err)
	}
	s.must(t, w, "", "update-ref", "-d", "refs/heads/side")
	r := s.run(t, w, w.Dir(), "", "update-ref", "refs/heads/main", c3)
	if r.code != 128 {
		t.Fatalf("stale write: exit %d", r.code)
	}
	err := w.Explain(context.Background(), errors.New(r.err))
	if !errors.Is(err, refstore.ErrRefMoved) || !errors.Is(err, ErrRefused) || !errors.Is(err, ErrRetry) {
		t.Fatalf("refusal %v, want a retryable ErrRefMoved", err)
	}
	if refs, _ := e.truth(t, repo); refs["refs/heads/main"] != c2 {
		t.Fatalf("main = %s, want the row's c2", refs["refs/heads/main"])
	}
	// Explain resynced: the retry compares against c2 and lands.
	if got := cacheRefsOf(t, w.Dir())["refs/heads/main"]; got != c2 {
		t.Fatalf("cache main after Explain = %s, want c2", got)
	}
	s.must(t, w, "", "update-ref", "refs/heads/main", c3, c2)
}

// Fault injection: a stale cache serving a fetch. Another server wrote;
// this server's cache is behind until a read syncs it, after which a
// fetch from it gets the new commit and every object it needs.
func TestStaleCacheSyncsBeforeServingAFetch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.server(t, "a", serverOpts{})
	b := e.server(t, "b", serverOpts{})
	repo := e.newRepo(t)
	w := a.begin(t, repo)
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "1"}, "one")
	a.must(t, w, "", "update-ref", "refs/heads/main", c1)
	end(t, w)

	h, err := b.m.Open(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	h.Close()
	w = a.begin(t, repo)
	c2 := commitIn(t, w.Dir(), c1, map[string]string{"a": "2"}, "two")
	a.must(t, w, "", "update-ref", "refs/heads/main", c2, c1)
	end(t, w)

	h, err = b.m.Open(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	clone := filepath.Join(t.TempDir(), "clone.git")
	plain(t, "", "", "clone", "--quiet", "--bare", h.Dir(), clone)
	if got := plain(t, clone, "", "rev-parse", "refs/heads/main"); got != c2 {
		t.Fatalf("fetched main %s, want %s", got, c2)
	}
	plain(t, clone, "", "fsck", "--connectivity-only", "--no-dangling")
}

// The contiguous-version rule on the committed callback: a gap, or an
// abort after Postgres committed, leaves the cache dirty.
func TestCommittedCallbackAdvancesOnlyContiguously(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	c := &cache{dir: dir, inflight: map[int64]bool{}}
	if err := c.writeState(diskState{Version: 4}); err != nil {
		t.Fatal(err)
	}
	if err := c.markInflight(5); err != nil {
		t.Fatal(err)
	}
	if st := diskStateOf(t, dir); st != (cacheState{Version: 4, Dirty: true}) {
		t.Fatalf("in flight: %+v", st)
	}
	if err := c.committed(5); err != nil {
		t.Fatal(err)
	}
	if st := diskStateOf(t, dir); st != (cacheState{Version: 5}) {
		t.Fatalf("contiguous: %+v", st)
	}
	c.markInflight(7)
	c.committed(7) // 6 never came
	if st := diskStateOf(t, dir); st != (cacheState{Version: 5, Dirty: true}) {
		t.Fatalf("gap: %+v", st)
	}

	c = &cache{dir: t.TempDir(), inflight: map[int64]bool{}}
	c.writeState(diskState{Version: 1})
	c.markInflight(2)
	c.aborted(2)
	if st := diskStateOf(t, c.dir); st != (cacheState{Version: 1, Dirty: true}) {
		t.Fatalf("aborted: %+v", st)
	}
	// Later contiguous commits do not clear a stale cache.
	c.markInflight(2)
	c.committed(2)
	if st := diskStateOf(t, c.dir); !st.Dirty {
		t.Fatalf("stale cache cleaned by a commit: %+v", st)
	}
}

// The upload carries its checksum, and the bucket holds both files under
// the design's layout.
func TestUploadLayout(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "1"}, "one")
	s.must(t, w, "", "update-ref", "refs/heads/main", c1)
	rows := e.rowPacks(t, repo)
	if len(rows) != 1 || !packFileRe.MatchString(rows[0]) {
		t.Fatalf("rows %v", rows)
	}
	var keys []string
	e.objs.List(context.Background(), "repos/"+repo+"/", func(o objstore.Object) error {
		keys = append(keys, o.Key)
		return nil
	})
	want := []string{PackKey(repo, rows[0], ".idx"), PackKey(repo, rows[0], ".pack")}
	if !slices.Equal(keys, want) {
		t.Fatalf("bucket %v, want %v", keys, want)
	}
}

// Rule 6 by default: under a write lease, a plain gitcmd update-ref with
// no hook options reaches the commit step. Only an explicit HooksOff
// skips it.
func TestLeasedGitReachesTheCommitStepByDefault(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "1"}, "one")
	ctx := w.Context(context.Background())
	if out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: w.Dir()}, "update-ref", "refs/heads/main", c1).CombinedOutput(); err != nil {
		t.Fatalf("update-ref: %v\n%s", err, out)
	}
	if refs, _ := e.truth(t, repo); refs["refs/heads/main"] != c1 {
		t.Fatalf("a default leased update-ref did not reach the truth: %v", refs)
	}
	calls := s.calls.Load()
	if out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: w.Dir(), Hooks: gitcmd.HooksOff}, "update-ref", "refs/heads/off", c1).CombinedOutput(); err != nil {
		t.Fatalf("update-ref: %v\n%s", err, out)
	}
	if s.calls.Load() != calls {
		t.Fatal("HooksOff ran the hook")
	}
}

// The hook names its repo, and the commit step refuses a transaction in
// any repo but the leased cache: a git command on a second repo under the
// same context never writes the leased repo's truth.
func TestCommitStepRefusesAnotherRepo(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	other := filepath.Join(t.TempDir(), "other.git")
	plain(t, "", "", "init", "--quiet", "--bare", other)
	c := commitIn(t, other, "", map[string]string{"x": "x"}, "elsewhere")
	r := s.run(t, w, other, "", "update-ref", "refs/heads/main", c)
	if !hookRefused(r) {
		t.Fatalf("update-ref in another repo: %d %s", r.code, r.err)
	}
	var ref *Refusal
	if err := w.Refusal(); !errors.As(err, &ref) || ref.Reason != ReasonWrongRepo {
		t.Fatalf("refusal %v, want %q", err, ReasonWrongRepo)
	}
	if refs, v := e.truth(t, repo); len(refs) != 0 || v != 0 {
		t.Fatalf("another repo's write reached the truth: %v at %d", refs, v)
	}
	// The leased cache itself still writes.
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "1"}, "one")
	s.must(t, w, "", "update-ref", "refs/heads/main", c1)
}

// Rule 5's fencing in the commit step: a server whose lease was taken
// while it still believes it holds one (no failed renewal yet) is refused
// by Commit's check, and learns it lost the lease.
func TestFencingRefusesAStolenLease(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{renew: time.Hour})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	ctx := context.Background()
	if err := e.refs.ReleaseLease(ctx, w.Lease()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.refs.AcquireLease(ctx, repo, "thief", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := w.Err(); err != nil {
		t.Fatalf("lease already known lost: %v", err)
	}
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "1"}, "one")
	s.refused(t, w, ReasonLeaseLost, "", "update-ref", "refs/heads/main", c1)
	if !errors.Is(w.Err(), refstore.ErrLeaseLost) {
		t.Fatalf("lease error after the fenced refusal: %v", w.Err())
	}
}

// A resync that cannot succeed (a damaged pack in the bucket) must not
// read as a retry: Explain reports ErrInconsistent, never ErrRetry, so a
// caller's retry loop stops instead of spinning.
func TestExplainWithAFailingResyncIsNotRetryable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	ctx := context.Background()
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "1"}, "one")
	s.must(t, w, "", "update-ref", "refs/heads/main", c1)

	// Another write path under this lease moves main to c2 and uploads its
	// objects; this cache has the objects but not the ref.
	c2 := commitIn(t, w.Dir(), c1, map[string]string{"a": "2"}, "two")
	tmp := t.TempDir()
	sum := plain(t, w.Dir(), c2+"\n"+plain(t, w.Dir(), "", "rev-parse", c2+"^{tree}")+"\n"+plain(t, w.Dir(), "", "rev-parse", c2+":a")+"\n", "pack-objects", "-q", filepath.Join(tmp, "pack"))
	file := NewPackFile(sum)
	for _, ext := range []string{".pack", ".idx"} {
		if _, err := putFile(ctx, e.objs, PackKey(repo, file, ext), filepath.Join(tmp, "pack-"+sum+ext)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.refs.Commit(ctx, refstore.CommitRequest{Lease: w.Lease(),
		Updates: []refstore.Update{{Name: "refs/heads/main", Old: c1, New: c2}},
		Packs:   []refstore.Pack{{File: file, Bytes: 1, Objects: 3}}}); err != nil {
		t.Fatal(err)
	}

	c3 := commitIn(t, w.Dir(), c1, map[string]string{"a": "3"}, "three")
	r := s.run(t, w, w.Dir(), "", "update-ref", "refs/heads/main", c3, c1)
	if !hookRefused(r) {
		t.Fatalf("stale write: %d %s", r.code, r.err)
	}
	e.objs.CorruptGets(10)
	err := w.Explain(ctx, errors.New(r.err))
	e.objs.CorruptGets(0)
	if !errors.Is(err, ErrInconsistent) || errors.Is(err, ErrRetry) || !errors.Is(err, ErrDamagedPack) {
		t.Fatalf("Explain after a failing resync: %v, want ErrInconsistent with the damage, not ErrRetry", err)
	}
	// Once the bucket answers cleanly, Explain's resync recovers.
	r = s.run(t, w, w.Dir(), "", "update-ref", "refs/heads/main", c3, c1)
	if err := w.Explain(ctx, errors.New(r.err)); !errors.Is(err, ErrRetry) {
		t.Fatalf("Explain with a healthy bucket: %v", err)
	}
	s.must(t, w, "", "update-ref", "refs/heads/main", c3, c2)
}

// A leased command that reaches a second repo fails closed. A child git
// that inherits the lease's hooks folder and token (git passes -c
// settings down in GIT_CONFIG_PARAMETERS; here a shell alias runs
// update-ref in another repo) runs the lease's stubs there; they name the
// second repo, and the commit step refuses. A push to a local path is the
// other shape: git clears GIT_CONFIG_PARAMETERS for the receive-pack it
// starts on a local repo, so the lease's stubs never run there and the
// push writes only that repo. Either way nothing reaches the truth.
func TestLeasedCommandOnASecondRepoFailsClosed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := e.server(t, "a", serverOpts{})
	repo := e.newRepo(t)
	w := s.begin(t, repo)
	defer end(t, w)
	c1 := commitIn(t, w.Dir(), "", map[string]string{"a": "1"}, "one")
	s.must(t, w, "", "update-ref", "refs/heads/main", c1)
	_, v := e.truth(t, repo)
	other := filepath.Join(t.TempDir(), "other.git")
	plain(t, "", "", "init", "--quiet", "--bare", other)
	oc := commitIn(t, other, "", map[string]string{"o": "o"}, "other")
	ctx := w.Context(context.Background())

	alias := "alias.elsewhere=!git --git-dir=" + other + " update-ref refs/heads/x " + oc
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: w.Dir(), Env: ident, Config: []string{"-c", alias}}, "elsewhere")
	if r := finish(t, cmd, ""); r.code == 0 || !hookAbort.MatchString(r.err) {
		t.Fatalf("a child git on another repo under the lease: exit %d %s", r.code, r.err)
	}
	var ref *Refusal
	if err := w.Refusal(); !errors.As(err, &ref) || ref.Reason != ReasonWrongRepo {
		t.Fatalf("refusal %v, want %q", err, ReasonWrongRepo)
	}
	if out := plain(t, other, "", "for-each-ref"); out != "" {
		t.Fatalf("the second repo moved refs: %s", out)
	}

	calls := s.calls.Load()
	if r := s.run(t, w, w.Dir(), "", "push", "--quiet", other, "refs/heads/main:refs/heads/copied"); r.code != 0 {
		t.Fatalf("local push: %d %s", r.code, r.err)
	}
	if n := s.calls.Load() - calls; n != 0 {
		t.Fatalf("a local push ran the lease's stubs in the other repo %d times", n)
	}
	if _, v2 := e.truth(t, repo); v2 != v {
		t.Fatalf("the truth moved from %d to %d", v, v2)
	}
}
