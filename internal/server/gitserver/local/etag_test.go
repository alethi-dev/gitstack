package local

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestSnapshotETagInputs pins what the review page ETag hashes: the
// review's record version and op version (v<n> versions), each sibling's
// op and record versions, the manifest blob and the base branch's
// .gitstack tree.
func TestSnapshotETagInputs(t *testing.T) {
	s, fx, _ := newReviewFixture(t)
	ctx := context.Background()
	snap, err := s.Snapshot(ctx, gitserver.SnapshotRequest{Repo: fixtureRepo, ReviewID: "R1", BaseBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}

	h := storetest.MustOpen(t, fx.Bare)
	records, err := h.ReviewVersions(ctx, []string{"R1", "R2"})
	if err != nil {
		t.Fatal(err)
	}
	opVersions, err := h.OpVersions(ctx, []string{"R1", "R2"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"R1", "R2"} {
		if !strings.HasPrefix(records[id], "v") || !strings.HasPrefix(opVersions[id], "v") {
			t.Errorf("%s versions %q and %q; want v<n>", id, records[id], opVersions[id])
		}
	}
	manifest := gitTestOut(t, coreDir(t, fx.Bare), "rev-parse", "refs/gitstack/branches/stack/manifest")
	policy := gitTestOut(t, coreDir(t, fx.Bare), "rev-parse", "main:.gitstack")
	if want := reviewETagOf(records["R1"], opVersions["R1"], []sibling{{"R2", records["R2"], opVersions["R2"]}}, manifest, policy); snap.ETag != want {
		t.Errorf("ETag %s; want %s", snap.ETag, want)
	}

	// An op on the review or on a sibling moves it; nothing else
	// does.
	etag := func() string {
		t.Helper()
		snap, err := s.Snapshot(ctx, gitserver.SnapshotRequest{Repo: fixtureRepo, ReviewID: "R1", BaseBranch: "main"})
		if err != nil {
			t.Fatal(err)
		}
		return snap.ETag
	}
	if etag() != snap.ETag {
		t.Fatal("ETag moved on a read")
	}
	before := snap.ETag
	for i, id := range []string{"R1", "R2"} {
		op, _ := json.Marshal(map[string]any{"op": "comment_created", "op_id": fmt.Sprintf("01HY00000000000000000000E%d", i),
			"comment_id": fmt.Sprintf("01HZ00000000000000000000E%d", i), "author": reviewfixture.Writer,
			"body": "more", "created_at": "2026-05-20T11:00:00Z", "anchor": map[string]any{"kind": "review"}})
		if err := store.Apply(ctx, h, func(w store.Writer) error {
			return w.AppendOps(ctx, store.OpBundle{ReviewID: id, AuthorULID: reviewfixture.Writer, Ops: []json.RawMessage{op},
				At: time.Date(2026, 5, 20, 11, 0, i, 0, time.UTC), Message: "more"})
		}); err != nil {
			t.Fatal(err)
		}
		after := etag()
		if after == before {
			t.Errorf("ETag unchanged across a comment on %s", id)
		}
		before = after
	}
}

// sibling is one other review of the stack, as the ETag hashes it.
type sibling struct{ id, record, ops string }

// reviewETagOf is the review page ETag's hash, written out from its
// inputs: the bytes a client's If-None-Match was made of.
func reviewETagOf(record, ops string, siblings []sibling, manifest, policy string) string {
	sum := sha256.New()
	fmt.Fprintf(sum, "meta:%s\n", record)
	writeLines := func(label, version string) {
		if version == "" {
			return
		}
		for _, line := range strings.Split(version, "\n") {
			fmt.Fprintf(sum, "%s%s\n", label, line)
		}
	}
	writeLines("user:", ops)
	for _, s := range siblings {
		writeLines("stack-user:", s.ops)
		fmt.Fprintf(sum, "stack-meta:%s %s\n", s.id, s.record)
	}
	fmt.Fprintf(sum, "manifest:%s\n", manifest)
	fmt.Fprintf(sum, "ready:%s\n", "") // the fixture's stack has no ready line
	fmt.Fprintf(sum, "policy:%s", policy)
	return `"` + hex.EncodeToString(sum.Sum(nil)[:16]) + `"`
}

// gitTestOut runs git in bare and returns its trimmed output.
func gitTestOut(t *testing.T, bare string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"--git-dir", bare}, args...)...).Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// TestFingerprintsFollowRecordsNotOps pins the Reads table's fingerprints:
// the repo facts' and the review index's move on a record
// write and stay on a comment, which only the review page ETag sees.
func TestFingerprintsFollowRecordsNotOps(t *testing.T) {
	s, fx, _ := newReviewFixture(t)
	ctx := context.Background()
	prints := func() (facts, index string) {
		t.Helper()
		f, err := s.RepoFacts(ctx, []gitserver.RepoFactsRequest{{Repo: fixtureRepo, BaseBranch: "main"}})
		if err != nil || f[0].Err != nil {
			t.Fatalf("facts: %v, %v", err, f[0].Err)
		}
		idx, err := s.ReviewIndex(ctx, fixtureRepo, "", "")
		if err != nil {
			t.Fatal(err)
		}
		return f[0].Fingerprint, idx.Fingerprint
	}
	facts, index := prints()
	h := storetest.MustOpen(t, fx.Bare)
	op, _ := json.Marshal(map[string]any{"op": "comment_created", "op_id": "01HY00000000000000000000F1",
		"comment_id": "01HZ00000000000000000000F1", "author": reviewfixture.Writer,
		"body": "a comment", "created_at": "2026-05-20T11:00:00Z", "anchor": map[string]any{"kind": "review"}})
	if err := store.Apply(ctx, h, func(w store.Writer) error {
		return w.AppendOps(ctx, store.OpBundle{ReviewID: "R1", AuthorULID: reviewfixture.Writer, Ops: []json.RawMessage{op},
			At: time.Date(2026, 5, 20, 11, 0, 0, 0, time.UTC), Message: "comment"})
	}); err != nil {
		t.Fatal(err)
	}
	if f, i := prints(); f != facts || i != index {
		t.Errorf("a comment moved the fingerprints: facts %v, index %v", f != facts, i != index)
	}
	rec, version, err := h.LoadReview(ctx, "R2")
	if err != nil {
		t.Fatal(err)
	}
	rec.Title = "lib: add (retitled)"
	if _, err := store.SaveReview(ctx, h, rec, version); err != nil {
		t.Fatal(err)
	}
	if f, i := prints(); f == facts || i == index {
		t.Errorf("a record write left a fingerprint: facts moved %v, index moved %v", f != facts, i != index)
	}
}
