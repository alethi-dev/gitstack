package aggregate

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// appendOps appends rows as one bundle to authorULID's op log on reviewID,
// through the review store.
func appendOps(t *testing.T, bare, reviewID, authorULID string, rows []map[string]any) {
	t.Helper()
	var raw []json.RawMessage
	for _, o := range rows {
		o["author"] = authorULID
		if _, ok := o["op_id"]; !ok {
			id, _ := ulid.New()
			o["op_id"] = id
		}
		if _, ok := o["created_at"]; !ok {
			o["created_at"] = time.Now().UTC().Format(time.RFC3339)
		}
		b, _ := json.Marshal(o)
		raw = append(raw, b)
	}
	ctx := context.Background()
	if err := store.Apply(ctx, storetest.MustOpen(t, bare), func(w store.Writer) error {
		return w.AppendOps(ctx, store.OpBundle{
			ReviewID: reviewID, AuthorULID: authorULID, Ops: raw, At: time.Now(), Message: "test bundle",
		})
	}); err != nil {
		t.Fatal(err)
	}
}

// writeBranchManifest points refs/heads/<branch> at an empty commit (so
// loadBranchManifest's branch-exists check passes) and writes the manifest
// blob ref listing reviewIDs in stack order.
func writeBranchManifest(t *testing.T, bare, branch string, reviewIDs []string) {
	t.Helper()
	git := func(stdin string, args ...string) string {
		cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
		cmd.Stdin = strings.NewReader(stdin)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	tree := git("", "mktree")
	commit := git("", "commit-tree", tree, "-m", "seed")
	git("", "update-ref", "refs/heads/"+branch, commit)

	m := &manifest.Manifest{Branch: branch, BranchTip: commit}
	for _, id := range reviewIDs {
		m.Reviews = append(m.Reviews, manifest.ManifestRow{ReviewID: id, TipSHA: commit})
	}
	blob, err := manifest.MarshalBlob(m)
	if err != nil {
		t.Fatal(err)
	}
	blobSHA, err := refs.HashObject(context.Background(), bare, blob)
	if err != nil {
		t.Fatal(err)
	}
	mRef, err := refs.ManifestRef(branch)
	if err != nil {
		t.Fatal(err)
	}
	git("", "update-ref", mRef, blobSHA)
}

func saveOpenReview(t *testing.T, bare, reviewID, title, authorULID string, pos int) {
	t.Helper()
	if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: reviewID, Repo: "tester/demo",
		BranchName: "feat", BaseBranch: "main",
		PositionInStack: pos, Status: store.StatusOpen,
		DefaultMergeKind: "squash",
		CreatedAt:        "2026-05-22T11:00:00Z",
		AuthorULID:       authorULID,
		Title:            title,
	}, ""); err != nil {
		t.Fatal(err)
	}
}

// The aggregate for one review carries thread roots from its manifest-listed
// open siblings — slim rows in manifest order, replies folded into their
// root, resolution (incl. auto-unresolve) applied — so the UI can render a
// stack-wide comment rail. Off-manifest siblings are excluded: their refs
// are outside the ETag's inputs, so including them could serve stale rows.
func TestGetReviewCollectsStackThreads(t *testing.T) {
	resetReviewAggregateCacheForTests()
	deps, uid := newDeps(t)
	bare := repotest.Path(deps.RepoRoot, "tester", "demo")

	saveOpenReview(t, bare, "R2", "second slice", uid, 2)
	saveOpenReview(t, bare, "R3", "third slice", uid, 3)
	saveOpenReview(t, bare, "R9", "off manifest", uid, 0)
	writeBranchManifest(t, bare, "feat", []string{"R1", "R2", "R3"})

	rootA, _ := ulid.New()
	rootB, _ := ulid.New()
	reply, _ := ulid.New()
	appendOps(t, bare, "R2", uid, []map[string]any{
		{"op": "comment_created", "comment_id": rootA, "body": "root-a", "anchor": ops.Anchor{Kind: ops.AnchorReview}, "created_at": "2026-05-23T10:00:00Z"},
		{"op": "comment_created", "comment_id": rootB, "body": "root-b", "anchor": ops.Anchor{Kind: ops.AnchorReview}, "created_at": "2026-05-23T11:00:00Z"},
		{"op": "comment_created", "comment_id": reply, "parent_id": rootA, "body": "reply", "anchor": ops.Anchor{Kind: ops.AnchorReview}, "created_at": "2026-05-23T12:00:00Z"},
		{"op": "thread_resolved", "thread_id": rootB, "created_at": "2026-05-23T13:00:00Z"},
	})
	// R3's root is CREATED earlier than R2's rows but must sort after them
	// (manifest order beats creation time); it is resolved and then replied
	// to, so auto-unresolve flips it back to unresolved.
	rootC, _ := ulid.New()
	replyC, _ := ulid.New()
	appendOps(t, bare, "R3", uid, []map[string]any{
		{"op": "comment_created", "comment_id": rootC, "body": "root-c", "anchor": ops.Anchor{Kind: ops.AnchorReview}, "created_at": "2026-05-23T09:00:00Z"},
		{"op": "thread_resolved", "thread_id": rootC, "created_at": "2026-05-23T09:30:00Z"},
		{"op": "comment_created", "comment_id": replyC, "parent_id": rootC, "body": "still?", "anchor": ops.Anchor{Kind: ops.AnchorReview}, "created_at": "2026-05-23T09:45:00Z"},
	})
	rootX, _ := ulid.New()
	appendOps(t, bare, "R9", uid, []map[string]any{
		{"op": "comment_created", "comment_id": rootX, "body": "off-manifest", "anchor": ops.Anchor{Kind: ops.AnchorReview}, "created_at": "2026-05-23T08:00:00Z"},
	})

	agg, _, err := GetReview(context.Background(), deps, "tester", "demo", "R1", "", "", uid)
	if err != nil {
		t.Fatalf("GetReview: %v", err)
	}
	if len(agg.StackThreads) != 3 {
		t.Fatalf("len(StackThreads) = %d; want 3 (manifest siblings' roots only): %#v", len(agg.StackThreads), agg.StackThreads)
	}
	for i, want := range []struct {
		commentID, reviewID, title string
		resolved                   bool
	}{
		{rootA, "R2", "second slice", false},
		{rootB, "R2", "second slice", true},
		{rootC, "R3", "third slice", false}, // auto-unresolved by the later reply
	} {
		got := agg.StackThreads[i]
		if got.CommentID != want.commentID || got.ReviewID != want.reviewID ||
			got.ReviewTitle != want.title || got.Resolved != want.resolved {
			t.Errorf("row %d = %+v; want %+v", i, got, want)
		}
		if got.Author.Handle != "tester" {
			t.Errorf("row %d Author = %+v; want resolved identity", i, got.Author)
		}
	}

	// The sibling's own aggregate must not list its own threads as stack rows.
	resetReviewAggregateCacheForTests()
	agg2, _, err := GetReview(context.Background(), deps, "tester", "demo", "R2", "", "", uid)
	if err != nil {
		t.Fatalf("GetReview R2: %v", err)
	}
	for _, st := range agg2.StackThreads {
		if st.ReviewID == "R2" {
			t.Errorf("R2 aggregate lists its own thread: %+v", st)
		}
	}
}

// Retitling a sibling must move the review's ETag: StackThreads carries the
// sibling's title, so a stable ETag would serve the old title from cache.
func TestReviewETagMovesOnSiblingRetitle(t *testing.T) {
	resetReviewAggregateCacheForTests()
	deps, uid := newDeps(t)
	bare := repotest.Path(deps.RepoRoot, "tester", "demo")

	saveOpenReview(t, bare, "R2", "before", uid, 2)
	writeBranchManifest(t, bare, "feat", []string{"R1", "R2"})

	ctx := context.Background()
	_, etag1, err := GetReview(ctx, deps, "tester", "demo", "R1", "", "", uid)
	if err != nil {
		t.Fatal(err)
	}

	sib, sibBlob, err := storetest.LoadReview(ctx, bare, "R2")
	if err != nil {
		t.Fatal(err)
	}
	sib.Title = "after"
	if _, err := storetest.SaveReview(ctx, bare, sib, sibBlob); err != nil {
		t.Fatal(err)
	}

	_, etag2, err := GetReview(ctx, deps, "tester", "demo", "R1", "", "", uid)
	if err != nil {
		t.Fatal(err)
	}
	if etag1 == etag2 {
		t.Fatalf("ETag unchanged across sibling retitle: %s", etag1)
	}
}
