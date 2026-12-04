package local

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

const laneULID = "01HPABCDEFGHJKMNPQRSTVWXYZ"

// The catch-up job's sweep reads lanes as stacks, under their lane keys,
// beside the owner branches: a lane push whose post-receive never ran is
// caught up like any other.
func TestStackRefsSeesLanes(t *testing.T) {
	root := t.TempDir()
	if err := repotest.Create(root, "acme", "lanes"); err != nil {
		t.Fatal(err)
	}
	bare := repotest.Path(root, "acme", "lanes")
	lane := refs.LaneStack(laneULID, "fix")
	gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Message: "one", Files: map[string]string{"a.txt": "a\n"}},
		gittest.Commit{Ref: lane.TipRef(), Parent: ":1", Message: "two", Files: map[string]string{"b.txt": "b\n"}},
	)
	blob := strings.TrimSpace(bareGitIn(t, bare, `{"branch":"fix"}`, "hash-object", "-w", "--stdin"))
	bareGit(t, bare, "update-ref", lane.ManifestRef(), blob)

	manifests, heads, err := stackRefs(context.Background(), bare)
	if err != nil {
		t.Fatal(err)
	}
	if !heads[lane.Key()] || !heads["main"] || manifests[lane.Key()] != blob {
		t.Errorf("heads %v, manifests %v; want main and %s with its manifest", heads, manifests, lane.Key())
	}
	if ok, err := branchExists(context.Background(), bare, lane.Key()); err != nil || !ok {
		t.Errorf("branchExists(%s) = %v, %v; want true", lane.Key(), ok, err)
	}
	if ok, _ := branchExists(context.Background(), bare, "fix"); ok {
		t.Error("branchExists(fix) true; the lane is not the owner branch fix")
	}
}

// A repo's reported size leaves out what only its lanes hold: lane objects
// count against the contributor, never the owner's storage. Under the
// storage core the whole is the truth's packs, and the lanes are measured
// in the repo's cache.
func TestOwnerBytesLeaveOutLanes(t *testing.T) {
	core := onCore(t)
	root := t.TempDir()
	if err := repotest.Create(root, "acme", "sized"); err != nil {
		t.Fatal(err)
	}
	bare := repotest.Path(root, "acme", "sized")
	lane := refs.LaneStack(laneULID, "big")
	big := strings.Repeat("lane bytes that compress poorly 0123456789abcdef\n", 1)
	for i := 0; i < 2000; i++ {
		big += strconv.Itoa(i*7919) + "\n"
	}
	gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Message: "one", Files: map[string]string{"a.txt": "a\n"}},
		gittest.Commit{Ref: lane.TipRef(), Parent: ":1", Message: "big", Files: map[string]string{"big.txt": big}},
	)
	storeOnCore(t, bare)
	ctx := context.Background()
	repo := repotest.RepoID("acme", "sized")
	dir := coreDir(t, bare)
	wholeRepo := func() int64 {
		t.Helper()
		n, err := core.Refs.PackBytes(ctx, repo.ID)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	laneOnly := laneBytesOf(ctx, repo, dir)
	if laneOnly <= 0 {
		t.Fatalf("laneBytes = %d; want the lane's own objects", laneOnly)
	}
	whole := wholeRepo()
	if got, _ := ownerRepoBytesOf(ctx, repo, bare); got != whole-laneOnly {
		t.Errorf("ownerRepoBytes = %d; want %d - %d", got, whole, laneOnly)
	}
	// Once the same commit is on a branch, it is the owner's.
	core.Git(t, repo.ID, nil, "update-ref", "refs/heads/landed", bareGit(t, dir, "rev-parse", lane.TipRef()))
	if got := laneBytesOf(ctx, repo, dir); got != 0 {
		t.Errorf("laneBytes after the commit is on a branch = %d; want 0", got)
	}
	// A repo with no lanes costs no measurement and reports all of itself.
	core.Git(t, repo.ID, nil, "update-ref", "-d", lane.TipRef())
	if got, _ := ownerRepoBytesOf(ctx, repo, bare); got != wholeRepo() {
		t.Errorf("ownerRepoBytes with no lanes = %d; want the whole repo", got)
	}
}

// Dropping a contributor's lanes (a block, an account deletion) abandons
// their open lane reviews and deletes their lane refs and manifests; other
// contributors' lanes and the owner branches stay.
func TestDropLanes(t *testing.T) {
	onCore(t)
	root := t.TempDir()
	if err := repotest.Create(root, "acme", "drop"); err != nil {
		t.Fatal(err)
	}
	bare := repotest.Path(root, "acme", "drop")
	repo := repotest.RepoID("acme", "drop")
	mine, theirs := refs.LaneStack(laneULID, "fix"), refs.LaneStack("01HQABCDEFGHJKMNPQRSTVWXYZ", "fix")
	ids := gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Message: "one", Files: map[string]string{"a.txt": "a\n"}},
		gittest.Commit{Ref: mine.TipRef(), Parent: ":1", Message: "mine", Files: map[string]string{"b.txt": "b\n"}},
		gittest.Commit{Ref: theirs.TipRef(), Parent: ":1", Message: "theirs", Files: map[string]string{"c.txt": "c\n"}},
	)
	ctx := context.Background()
	for i, lane := range []refs.Stack{mine, theirs} {
		blob := strings.TrimSpace(bareGitIn(t, bare, `{"branch":"fix"}`, "hash-object", "-w", "--stdin"))
		bareGit(t, bare, "update-ref", lane.ManifestRef(), blob)
		id := "R" + strconv.Itoa(i+1)
		if _, err := storetest.SaveReview(ctx, bare, &store.Review{
			ReviewID: id, Repo: "acme/drop", BranchName: lane.Key(), BaseBranch: "main", PositionInStack: 1,
			Status: store.StatusOpen, CreatedAt: "2026-10-31T10:00:00Z", DefaultMergeKind: "squash", AuthorULID: lane.Lane,
			Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: ids[i+1]}},
		}, ""); err != nil {
			t.Fatal(err)
		}
	}
	storeOnCore(t, bare)
	res, err := NewStacks(root, StacksConfig{}, nil).DropLanes(ctx, gitserver.DropLanesRequest{
		Repo: repo, OwnerULID: laneULID, ActorULID: "01J000000000000000000000A1", Reason: "blocked"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Lanes) != 1 || res.Lanes[0] != mine.Key() || len(res.Abandoned) != 1 || res.Abandoned[0] != "R1" || res.AbandonedOn["R1"] != mine.Key() {
		t.Fatalf("result = %+v", res)
	}
	dir := coreDir(t, bare)
	for _, ref := range []string{mine.TipRef(), mine.ManifestRef()} {
		if out := bareGit(t, dir, "for-each-ref", ref); out != "" {
			t.Errorf("%s still there", ref)
		}
	}
	if out := bareGit(t, dir, "for-each-ref", theirs.TipRef()); out == "" {
		t.Error("another contributor's lane was dropped")
	}
	r1, _, _ := storetest.LoadReview(ctx, bare, "R1")
	r2, _, _ := storetest.LoadReview(ctx, bare, "R2")
	if r1.Status != store.StatusAbandoned || r2.Status != store.StatusOpen {
		t.Errorf("R1 %s, R2 %s; want abandoned, open", r1.Status, r2.Status)
	}
}

// An API commit into a lane builds the lane's tip and manifest (whose
// branch field is the plain branch), never an owner branch.
func TestCommitFilesIntoALane(t *testing.T) {
	f := newCommitFixture(t)
	ctx := context.Background()
	lane := refs.LaneStack(committerULID, "fix")
	req := f.req(lane.Key(), f.main, write("a", "a2\n"))
	req.NewReview, req.Title = true, "fix: a"
	res, err := f.st.CommitFiles(ctx, req)
	if err != nil {
		t.Fatalf("CommitFiles into a lane: %v", err)
	}
	if got := f.git(t, "rev-parse", lane.TipRef()); got != res.Commit {
		t.Fatalf("lane at %s; want %s", got, res.Commit)
	}
	if out := f.git(t, "for-each-ref", "refs/heads/fix"); out != "" {
		t.Fatalf("an owner branch appeared: %s", out)
	}
	m := f.manifest(t, lane.Key())
	if m.Branch != "fix" || m.BranchTip != res.Commit {
		t.Fatalf("lane manifest = %+v", m)
	}
	rec, _, err := storetest.LoadReview(ctx, f.bare, res.Review.ReviewID)
	if err != nil || rec.BranchName != lane.Key() {
		t.Fatalf("review = %+v, %v; want on the lane", rec, err)
	}
}

// The repo facts snapshot (the stack rows of the repo pages) lists lanes
// beside owner branches, by stack key.
func TestRefSnapshotListsLanes(t *testing.T) {
	root := t.TempDir()
	if err := repotest.Create(root, "acme", "facts"); err != nil {
		t.Fatal(err)
	}
	bare := repotest.Path(root, "acme", "facts")
	lane := refs.LaneStack(laneULID, "fix")
	gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/main", Message: "one", Files: map[string]string{"a.txt": "a\n"}},
		gittest.Commit{Ref: lane.TipRef(), Parent: ":1", Message: "two", Files: map[string]string{"b.txt": "b\n"}},
	)
	blob := strings.TrimSpace(bareGitIn(t, bare, `{"branch":"fix"}`, "hash-object", "-w", "--stdin"))
	bareGit(t, bare, "update-ref", lane.ManifestRef(), blob)
	snap, err := readRefSnapshot(context.Background(), bare)
	if err != nil {
		t.Fatal(err)
	}
	if snap.heads[lane.Key()] == "" || snap.manifests[lane.Key()] != blob || snap.heads["main"] == "" {
		t.Errorf("snapshot heads %v manifests %v", snap.heads, snap.manifests)
	}
}

// The background size measurement asks git about lanes only in a repo that
// may have one: a lane-less repo is answered from its files, as it was
// before lanes, whether its refs are loose or packed.
func TestMayHaveLanes(t *testing.T) {
	root := t.TempDir()
	if err := repotest.Create(root, "acme", "maybe"); err != nil {
		t.Fatal(err)
	}
	bare := repotest.Path(root, "acme", "maybe")
	ids := gittest.WriteCommits(t, bare, gittest.Commit{Ref: "refs/heads/main", Message: "one", Files: map[string]string{"a.txt": "a\n"}})
	if mayHaveLanes(bare) {
		t.Fatal("a repo with no lane may have lanes")
	}
	lane := refs.LaneStack(laneULID, "fix")
	bareGit(t, bare, "update-ref", lane.TipRef(), ids[0])
	if !mayHaveLanes(bare) {
		t.Fatal("a loose lane ref went unseen")
	}
	bareGit(t, bare, "pack-refs", "--all", "--prune")
	if !mayHaveLanes(bare) {
		t.Fatal("a packed lane ref went unseen")
	}
}
