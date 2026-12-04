package storagecore_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// Install starts the replay of pushes whose post-receive never ran with
// the storage jobs.
func TestInstallStartsTheReplay(t *testing.T) {
	h := newHarness(t)
	if got := h.runner.started(); !slices.Contains(got, "storage-replay-pushes") {
		t.Fatalf("jobs started %v, want the replay among them", got)
	}
}

// A repo made under the storage core takes pushes from a real git client
// over the server's transport: receive-pack runs in the repo's cache
// under the push's write, its ref transactions go through the commit
// step into the truth, and its hooks run inside the write. A plain push,
// the first push of the base branch, and a stacked push of a branch and
// its manifest, whose post-receive records the review and prints its
// gs-patchset line. Each push publishes its BranchesMoved once, the
// manifest push its ReviewsChanged once, all after the push's write
// ended (the app takes the write on each BranchesMoved), and no pending
// row is left. Nothing reaches the volume.
func TestPushUnderTheStorageCore(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	repo := newRepo("pushed")
	h.create(repo)
	url := h.serve(repo)
	work := newClient(t)
	main := mustClient(t, work, "rev-parse", "HEAD")

	mustClient(t, work, "push", "--quiet", url, "main")
	if got := h.truth(repo)["refs/heads/main"]; got != main {
		t.Fatalf("the truth's main = %q, want %s", got, main)
	}

	mustClient(t, work, "checkout", "--quiet", "-b", "stacked")
	mustClient(t, work, "push", "--quiet", url, "HEAD:refs/heads/stacked")
	// The review the manifest names, carved first as gs review create
	// carves it.
	carved, err := h.stacks.CarveReview(ctx, gitserver.CarveRequest{
		Repo: repo, Branch: "stacked", Title: "stacked", DefaultBranch: "main", AuthorULID: pusherULID})
	if err != nil {
		t.Fatalf("CarveReview: %v", err)
	}
	id := carved.Review.ReviewID
	tip := commitFile(t, work, "stacked.txt", "stacked\n")
	manifestFile := filepath.Join(t.TempDir(), "manifest.json")
	body := fmt.Sprintf(`{"branch":"stacked","branch_tip":%q,"reviews":[{"review_id":%q,"tip_sha":%q}]}`, tip, id, tip)
	if err := os.WriteFile(manifestFile, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	blob := mustClient(t, work, "hash-object", "-w", manifestFile)
	out := mustClient(t, work, "push", "--atomic", "--force", url, "HEAD:refs/heads/stacked", "+"+blob+":refs/gitstack/branches/stacked/manifest")
	if !strings.Contains(out, "gs-patchset "+id+" 1 initial") {
		t.Fatalf("the manifest push printed:\n%s\nwant its gs-patchset line", out)
	}

	truth := h.truth(repo)
	pin, err := refs.PatchsetRef(id, 1)
	if err != nil {
		t.Fatal(err)
	}
	if truth["refs/heads/stacked"] != tip || truth["refs/gitstack/branches/stacked/manifest"] != blob || truth[pin] != tip {
		t.Fatalf("the truth = %v; want stacked and %s at %s, the manifest at %s", truth, pin, tip, blob)
	}
	h.whole(repo)
	if n := h.pending(repo); n != 0 {
		t.Errorf("%d pending-push rows left; post-receive finishes its own", n)
	}
	// A clone reads what the pushes stored, from the cache: main checked
	// out, the stack and its manifest advertised, and a partial clone's
	// lazy fetch of the stack's file.
	clone := filepath.Join(t.TempDir(), "clone")
	mustClient(t, t.TempDir(), "clone", "--quiet", url, clone)
	if got := mustClient(t, clone, "rev-parse", "HEAD", "origin/stacked"); got != main+"\n"+tip {
		t.Errorf("clone: HEAD, origin/stacked = %q, want %s, %s", got, main, tip)
	}
	if ls := mustClient(t, clone, "ls-remote", url, "refs/gitstack/branches/stacked/manifest"); !strings.HasPrefix(ls, blob) {
		t.Errorf("ls-remote of the manifest = %q, want %s", ls, blob)
	}
	partial := filepath.Join(t.TempDir(), "partial")
	mustClient(t, t.TempDir(), "clone", "--quiet", "--filter=blob:none", "--no-checkout", url, partial)
	if got := mustClient(t, partial, "show", tip+":stacked.txt"); got != "stacked" {
		t.Errorf("partial clone read %q", got)
	}
	rec, _, err := storetest.LoadReview(ctx, h.cacheDir(repo), id)
	if err != nil || len(rec.Patchsets) != 1 || rec.Patchsets[0].TipSHA != tip || rec.Patchsets[0].PushedByULID != pusherULID {
		t.Fatalf("%s = %+v, %v; want patchset 1 at %s pushed by the pusher", id, rec, err, tip)
	}

	evs := h.app.Events()
	if n := moved(evs, repo, "main"); n != 1 {
		t.Errorf("main's push published BranchesMoved %d times, want once", n)
	}
	if n := moved(evs, repo, "stacked"); n != 2 {
		t.Errorf("stacked's two pushes published BranchesMoved %d times, want once each", n)
	}
	var changed []gitserver.ReviewsChanged
	for _, ev := range evs {
		if rc, ok := ev.(gitserver.ReviewsChanged); ok && rc.Repo.ID == repo.ID && len(rc.Patchsets) > 0 {
			changed = append(changed, rc)
		}
	}
	if len(changed) != 1 || changed[0].Patchsets[0].ReviewID != id {
		t.Errorf("ReviewsChanged with patchsets = %+v, want one for %s", changed, id)
	}
	p, err := local.RepoDir(h.volume, repo)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Errorf("the push reached the volume: %v", err)
	}
}

// A push whose post-receive cannot delete its pending rows (the lease is
// lost inside its post-receive, after its refs committed) publishes
// nothing: the next write of the repo replays it, which publishes its
// BranchesMoved once, and later writes publish nothing more.
func TestPushWhoseRowsStayIsReplayedOnce(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	repo := newRepo("replayed")
	h.create(repo)
	url := h.serve(repo)
	work := newClient(t)
	mustClient(t, work, "push", "--quiet", url, "main")

	// The lease goes from under the push between its ref transaction and
	// the end of its post-receive, as a lost renewal takes it.
	h.app.setBeforeMirror(func() {
		if _, err := h.refs.ReleaseHolderLeases(ctx, h.holder); err != nil {
			t.Errorf("free the push's lease: %v", err)
		}
	})
	mustClient(t, work, "checkout", "--quiet", "-b", "feature")
	tip := commitFile(t, work, "f.txt", "f\n")
	// The client hears its push succeed: the refs are in the truth.
	mustClient(t, work, "push", "--quiet", url, "HEAD:refs/heads/feature")
	h.app.setBeforeMirror(nil)
	if got := h.truth(repo)["refs/heads/feature"]; got != tip {
		t.Fatalf("the truth's feature = %q, want %s", got, tip)
	}
	if n := h.pending(repo); n != 1 {
		t.Fatalf("%d pending rows, want the push's", n)
	}
	if n := moved(h.app.Events(), repo, "feature"); n != 0 {
		t.Fatalf("the push whose rows stayed published BranchesMoved %d times, want none", n)
	}

	h.write(repo)
	if n := h.pending(repo); n != 0 {
		t.Fatalf("%d pending rows after the replay", n)
	}
	if n := moved(h.app.Events(), repo, "feature"); n != 1 {
		t.Fatalf("the replay published BranchesMoved %d times, want once", n)
	}
	h.write(repo)
	if n := moved(h.app.Events(), repo, "feature"); n != 1 {
		t.Errorf("after another write BranchesMoved went out %d times, want once", n)
	}
	h.whole(repo)
}

// A repo made under the core, pushed to, then deleted: the delete goes
// through the backend (the repo was never on the volume), and the next
// push is refused as a repo that is not there.
func TestCreatePushDeleteUnderTheStorageCore(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	repo := newRepo("doomed")
	h.create(repo)
	url := h.serve(repo)
	work := newClient(t)
	mustClient(t, work, "push", "--quiet", url, "main")
	h.whole(repo)

	if err := h.srv.DeleteRepo(ctx, repo); err != nil {
		t.Fatalf("DeleteRepo: %v", err)
	}
	if st, err := h.refs.State(ctx, repo.ID); err != nil || !st.Deleted {
		t.Fatalf("state = %+v, %v; want deleted", st, err)
	}
	commitFile(t, work, "late.txt", "late\n")
	if out, err := client(work, "push", url, "main"); err == nil {
		t.Fatalf("a push to a deleted repo went through:\n%s", out)
	}
	if err := h.tr.RepoExists(ctx, repo); !errors.Is(err, gitserver.ErrRepoNotFound) {
		t.Errorf("RepoExists of a deleted repo = %v, want ErrRepoNotFound", err)
	}
	if out, err := client(t.TempDir(), "clone", url, "gone"); err == nil {
		t.Fatalf("a clone of a deleted repo went through:\n%s", out)
	}
}

// A repo imported under the core takes pushes like any other.
func TestImportThenPushUnderTheStorageCore(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "src.git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", src).CombinedOutput(); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	base := gittest.WriteCommits(t, src, gittest.Commit{Ref: "refs/heads/main", Files: map[string]string{"a": "a\n"}, Message: "seed"})[0]
	repo := newRepo("imported")
	if _, err := h.srv.ImportRepo(ctx, gitserver.ImportRepoRequest{Repo: repo, Remote: gitserver.Remote{URL: src}, DefaultBranch: "main"}); err != nil {
		t.Fatalf("ImportRepo: %v", err)
	}
	if got := h.truth(repo)["refs/heads/main"]; got != base {
		t.Fatalf("the truth's main = %q, want %s", got, base)
	}

	work := filepath.Join(t.TempDir(), "client")
	mustClient(t, t.TempDir(), "clone", "--quiet", src, work)
	tip := commitFile(t, work, "topic.txt", "topic\n")
	mustClient(t, work, "push", "--quiet", h.serve(repo), "HEAD:refs/heads/topic")
	if got := h.truth(repo)["refs/heads/topic"]; got != tip {
		t.Fatalf("the truth's topic = %q, want %s", got, tip)
	}
	h.whole(repo)
	if n := moved(h.app.Events(), repo, "topic"); n != 1 {
		t.Errorf("the push published BranchesMoved %d times, want once", n)
	}
}

// A push's ref advertisement leaves out the patchset pins, which a fetch's
// still shows, and a push into their namespace is refused with nothing
// written: only the server writes pins.
func TestPushAdvertiseHidesThePatchsetPins(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	repo := newRepo("hidden")
	h.create(repo)
	url := h.serve(repo)
	work := newClient(t)
	mustClient(t, work, "push", "--quiet", url, "main")
	mustClient(t, work, "push", "--quiet", url, "HEAD:refs/heads/stacked")
	tip := mustClient(t, work, "rev-parse", "HEAD")
	pin, err := refs.PatchsetRef("R1", 1)
	if err != nil {
		t.Fatal(err)
	}
	w, err := repolock.Acquire(ctx, repolock.Repo{ID: repo.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WritePatchsetPin(w.Context(ctx), w.Dir(), "R1", 1, tip); err != nil {
		t.Fatalf("WritePatchsetPin: %v", err)
	}
	if err := w.End(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.truth(repo)[pin]; !ok {
		t.Fatalf("the pin write left no %s in the truth", pin)
	}

	if fetched := mustClient(t, work, "ls-remote", url); !strings.Contains(fetched, pin) {
		t.Fatalf("a fetch's advertisement lacks %s:\n%s", pin, fetched)
	}
	var adv strings.Builder
	req := gitserver.TransportRequest{Repo: repo, Service: "git-receive-pack", ActorULID: pusherULID}
	if err := h.tr.AdvertiseRefs(ctx, req, &adv); err != nil {
		t.Fatalf("AdvertiseRefs: %v", err)
	}
	if !strings.Contains(adv.String(), "refs/heads/stacked") || strings.Contains(adv.String(), "refs/gitstack/reviews/") {
		t.Fatalf("a push's advertisement:\n%s", adv.String())
	}

	const forged = "refs/gitstack/reviews/R999/patchsets/1"
	out, err := client(work, "push", url, "HEAD:"+forged)
	if err == nil || !strings.Contains(out, "deny updating a hidden ref") {
		t.Fatalf("push into the pins' namespace: err %v\n%s", err, out)
	}
	if _, ok := h.truth(repo)[forged]; ok {
		t.Fatalf("the refused push wrote %s", forged)
	}
	h.whole(repo)
}
