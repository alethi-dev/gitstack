package socket

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// The pending-push row keeps exactly what post-receive reads of the
// push's environment.
func TestPushEnvIsWhatPostReceiveReads(t *testing.T) {
	want := []string{PusherULIDEnv, PusherAgentEnv, PusherTokenEnv, PushTokenEnv, RepoIDEnv, RepoNameEnv}
	if got := slices.Sorted(slices.Values(repocache.PushEnv)); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Fatalf("repocache.PushEnv = %v, want %v", repocache.PushEnv, want)
	}
}

// pendingOf is the pending-push row a manifest push's ref transaction
// writes: its lines, and the PushEnv variables of the push's hooks.
func pendingOf(req Request) repocache.PendingPush {
	p := repocache.PendingPush{ID: "push-1", Env: map[string]string{}}
	for _, u := range req.Updates {
		ru := refstore.Update{Name: u.Ref, Old: u.Old, New: u.New}
		if u.Old == zeroSHA {
			ru.Old = ""
		}
		if u.New == zeroSHA {
			ru.New = ""
		}
		p.Refs = append(p.Refs, ru)
	}
	for _, k := range repocache.PushEnv {
		if v := req.GitEnv[k]; v != "" {
			p.Env[k] = v
		}
	}
	return p
}

// A manifest push whose post-receive never ran (pre-receive accepted it,
// git committed the refs, then the server died) is finished by the replay
// as its post-receive would have: the patchsets are recorded, the work
// rejoins the write it is replayed under and takes no lock of its own,
// and the push's events (the review updates, and the BranchesMoved that
// meters it) go out only when the replay's publish runs, once.
func TestReplayFinishesAPushAsPostReceiveWould(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	bus := events.New()
	f.rewire(func(d *pushPathDeps) { d.bus = bus })
	sub := bus.Subscribe(events.RepoTopic(repotest.ID("acme", "proj")))
	defer sub.Close()
	ctx := context.Background()

	a := f.commit(t, "a.txt", "a")
	b := f.commit(t, "b.txt", "b")
	f.git("checkout", "-b", "feature")
	f.seedBranch(t, "feature")
	blob := f.hashManifest(t, &manifest.Manifest{
		Branch: "feature", BranchTip: b,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}, {ReviewID: "R2", TipSHA: b}},
	})
	req := withPushToken(t, "pre-receive", withRepoEnv(Request{RepoPath: f.bare, Updates: []Update{
		{Old: zeroSHA, New: b, Ref: "refs/heads/feature"},
		{Old: zeroSHA, New: blob, Ref: "refs/gitstack/branches/feature/manifest"},
	}}))
	if out := f.preReceive(t, ctx, req); out.ExitCode != 0 {
		t.Fatalf("pre-receive: exit %d stderr %q", out.ExitCode, out.Stderr)
	}
	applyUpdateRefs(t, f.bare, req.Updates)
	// The server died here: no post-receive.

	lf := &leaseFake{t: t, token: "tok", dir: f.bare}
	defer repolock.Use(lf)()
	publish, err := f.srv.replay(ctx, f.bare, "tok", pendingOf(req))
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if lf.joined == 0 || lf.ended != lf.joined {
		t.Fatalf("joined the write %d times, ended %d; want the write rejoined, every join ended", lf.joined, lf.ended)
	}
	for _, id := range []string{"R1", "R2"} {
		rev, _, err := storetest.LoadReview(ctx, f.bare, id)
		if err != nil || len(rev.Patchsets) != 1 {
			t.Fatalf("%s after the replay: %+v %v; want its first patchset recorded", id, rev, err)
		}
	}
	select {
	case ev := <-sub.Ch():
		t.Fatalf("an event went out before the replay's publish: %s", ev.Name)
	default:
	}
	if got := f.used(t); got != 0 {
		t.Fatalf("metered %d before the publish; want 0", got)
	}

	publish(ctx)
	var got []string
	for done := false; !done; {
		select {
		case ev := <-sub.Ch():
			got = append(got, ev.Name)
		default:
			done = true
		}
	}
	if want := []string{"review.updated", "review.updated", "review.stack_changed"}; !slices.Equal(got, want) {
		t.Errorf("events %v, want %v", got, want)
	}
	if got := f.used(t); got != 1 {
		t.Errorf("metered %d; want the push once", got)
	}
}

// A replay with no write to rejoin refuses before doing anything: its
// work could not be fenced, and the row waits for a write that can.
func TestReplayRefusesWithoutAWrite(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	a := f.commit(t, "a.txt", "a")
	f.git("checkout", "-b", "feature")
	f.seedBranch(t, "feature")
	req := withRepoEnv(Request{RepoPath: f.bare, Updates: []Update{{Old: zeroSHA, New: a, Ref: "refs/heads/feature"}}})

	lf := &leaseFake{t: t, token: "tok", dir: f.bare}
	defer repolock.Use(lf)()
	publish, err := f.srv.replay(context.Background(), f.bare, "another-token", pendingOf(req))
	if !errors.Is(err, repolock.ErrNoWrite) || publish != nil {
		t.Fatalf("replay without its write = %v, want ErrNoWrite and nothing to publish", err)
	}
	if got := f.used(t); got != 0 {
		t.Errorf("metered %d; want 0", got)
	}
}

// The replay under the storage core: receive-pack pushes into the repo's
// cache under a write, and the server dies after each ref transaction,
// before any post-receive (the push runs the core's reference-transaction
// hook alone, refTxHooks): a branch
// created, then the same branch deleted, two pending rows. The next write
// (repolock.Acquire, on the lease-backed backend) finishes both, in
// order and once, rejoining itself through the Locker: the delete retires
// the branch's stack description under the write, each push is metered,
// and the rows are gone.
func TestReplayUnderTheStorageCore(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	ctx := context.Background()
	f.commit(t, "a.txt", "a")
	f.seedBranch(t, "main")
	// A repo of its own in the truth (its rows outlive the test's bucket),
	// named acme/proj to the app.
	repo := gitserver.RepoIDFor(newULID(t), "acme", "proj")
	core := repocachetest.New(t, repocachetest.Options{Replay: f.srv.replay, ReplayAfter: -time.Hour})
	core.Store(t, repo.ID, f.bare)
	core.Use(t)

	w, err := core.Manager.BeginWrite(ctx, repo.ID, repocache.WriteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f.git("checkout", "-b", "feature")
	f.commit(t, "b.txt", "b")
	push := func(refspec string) {
		t.Helper()
		rp := "git -c core.hooksPath=" + refTxHooks(t, core) + " -c receive.autogc=false -c gc.auto=0 -c maintenance.auto=false receive-pack"
		cmd := exec.Command("git", "-C", f.work, "push", "--porcelain", "--receive-pack="+rp, w.Dir(), refspec)
		cmd.Env = append(gitcmd.BaseEnv(), gitcmd.LeaseTokenEnv+"="+w.Token(), repocache.ReceivePackEnv+"=1",
			PusherULIDEnv+"="+f.adminID, PushTokenEnv+"="+newULID(t))
		cmd.Env = append(cmd.Env, RepoEnv(repo)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("push %s: %v\n%s", refspec, err, out)
		}
	}
	push("feature:refs/heads/feature")
	if err := storetest.SetBranchDescription(ctx, w.Dir(), "feature", "stack overview", ""); err != nil {
		t.Fatal(err)
	}
	if !hasDescription(t, core.CacheDir(repo.ID), "feature") {
		t.Fatal("no description to retire")
	}
	push(":refs/heads/feature")
	if n := len(w.PendingPushes()); n != 2 {
		t.Fatalf("%d pending rows, want the two pushes'", n)
	}
	if err := w.End(ctx); err != nil {
		t.Fatal(err)
	}

	next, err := repolock.Acquire(ctx, repolock.Repo{ID: repo.ID, Bare: f.bare})
	if err != nil {
		t.Fatal(err)
	}
	if err := next.End(ctx); err != nil {
		t.Fatalf("End = %v", err)
	}
	if rows, err := core.Refs.PendingPushes(ctx, repo.ID, -time.Hour); err != nil || len(rows) != 0 {
		t.Fatalf("pending rows after the next write: %+v %v", rows, err)
	}
	if hasDescription(t, core.CacheDir(repo.ID), "feature") {
		t.Error("the replayed delete left the stack description")
	}
	if got := f.used(t); got != 2 {
		t.Errorf("metered %d; want each push once", got)
	}
	core.Whole(t, repo.ID)
}

func newULID(t *testing.T) string {
	t.Helper()
	id, err := ulid.New()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// A manifest push whose pre-receive ran on one server, which died after
// receive-pack's ref transaction, is finished by another: a server
// restarted on the same caches and truth, with none of the first one's
// memory, replays the push through the storage core
// when it next writes the repo. The push's review is recorded with its
// patchset, it is metered once, and the row is gone.
func TestReplayAManifestPushOnAServerThatNeverSawIt(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	ctx := context.Background()
	f.commit(t, "a.txt", "a")
	f.seedBranch(t, "main")
	repo := gitserver.RepoIDFor(newULID(t), "acme", "proj")
	first := repocachetest.New(t, repocachetest.Options{})
	first.Store(t, repo.ID, f.bare)
	first.Use(t)

	// The push, on the first server: its objects reach the cache (as
	// receive-pack's quarantine would hold them), pre-receive accepts it
	// under the push's write, and receive-pack commits the refs.
	w, err := first.Manager.BeginWrite(ctx, repo.ID, repocache.WriteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	dir := w.Dir()
	f.git("checkout", "-b", "feature")
	b := f.commit(t, "b.txt", "b")
	run := func(cmd *exec.Cmd) string {
		t.Helper()
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v", cmd.Args, err)
		}
		return strings.TrimSpace(string(out))
	}
	fetch := exec.Command("git", "--git-dir", dir, "fetch", "--quiet", "--no-tags", f.work, "feature")
	fetch.Env = gitcmd.BaseEnv()
	run(fetch)
	storetest.HandOut(t, dir, "R1")
	body, err := json.Marshal(&manifest.Manifest{Branch: "feature", BranchTip: b, Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: b}}})
	if err != nil {
		t.Fatal(err)
	}
	var blob string
	for _, gitDir := range []string{dir, filepath.Join(f.work, ".git")} {
		hash := exec.Command("git", "--git-dir", gitDir, "hash-object", "-w", "--stdin")
		hash.Stdin = bytes.NewReader(body)
		blob = run(hash)
	}
	token := newULID(t)
	env := map[string]string{gitcmd.LeaseTokenEnv: w.Token(), PusherULIDEnv: f.adminID, PushTokenEnv: token}
	for _, kv := range RepoEnv(repo) {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	manifestRef := "refs/gitstack/branches/feature/manifest"
	if out := f.preReceive(t, ctx, Request{RepoPath: dir, GitEnv: env, Updates: []Update{
		{Old: zeroSHA, New: b, Ref: "refs/heads/feature"},
		{Old: zeroSHA, New: blob, Ref: manifestRef},
	}}); out.ExitCode != 0 {
		t.Fatalf("pre-receive: exit %d stderr %q", out.ExitCode, out.Stderr)
	}
	rp := "git -c core.hooksPath=" + refTxHooks(t, first) + " -c receive.autogc=false -c gc.auto=0 -c maintenance.auto=false receive-pack"
	push := exec.Command("git", "-C", f.work, "push", "--atomic", "--porcelain", "--receive-pack="+rp, dir,
		"feature:refs/heads/feature", blob+":"+manifestRef)
	push.Env = append(gitcmd.BaseEnv(), repocache.ReceivePackEnv+"=1")
	for k, v := range env {
		push.Env = append(push.Env, k+"="+v)
	}
	run(push)
	if n := len(w.PendingPushes()); n != 1 {
		t.Fatalf("%d pending rows, want the push's", n)
	}
	// The first server dies here, before post-receive.
	if err := w.End(ctx); err != nil {
		t.Fatal(err)
	}

	if rev, _, err := storetest.LoadReview(ctx, dir, "R1"); err == nil && len(rev.Patchsets) > 0 {
		t.Fatal("the push was recorded before any post-receive ran")
	}

	srv := newPushPathServer(f.cfg, f.deps)
	second := repocachetest.New(t, repocachetest.Options{Root: first.Root(), Bucket: first.Bucket,
		Replay: srv.replay, ReplayAfter: -time.Hour})
	second.Use(t)
	next, err := repolock.Acquire(ctx, repolock.Repo{ID: repo.ID, Bare: f.bare})
	if err != nil {
		t.Fatal(err)
	}
	if err := next.End(ctx); err != nil {
		t.Fatalf("End = %v", err)
	}
	if rows, err := second.Refs.PendingPushes(ctx, repo.ID, -time.Hour); err != nil || len(rows) != 0 {
		t.Fatalf("pending rows after the replay: %+v %v", rows, err)
	}
	rev, _, err := storetest.LoadReview(ctx, dir, "R1")
	if err != nil || len(rev.Patchsets) != 1 || rev.Patchsets[0].TipSHA != b {
		t.Fatalf("R1 after the replay: %+v %v; want its first patchset at %s", rev, err, b)
	}
	if got := f.used(t); got != 1 {
		t.Errorf("metered %d; want the push once", got)
	}
	second.Whole(t, repo.ID)
}

// refTxHooks is a hooks folder holding only core's reference-transaction
// hook, the commit step, for a test's own receive-pack that stands in for
// a server dying before post-receive: it runs no receive hook, as the
// test calls pre-receive itself or not at all.
func refTxHooks(t *testing.T, core *repocachetest.Core) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(core.HooksDir, "reference-transaction"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "reference-transaction"), body, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}
