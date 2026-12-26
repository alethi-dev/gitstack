package socket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// These tests pin catch-up (catchup.go), the way a repo whose review data
// is in Postgres records its manifest pushes. Every repo of this package
// is one (reviewdbtest), so the hook tests elsewhere in the package run
// it too; these go after its invariants: a push is recorded once, on its
// own, by whoever gets there first, with its own pusher and resolves, and
// its client reads its own lines back; a failure refuses, counting a
// strike unless review storage was unavailable.

const (
	catchUpPusher = "01HPZZZZZZZZZZZZZZZZZZZZZZ"
	catchUpAuthor = "01HPABCDEFGHJKMNPQRSTVWXYZ"
	catchUpThread = "01HV0000000000000000000THD"
)

// catchUpStack is a repo with commits a and b on feature (the branch
// already on the server) and an R1 comment thread a push can resolve.
type catchUpStack struct {
	tr   *testRepo
	srv  *server
	a, b string
}

func newCatchUpStack(t *testing.T) *catchUpStack {
	t.Helper()
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	b := tr.commit("b.txt", "b")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")
	appendTestOps(t, tr.bare, "R1", catchUpAuthor, fmt.Sprintf(
		`{"op":"comment_created","op_id":"01HV0000000000000000000001","author":"%s","created_at":"2026-05-17T10:00:00Z","comment_id":"%s","body":"needs fix","anchor":{"kind":"change"}}`,
		catchUpAuthor, catchUpThread))
	return &catchUpStack{tr: tr, srv: newServer(&config.Config{RepoRoot: t.TempDir()}, nil), a: a, b: b}
}

// manifest writes the manifest blob of rows (review id, tip pairs) on top
// of tip, carrying resolves.
func (s *catchUpStack) manifest(t *testing.T, tip string, resolves []string, rows ...string) string {
	t.Helper()
	m := &manifest.Manifest{Branch: "feature", BranchTip: tip, Resolves: resolves}
	for i := 0; i < len(rows); i += 2 {
		m.Reviews = append(m.Reviews, manifest.ManifestRow{ReviewID: rows[i], TipSHA: rows[i+1]})
	}
	return s.tr.hashManifestBlob(m)
}

// hook calls the pre- or post-receive hook as push token by the pusher.
func (s *catchUpStack) hook(t *testing.T, kind, token string, updates []Update) Response {
	t.Helper()
	return hookCall(t, s.srv, kind, Request{RepoPath: s.tr.bare, Updates: updates,
		GitEnv: map[string]string{PushTokenEnv: token, PusherULIDEnv: catchUpPusher}})
}

// accept runs a push's pre-receive and commits its refs, as receive-pack
// does before post-receive.
func (s *catchUpStack) accept(t *testing.T, token string, updates []Update) {
	t.Helper()
	if res := s.hook(t, "pre-receive", token, updates); res.ExitCode != 0 {
		t.Fatalf("pre-receive %s: exit %d, stderr %q", token, res.ExitCode, res.Stderr)
	}
	applyUpdateRefs(t, s.tr.bare, updates)
}

func manifestUpdate(old, blob string) Update {
	return Update{Old: old, New: blob, Ref: "refs/gitstack/branches/feature/manifest"}
}

func (s *catchUpStack) catchUp(t *testing.T) *CatchUp {
	t.Helper()
	cu, err := CatchUpBranch(context.Background(), storetest.MustOpen(t, s.tr.bare), s.tr.bare, "feature", "main", "acme/hooks")
	if err != nil {
		t.Fatalf("catch-up: %v", err)
	}
	return cu
}

func patchsets(t *testing.T, bare, id string) []store.Patchset {
	t.Helper()
	rec, _, err := storetest.LoadReview(context.Background(), bare, id)
	if err != nil {
		t.Fatalf("%s: %v", id, err)
	}
	return rec.Patchsets
}

func ownOutput(t *testing.T, bare, token string) *store.Push {
	t.Helper()
	p, err := storetest.MustOpen(t, bare).Push(context.Background(), token)
	if err != nil {
		t.Fatalf("push row %s: %v", token, err)
	}
	return p
}

// A push whose post-receive never ran (the receive-pack was cut off after
// git committed the refs) is recorded by the next catch-up: its patchsets
// attributed to the pusher its row names, its resolves applied as that
// pusher, and its client's lines stored on its row.
func TestCatchUpRecordsACutOffPush(t *testing.T) {
	s := newCatchUpStack(t)
	blob := s.manifest(t, s.a, []string{catchUpThread}, "R1", s.a)
	s.accept(t, "tok-1", []Update{{Old: zeroSHA, New: s.a, Ref: "refs/heads/feature"}, manifestUpdate(zeroSHA, blob)})

	cu := s.catchUp(t)
	if !cu.Recorded || cu.Manifest != blob || len(cu.Result.Patchsets) != 1 {
		t.Fatalf("catch-up = %+v", cu)
	}
	ps := patchsets(t, s.tr.bare, "R1")
	if len(ps) != 1 || ps[0].PushedByULID != catchUpPusher || ps[0].TipSHA != s.a {
		t.Errorf("R1 patchsets = %+v", ps)
	}
	state, err := projection.ResolutionState(context.Background(), storetest.MustOpen(t, s.tr.bare), "R1")
	if err != nil {
		t.Fatal(err)
	}
	if r := state[catchUpThread]; !r.Resolved || r.LatestAuthor != catchUpPusher {
		t.Errorf("thread after the catch-up = %+v; want resolved by the pusher", r)
	}
	own := ownOutput(t, s.tr.bare, "tok-1")
	if !own.Recorded || own.Output != "remote: gs-patchset R1 1 initial P1\nremote: gs-resolved "+catchUpThread+"\n" {
		t.Errorf("push row = %+v", own)
	}
	if again := s.catchUp(t); again.Recorded {
		t.Errorf("a second catch-up recorded again: %+v", again)
	}
}

// A push made with an agent's token (PusherAgentEnv) keeps that on its
// row, and the catch-up records its patchsets as pushed by an agent and
// its resolves as an agent's ops. A person's push records neither.
func TestCatchUpRecordsAnAgentsPush(t *testing.T) {
	for _, agent := range []bool{true, false} {
		s := newCatchUpStack(t)
		blob := s.manifest(t, s.a, []string{catchUpThread}, "R1", s.a)
		updates := []Update{{Old: zeroSHA, New: s.a, Ref: "refs/heads/feature"}, manifestUpdate(zeroSHA, blob)}
		env := map[string]string{PushTokenEnv: "tok-1", PusherULIDEnv: catchUpPusher}
		if agent {
			env[PusherAgentEnv] = "1"
		}
		if res := hookCall(t, s.srv, "pre-receive", Request{RepoPath: s.tr.bare, Updates: updates, GitEnv: env}); res.ExitCode != 0 {
			t.Fatalf("pre-receive: exit %d, stderr %q", res.ExitCode, res.Stderr)
		}
		applyUpdateRefs(t, s.tr.bare, updates)
		if own := ownOutput(t, s.tr.bare, "tok-1"); own.PusherAgent != agent {
			t.Errorf("agent %v: push row PusherAgent = %v", agent, own.PusherAgent)
		}
		s.catchUp(t)
		ps := patchsets(t, s.tr.bare, "R1")
		if len(ps) != 1 || ps[0].PushedByULID != catchUpPusher || ps[0].PushedByAgent != agent {
			t.Errorf("agent %v: R1 patchsets = %+v; want one by the pusher with PushedByAgent %v", agent, ps, agent)
		}
		authors, err := storetest.MustOpen(t, s.tr.bare).ReviewOps(context.Background(), "R1")
		if err != nil {
			t.Fatal(err)
		}
		want := ""
		if agent {
			want = "agent"
		}
		var kinds []string
		for _, a := range authors {
			for _, raw := range a.Ops {
				var op struct {
					Op         string `json:"op"`
					ClientKind string `json:"client_kind"`
				}
				if err := json.Unmarshal(raw, &op); err != nil {
					t.Fatal(err)
				}
				if op.Op == "thread_resolved" {
					kinds = append(kinds, op.ClientKind)
				}
			}
		}
		if len(kinds) != 1 || kinds[0] != want {
			t.Errorf("agent %v: thread_resolved client_kind = %q; want [%q]", agent, kinds, want)
		}
	}
}

// After a restore (or any manifest with no push row), a catch-up
// attributes the patchsets to the system user and reports the resolves
// failed: nobody can be named as their author.
func TestCatchUpWithNoPushRowIsTheSystemUsers(t *testing.T) {
	s := newCatchUpStack(t)
	blob := s.manifest(t, s.a, []string{catchUpThread}, "R1", s.a)
	applyUpdateRefs(t, s.tr.bare, []Update{{Old: zeroSHA, New: s.a, Ref: "refs/heads/feature"}, manifestUpdate(zeroSHA, blob)})

	cu := s.catchUp(t)
	if !cu.Recorded {
		t.Fatalf("catch-up = %+v", cu)
	}
	if ps := patchsets(t, s.tr.bare, "R1"); len(ps) != 1 || ps[0].PushedByULID != refs.SystemULID {
		t.Errorf("R1 patchsets = %+v; want one by the system user", ps)
	}
	if want := "remote: gs-resolve-failed " + catchUpThread + " cannot attribute the resolve (no authenticated pusher)\n"; !strings.Contains(cu.Result.Stdout, want) {
		t.Errorf("lines %q; want %q", cu.Result.Stdout, want)
	}
	state, _ := projection.ResolutionState(context.Background(), storetest.MustOpen(t, s.tr.bare), "R1")
	if state[catchUpThread].Resolved {
		t.Error("a resolve nobody can be named for was applied")
	}
}

// A push whose post-receive lost the race (another catch-up recorded the
// push first) still prints its own lines, read back from its row.
func TestPostReceiveThatLostTheRacePrintsItsOwnOutput(t *testing.T) {
	s := newCatchUpStack(t)
	blob := s.manifest(t, s.b, []string{catchUpThread}, "R1", s.a, "R2", s.b)
	updates := []Update{{Old: zeroSHA, New: s.b, Ref: "refs/heads/feature"}, manifestUpdate(zeroSHA, blob)}
	s.accept(t, "tok-1", updates)
	if cu := s.catchUp(t); !cu.Recorded {
		t.Fatalf("the racing catch-up recorded nothing: %+v", cu)
	}

	res := s.hook(t, "post-receive", "tok-1", updates)
	want := "remote: gs-patchset R1 1 initial P1\nremote: gs-patchset R2 1 initial P1\nremote: gs-resolved " + catchUpThread + "\n"
	if res.ExitCode != 0 || res.Stdout != want || res.Stderr != "" {
		t.Errorf("post-receive = exit %d, stdout %q, stderr %q; want its own lines %q", res.ExitCode, res.Stdout, res.Stderr, want)
	}
	if ps := patchsets(t, s.tr.bare, "R1"); len(ps) != 1 {
		t.Errorf("R1 recorded %d times", len(ps))
	}
}

// The next pre-receive for a branch records the prior unrecorded push on
// its own before it validates the new one, so the two are never folded:
// each push gets its own push number, its own patchsets and its own lines.
func TestPreReceiveRecordsThePriorPushSeparately(t *testing.T) {
	s := newCatchUpStack(t)
	blob1 := s.manifest(t, s.a, []string{catchUpThread}, "R1", s.a)
	push1 := []Update{{Old: zeroSHA, New: s.a, Ref: "refs/heads/feature"}, manifestUpdate(zeroSHA, blob1)}
	s.accept(t, "tok-1", push1)
	// The receive-pack died after git committed: its post-receive never
	// ran.

	blob2 := s.manifest(t, s.b, nil, "R1", s.a, "R2", s.b)
	push2 := []Update{{Old: s.a, New: s.b, Ref: "refs/heads/feature"}, manifestUpdate(blob1, blob2)}
	s.accept(t, "tok-2", push2)
	if ps := patchsets(t, s.tr.bare, "R1"); len(ps) != 1 || ps[0].BranchPushID != "P1" {
		t.Fatalf("after push 2's pre-receive, R1 = %+v; want push 1 recorded as P1", ps)
	}
	if _, _, err := storetest.LoadReview(context.Background(), s.tr.bare, "R2"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("push 2's pre-receive recorded push 2: %v", err)
	}
	if own := ownOutput(t, s.tr.bare, "tok-1"); own.Output != "remote: gs-patchset R1 1 initial P1\nremote: gs-resolved "+catchUpThread+"\n" {
		t.Errorf("push 1's row = %+v", own)
	}

	res := s.hook(t, "post-receive", "tok-2", push2)
	if res.Stdout != "remote: gs-patchset R2 1 initial P2\n" {
		t.Errorf("push 2's post-receive printed %q, stderr %q; want only its own patchset", res.Stdout, res.Stderr)
	}
	if ps := patchsets(t, s.tr.bare, "R2"); len(ps) != 1 || ps[0].BranchPushID != "P2" {
		t.Errorf("R2 = %+v; want one patchset of push 2", ps)
	}
	if ps := patchsets(t, s.tr.bare, "R1"); len(ps) != 1 {
		t.Errorf("R1 = %+v; push 2 left it as it was", ps)
	}
}

// Two catch-ups of one branch that race (here: on two handles, with no
// repo lock between them, as two servers would) record once: the recorded
// manifest's compare and set lets one through and the other writes
// nothing.
func TestConcurrentCatchUpsRecordOnce(t *testing.T) {
	s := newCatchUpStack(t)
	blob := s.manifest(t, s.b, nil, "R1", s.a, "R2", s.b)
	applyUpdateRefs(t, s.tr.bare, []Update{{Old: zeroSHA, New: s.b, Ref: "refs/heads/feature"}, manifestUpdate(zeroSHA, blob)})

	const racers = 5
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		recorded int
	)
	start := make(chan struct{})
	for range racers {
		h := storetest.MustOpen(t, s.tr.bare)
		wg.Go(func() {
			<-start
			cu, err := CatchUpBranch(context.Background(), h, s.tr.bare, "feature", "main", "acme/hooks")
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Errorf("catch-up: %v", err)
				return
			}
			if cu.Recorded {
				recorded++
			}
		})
	}
	close(start)
	wg.Wait()
	if recorded != 1 {
		t.Errorf("%d of %d racing catch-ups recorded; want 1", recorded, racers)
	}
	for _, id := range []string{"R1", "R2"} {
		if ps := patchsets(t, s.tr.bare, id); len(ps) != 1 {
			t.Errorf("%s has %d patchsets; want 1", id, len(ps))
		}
	}
}

// A tall stack's rows are classified side by side; its patchsets still come
// out in the manifest's order, each with its own kind, and each pinned.
func TestCatchUpOfATallStackKeepsItsOrder(t *testing.T) {
	s := newCatchUpStack(t)
	const n = 3 * classifyParallelism
	stack := func(content string) (tip string, rows []string) {
		for i := range n {
			tip = s.tr.commit(fmt.Sprintf("f%d.txt", i), fmt.Sprintf("%s %d", content, i))
			rows = append(rows, fmt.Sprintf("R%d", i+1), tip)
		}
		return tip, rows
	}
	wantLines := func(cu *CatchUp, num int, kind string) {
		t.Helper()
		var got, want []string
		for line := range strings.Lines(cu.Result.Stdout) {
			if f := strings.Fields(line); len(f) > 4 && f[1] == "gs-patchset" {
				got = append(got, strings.Join(f[2:5], " "))
			}
		}
		for i := range n {
			want = append(want, fmt.Sprintf("R%d %d %s", i+1, num, kind))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("patchset lines %q, want %q", got, want)
		}
	}
	wantPins := func(num int, rows []string) {
		t.Helper()
		for i := 0; i < len(rows); i += 2 {
			ref := fmt.Sprintf("refs/gitstack/reviews/%s/patchsets/%d", rows[i], num)
			if got, err := readRefTip(context.Background(), s.tr.bare, ref); err != nil || got != rows[i+1] {
				t.Errorf("%s = %q (%v), want %s", ref, got, err, rows[i+1])
			}
		}
	}

	tip1, rows1 := stack("first")
	blob1 := s.manifest(t, tip1, nil, rows1...)
	s.tr.pushBranch("feature", "refs/heads/feature")
	applyUpdateRefs(t, s.tr.bare, []Update{manifestUpdate(zeroSHA, blob1)})
	wantLines(s.catchUp(t), 1, store.PatchsetKindInitial)
	wantPins(1, rows1)

	// Every review rewritten with other content, on the same base.
	s.tr.git("reset", "--hard", s.b)
	tip2, rows2 := stack("second")
	blob2 := s.manifest(t, tip2, nil, rows2...)
	s.tr.pushBranch("feature", "refs/heads/feature")
	applyUpdateRefs(t, s.tr.bare, []Update{manifestUpdate(blob1, blob2)})
	wantLines(s.catchUp(t), 2, store.PatchsetKindForcePush)
	wantPins(2, rows2)
}

// The compare and set holds at its narrowest: a catch-up that read the
// recorded manifest, classified and wrote its pins, and then lost the race
// to another catch-up, writes nothing and reports nothing recorded.
func TestCatchUpThatLosesTheCompareWritesNothing(t *testing.T) {
	s := newCatchUpStack(t)
	blob := s.manifest(t, s.a, nil, "R1", s.a)
	applyUpdateRefs(t, s.tr.bare, []Update{{Old: zeroSHA, New: s.a, Ref: "refs/heads/feature"}, manifestUpdate(zeroSHA, blob)})
	raced := false
	afterCatchUpPins = func(string) {
		if raced {
			return
		}
		raced = true
		if cu := s.catchUp(t); !cu.Recorded {
			t.Errorf("the winner recorded nothing: %+v", cu)
		}
	}
	t.Cleanup(func() { afterCatchUpPins = nil })
	if cu := s.catchUp(t); cu.Recorded {
		t.Errorf("the loser recorded: %+v", cu)
	}
	if ps := patchsets(t, s.tr.bare, "R1"); len(ps) != 1 {
		t.Errorf("R1 has %d patchsets; want 1", len(ps))
	}
}

// A transient failure (review storage unavailable) refuses the push with
// "try again" and counts no strike.
func TestCatchUpTransientFailureRefusesWithoutAStrike(t *testing.T) {
	s := newCatchUpStack(t)
	blob1 := s.manifest(t, s.a, nil, "R1", s.a)
	push1 := []Update{{Old: zeroSHA, New: s.a, Ref: "refs/heads/feature"}, manifestUpdate(zeroSHA, blob1)}
	s.accept(t, "tok-1", push1)
	defer SetCatchUpFault(func(string) error { return fmt.Errorf("%w: the test's outage", store.ErrUnavailable) })()

	blob2 := s.manifest(t, s.b, nil, "R1", s.a, "R2", s.b)
	res := s.hook(t, "pre-receive", "tok-2", []Update{{Old: s.a, New: s.b, Ref: "refs/heads/feature"}, manifestUpdate(blob1, blob2)})
	if res.ExitCode == 0 || res.Stderr != "remote: error: review storage is unavailable, try again\n" {
		t.Errorf("pre-receive = exit %d, stderr %q; want the try-again refusal", res.ExitCode, res.Stderr)
	}
	if rb, err := storetest.MustOpen(t, s.tr.bare).RecordedBranch(context.Background(), "feature"); err != nil || rb.Failures != 0 {
		t.Errorf("branch row = %+v, %v; want no strike", rb, err)
	}
}

// Any other failure refuses with the error and the operator's command, and
// counts a strike; three in a row are what raise review_catchup_failing
// (the count reviewdb.DB.CatchupFailing reads); a success clears them.
func TestCatchUpStrikesAndRecovery(t *testing.T) {
	s := newCatchUpStack(t)
	blob1 := s.manifest(t, s.a, nil, "R1", s.a)
	push1 := []Update{{Old: zeroSHA, New: s.a, Ref: "refs/heads/feature"}, manifestUpdate(zeroSHA, blob1)}
	s.accept(t, "tok-1", push1)
	restore := SetCatchUpFault(func(string) error { return errors.New("the test's broken manifest") })

	blob2 := s.manifest(t, s.b, nil, "R1", s.a, "R2", s.b)
	push2 := []Update{{Old: s.a, New: s.b, Ref: "refs/heads/feature"}, manifestUpdate(blob1, blob2)}
	h := storetest.MustOpen(t, s.tr.bare)
	for want := 1; want <= store.CatchupStrikes; want++ {
		res := s.hook(t, "pre-receive", fmt.Sprintf("tok-2-%d", want), push2)
		wantErr := "remote: error: the last push to this branch could not be recorded: the test's broken manifest; an operator can run `gsadmin reviews skip-push acme/hooks feature`\n"
		if res.ExitCode == 0 || res.Stderr != wantErr {
			t.Fatalf("pre-receive %d = exit %d, stderr %q; want %q", want, res.ExitCode, res.Stderr, wantErr)
		}
		if rb, _ := h.RecordedBranch(context.Background(), "feature"); rb.Failures != want || rb.Error != "the test's broken manifest" {
			t.Fatalf("after failure %d, branch row = %+v", want, rb)
		}
	}
	restore()
	s.accept(t, "tok-3", push2)
	if rb, _ := h.RecordedBranch(context.Background(), "feature"); rb.Failures != 0 || rb.Manifest != blob1 {
		t.Errorf("after a catch-up that succeeded, branch row = %+v; want push 1 recorded and no strikes", rb)
	}
}

// A server manifest write that died after its ref moved and before it was
// recorded (rule 7) leaves the next catch-up nothing to write for the rows
// the server recorded itself, new rows included: a create that died there
// must not get a second patchset 1.
func TestCatchUpOverADeadServerWriteWritesNoSecondPatchset(t *testing.T) {
	s := newCatchUpStack(t)
	ctx := context.Background()
	if _, err := storetest.SaveReview(ctx, s.tr.bare, &store.Review{
		ReviewID: "R1", BranchName: "feature", BaseBranch: "main", Status: store.StatusOpen, PositionInStack: 1,
		AuthorULID: catchUpAuthor, DefaultMergeKind: store.MergeKindSquash, CreatedAt: "2026-10-21T00:00:00Z",
		Patchsets: []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial, TipSHA: s.a, CommitSHAs: []string{s.a},
			BranchPushID: "web-uncovered-R1", CreatedAt: "2026-10-21T00:00:00Z", PushedByULID: catchUpAuthor}},
	}, ""); err != nil {
		t.Fatal(err)
	}
	blob := s.manifest(t, s.a, nil, "R1", s.a)
	applyUpdateRefs(t, s.tr.bare, []Update{{Old: zeroSHA, New: s.a, Ref: "refs/heads/feature"}})
	if err := RewriteManifestRefUnrecorded(ctx, s.tr.bare, "feature", blob, ""); err != nil {
		t.Fatal(err)
	}
	cu := s.catchUp(t)
	if !cu.Recorded || len(cu.Result.Patchsets) != 0 {
		t.Errorf("catch-up = %+v; want the manifest recorded and no patchset", cu)
	}
	if ps := patchsets(t, s.tr.bare, "R1"); len(ps) != 1 {
		t.Errorf("R1 = %+v; want its one patchset", ps)
	}
}

// A server manifest write records itself when the records were caught up
// to the manifest it replaced, and leaves the recorded manifest alone when
// they were not (a push still owed): the next catch-up records both.
func TestServerManifestWritesRecordThemselves(t *testing.T) {
	s := newCatchUpStack(t)
	ctx := context.Background()
	blob1 := s.manifest(t, s.a, nil, "R1", s.a)
	s.accept(t, "tok-1", []Update{{Old: zeroSHA, New: s.a, Ref: "refs/heads/feature"}, manifestUpdate(zeroSHA, blob1)})
	// Its post-receive never ran.
	h := storetest.MustOpen(t, s.tr.bare)

	// Push 1 is still owed: a rewrite from blob1 does not record.
	blob2 := s.manifest(t, s.a, nil, "R1", s.a, "R9", s.a)
	if err := RewriteManifestRef(ctx, h, s.tr.bare, "feature", blob2, blob1); err != nil {
		t.Fatal(err)
	}
	if rb, _ := h.RecordedBranch(ctx, "feature"); rb.Manifest != "" {
		t.Fatalf("a server write over an owed push recorded it: %+v", rb)
	}
	// The catch-up records push 1 and the server's change together.
	if cu := s.catchUp(t); !cu.Recorded || cu.Manifest != blob2 {
		t.Fatalf("catch-up = %+v", cu)
	}
	// Caught up: the next server write records itself, and a delete clears.
	blob3 := s.manifest(t, s.a, nil, "R1", s.a)
	if err := ForceRewriteManifestRef(ctx, h, s.tr.bare, "feature", blob3); err != nil {
		t.Fatal(err)
	}
	if rb, _ := h.RecordedBranch(ctx, "feature"); rb.Manifest != blob3 {
		t.Errorf("after a caught-up server write, recorded = %+v; want %s", rb, blob3)
	}
	if err := DeleteManifestRef(ctx, h, s.tr.bare, "feature"); err != nil {
		t.Fatal(err)
	}
	if rb, _ := h.RecordedBranch(ctx, "feature"); rb.Manifest != "" {
		t.Errorf("after the server deleted the manifest, recorded = %+v", rb)
	}
}

// Pre-receive refuses a manifest push to a repo that catches up when the
// push carries no push id: it could be recorded, but not told what was.
func TestPreReceiveRefusesAManifestPushWithoutAPushID(t *testing.T) {
	s := newCatchUpStack(t)
	blob := s.manifest(t, s.a, nil, "R1", s.a)
	res := hookCall(t, s.srv, "pre-receive", Request{RepoPath: s.tr.bare,
		Updates: []Update{{Old: zeroSHA, New: s.a, Ref: "refs/heads/feature"}, manifestUpdate(zeroSHA, blob)},
		GitEnv:  map[string]string{PushTokenEnv: ""}})
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "without a push id") {
		t.Errorf("pre-receive = exit %d, stderr %q; want the push id refusal", res.ExitCode, res.Stderr)
	}
}

// Skip-push shows what it would write, then force-records: a system
// force_push patchset for each review whose latest tip is not its manifest
// tip (withdrawing its LGTMs), the recorded manifest, and no more strikes.
func TestSkipPushForceRecords(t *testing.T) {
	s := newCatchUpStack(t)
	ctx := context.Background()
	blob1 := s.manifest(t, s.a, nil, "R1", s.a)
	push1 := []Update{{Old: zeroSHA, New: s.a, Ref: "refs/heads/feature"}, manifestUpdate(zeroSHA, blob1)}
	s.accept(t, "tok-1", push1)
	if res := s.hook(t, "post-receive", "tok-1", push1); res.ExitCode != 0 {
		t.Fatalf("post-receive: %+v", res)
	}
	appendTestOps(t, s.tr.bare, "R1", catchUpAuthor,
		`{"op":"lgtm_given","op_id":"01HV0000000000000000000L01","author":"`+catchUpAuthor+`","created_at":"2026-05-17T10:00:00Z","patchset":1}`)

	// The next push moves R1 to b, and its catch-up keeps failing.
	defer SetCatchUpFault(func(string) error { return errors.New("the test's broken manifest") })()
	blob2 := s.manifest(t, s.b, nil, "R1", s.b)
	applyUpdateRefs(t, s.tr.bare, []Update{{Old: s.a, New: s.b, Ref: "refs/heads/feature"}, manifestUpdate(blob1, blob2)})
	h := storetest.MustOpen(t, s.tr.bare)
	if _, err := CatchUpBranch(ctx, h, s.tr.bare, "feature", "main", "acme/hooks"); err == nil {
		t.Fatal("the faulted catch-up succeeded")
	}

	plan, err := SkipPush(ctx, h, s.tr.bare, "feature", "main", "acme/hooks", true)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Written || plan.Manifest != blob2 || plan.Recorded != blob1 || plan.Failures != 1 || len(plan.Patchsets) != 1 ||
		plan.Patchsets[0].Kind != store.PatchsetKindForcePush || plan.Patchsets[0].Num != 2 || plan.Patchsets[0].FromTip != s.a || plan.Patchsets[0].ToTip != s.b {
		t.Fatalf("dry run = %+v", plan)
	}
	if ps := patchsets(t, s.tr.bare, "R1"); len(ps) != 1 {
		t.Fatalf("the dry run wrote: %+v", ps)
	}

	rep, err := SkipPush(ctx, h, s.tr.bare, "feature", "main", "acme/hooks", false)
	if err != nil || !rep.Written {
		t.Fatalf("skip-push = %+v, %v", rep, err)
	}
	ps := patchsets(t, s.tr.bare, "R1")
	if len(ps) != 2 || ps[1].Kind != store.PatchsetKindForcePush || ps[1].TipSHA != s.b || ps[1].PushedByULID != refs.SystemULID || ps[1].OldTipSHA != s.a {
		t.Errorf("R1 patchsets = %+v", ps)
	}
	state, err := projection.LGTMState(ctx, h, "R1")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range state {
		if l.Status == "active" {
			t.Errorf("LGTM survived the force_push: %+v", l)
		}
	}
	rb, _ := h.RecordedBranch(ctx, "feature")
	if rb.Manifest != blob2 || rb.Failures != 0 {
		t.Errorf("branch row = %+v; want recorded at the manifest, no strikes", rb)
	}
	if cu, err := CatchUpBranch(ctx, h, s.tr.bare, "feature", "main", "acme/hooks"); err != nil || cu.Recorded {
		t.Errorf("a catch-up after skip-push = %+v, %v; want nothing owed", cu, err)
	}
}

// A catch-up whose unit of work runs past its own deadline (a stack too
// big for it, a slow statement) counts a strike, unlike review storage
// being unreachable: otherwise it would refuse the branch forever with no
// alarm. Three in a row are what the review_catchup_failing alarm counts.
func TestCatchUpPastItsUnitDeadlineStrikes(t *testing.T) {
	s := newCatchUpStack(t)
	blob1 := s.manifest(t, s.a, nil, "R1", s.a)
	s.accept(t, "tok-1", []Update{{Old: zeroSHA, New: s.a, Ref: "refs/heads/feature"}, manifestUpdate(zeroSHA, blob1)})
	prevTimeout := catchUpUnitTimeout
	catchUpUnitTimeout = func(int) time.Duration { return 50 * time.Millisecond }
	insideCatchUpUnit = func() { time.Sleep(200 * time.Millisecond) }
	t.Cleanup(func() { catchUpUnitTimeout, insideCatchUpUnit = prevTimeout, nil })

	blob2 := s.manifest(t, s.b, nil, "R1", s.a, "R2", s.b)
	push2 := []Update{{Old: s.a, New: s.b, Ref: "refs/heads/feature"}, manifestUpdate(blob1, blob2)}
	h := storetest.MustOpen(t, s.tr.bare)
	for want := 1; want <= store.CatchupStrikes; want++ {
		res := s.hook(t, "pre-receive", fmt.Sprintf("tok-2-%d", want), push2)
		if res.ExitCode == 0 || !strings.Contains(res.Stderr, "the last push to this branch could not be recorded") ||
			!strings.Contains(res.Stderr, "deadline") {
			t.Fatalf("pre-receive %d = exit %d, stderr %q; want the strike's refusal", want, res.ExitCode, res.Stderr)
		}
		if rb, _ := h.RecordedBranch(context.Background(), "feature"); rb.Failures != want {
			t.Fatalf("after slow unit %d, branch row = %+v", want, rb)
		}
	}
	catchUpUnitTimeout, insideCatchUpUnit = prevTimeout, nil
	s.accept(t, "tok-3", push2)
	if rb, _ := h.RecordedBranch(context.Background(), "feature"); rb.Failures != 0 || rb.Manifest != blob1 {
		t.Errorf("after a catch-up in time, branch row = %+v", rb)
	}
}

// A manifest deletion (gs push --clear-manifest) goes through while the
// branch's catch-up keeps failing: it skips the catch-up, so the user
// always has a way out. The unrecorded push before it is dropped with its
// manifest, and nothing is owed after.
func TestClearManifestWhileCatchUpFails(t *testing.T) {
	s := newCatchUpStack(t)
	blob1 := s.manifest(t, s.a, nil, "R1", s.a)
	s.accept(t, "tok-1", []Update{{Old: zeroSHA, New: s.a, Ref: "refs/heads/feature"}, manifestUpdate(zeroSHA, blob1)})
	defer SetCatchUpFault(func(string) error { return errors.New("the test's broken manifest") })()

	clear := []Update{manifestUpdate(blob1, zeroSHA)}
	if res := s.hook(t, "pre-receive", "tok-2", clear); res.ExitCode != 0 {
		t.Fatalf("clear-manifest pre-receive = exit %d, stderr %q", res.ExitCode, res.Stderr)
	}
	applyUpdateRefs(t, s.tr.bare, clear)
	if res := s.hook(t, "post-receive", "tok-2", clear); res.ExitCode != 0 || res.Stderr != "" {
		t.Fatalf("clear-manifest post-receive = exit %d, stderr %q", res.ExitCode, res.Stderr)
	}
	if s.tr.refExists("refs/gitstack/branches/feature/manifest") {
		t.Error("the manifest is still there")
	}
	if cu := s.catchUp(t); cu.Recorded || cu.Manifest != "" {
		t.Errorf("a catch-up after the clear = %+v; want nothing owed", cu)
	}
	if _, _, err := storetest.LoadReview(context.Background(), s.tr.bare, "R1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the dropped push was recorded: %v", err)
	}
}

// A recorded manifest's fixes reach its ReviewsChanged event, for the
// app's issue links; a manifest that only adds a fix is still recorded.
func TestCatchUpEventCarriesFixes(t *testing.T) {
	s := newCatchUpStack(t)
	blob := s.manifest(t, s.a, nil, "R1", s.a)
	s.accept(t, "tok-1", []Update{{Old: zeroSHA, New: s.a, Ref: "refs/heads/feature"}, manifestUpdate(zeroSHA, blob)})
	cu := s.catchUp(t)
	ev, ok := cu.ReviewsChanged(gitserver.RepoID{ID: "01REPO", Namespace: "acme", Name: "hooks"})
	if !ok || len(ev.Fixes) != 0 {
		t.Fatalf("event = %+v, %v; want one with no fixes", ev, ok)
	}
	m := &manifest.Manifest{Branch: "feature", BranchTip: s.a, Fixes: manifest.Refs{"#12", "I13"},
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: s.a}}}
	withFixes := s.tr.hashManifestBlob(m)
	s.accept(t, "tok-2", []Update{manifestUpdate(blob, withFixes)})
	cu = s.catchUp(t)
	ev, ok = cu.ReviewsChanged(gitserver.RepoID{ID: "01REPO", Namespace: "acme", Name: "hooks"})
	if !ok || !slices.Equal(ev.Fixes, manifest.Refs{"#12", "I13"}) || ev.Branch != "feature" {
		t.Fatalf("event = %+v, %v; want fixes [12 13] on feature", ev, ok)
	}
}

// The references a push took out of the stack's fixes, once each, in the
// order the old manifest named them.
func TestDroppedFixes(t *testing.T) {
	got := droppedFixes([]string{"#1", "I2", "#1", "I3"}, []string{"I3"})
	if !slices.Equal(got, manifest.Refs{"#1", "I2"}) {
		t.Fatalf("dropped = %v", got)
	}
	if got := droppedFixes(nil, []string{"I1"}); got != nil {
		t.Fatalf("dropped from none = %v", got)
	}
}
