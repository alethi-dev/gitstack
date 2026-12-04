package socket

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// preReceive drives the pre-receive handler the way hookcli does and returns
// the decoded response.
func preReceive(t *testing.T, srv *server, bare string, updates []Update) Response {
	t.Helper()
	return hookCall(t, srv, "pre-receive", Request{RepoPath: bare, Updates: updates})
}

// postReceive drives the post-receive handler the way hookcli does, with the
// same update lines pre-receive saw, and returns the decoded response.
func postReceive(t *testing.T, srv *server, bare string, updates []Update) Response {
	t.Helper()
	return hookCall(t, srv, "post-receive", Request{RepoPath: bare, Updates: updates})
}

func hookCall(t *testing.T, srv *server, kind string, req Request) Response {
	t.Helper()
	body, err := json.Marshal(withPushToken(t, kind, withRepoEnv(req)))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/hooks/"+kind, bytes.NewReader(body))
	switch kind {
	case "pre-receive":
		srv.handlePreReceive(rec, r)
	case "post-receive":
		srv.handlePostReceive(rec, r)
	default:
		t.Fatalf("unknown hook kind %q", kind)
	}
	var res Response
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("parse response: %v\n%s", err, rec.Body.String())
	}
	return res
}

// pushThroughHooks runs a push the way receive-pack sequences it: pre-receive,
// then (on accept) the ref commit, then post-receive. It returns the
// pre-receive response when that rejected, else the post-receive response.
func pushThroughHooks(t *testing.T, srv *server, bare string, updates []Update) Response {
	t.Helper()
	res := preReceive(t, srv, bare, updates)
	if res.ExitCode != 0 {
		return res
	}
	applyUpdateRefs(t, bare, updates)
	return postReceive(t, srv, bare, updates)
}

// applyUpdateRefs commits the ref updates the way receive-pack does between
// the two hooks: each ref moves to New, and a zero New deletes it.
func applyUpdateRefs(t *testing.T, bare string, updates []Update) {
	t.Helper()
	for _, u := range updates {
		if u.New == zeroSHA {
			gitBareForHookTest(t, bare, "update-ref", "-d", u.Ref)
		} else {
			gitBareForHookTest(t, bare, "update-ref", u.Ref, u.New)
		}
	}
}

// TestAbandonedRowReinstatementRejected is the regression test for issue
// #167 part 2: after a server-side abandon rewrites only the manifest (the
// branch ref is untouched), an unsynced client re-pushing its pre-abandon
// stack passes the branch lease (tip unchanged) and receive-pack's
// advertisement-echo CAS (raw-force manifest refspec). Without content-level
// validation the
// push silently reinstates the abandoned review's manifest row while the
// store still says abandoned. It must instead be rejected with an actionable
// error, and a synced client's follow-up push must go through.
func TestAbandonedRowReinstatementRejected(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	b := tr.commit("b.txt", "b")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")

	srv := newServer(&config.Config{RepoRoot: t.TempDir()}, nil)
	const mRef = "refs/gitstack/branches/feature/manifest"

	// Push 1: initial 2-review stack through both hooks. The catch-up
	// auto-creates both records as open.
	m1 := &manifest.Manifest{
		Branch:    "feature",
		BranchTip: b,
		Reviews: []manifest.ManifestRow{
			{ReviewID: "R1", TipSHA: a},
			{ReviewID: "R2", TipSHA: b},
		},
	}
	blob1 := tr.hashManifestBlob(m1)
	res := pushThroughHooks(t, srv, tr.bare, []Update{
		{Old: zeroSHA, New: b, Ref: "refs/heads/feature"},
		{Old: zeroSHA, New: blob1, Ref: mRef},
	})
	if res.ExitCode != 0 {
		t.Fatalf("initial push rejected: exit %d, stderr %q", res.ExitCode, res.Stderr)
	}
	rec, _, err := storetest.LoadReview(context.Background(), tr.bare, "R1")
	if err != nil {
		t.Fatal(err)
	}
	patchsetsBefore := len(rec.Patchsets)

	// Server-side abandon of R1: mark the store, rewrite the manifest to
	// R2-only via the primitive.
	if err := storetest.Mutate(context.Background(), tr.bare, "R1", func(rec *store.Review) error {
		rec.Status = store.StatusAbandoned
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m2 := &manifest.Manifest{
		Branch:    "feature",
		BranchTip: b,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R2", TipSHA: b}},
	}
	blob2 := tr.hashManifestBlob(m2)
	if err := RewriteManifestRef(context.Background(), storetest.MustOpen(t, tr.bare), tr.bare, "feature", blob2, blob1); err != nil {
		t.Fatalf("RewriteManifestRef: %v", err)
	}

	// Push 2: the unsynced client re-pushes its pre-abandon manifest. The
	// branch tip is unchanged so git sends only the manifest update, and its
	// Old echoes the current advertisement (blob2) — every ref-level check
	// passes. Content-level validation must reject it.
	res = preReceive(t, srv, tr.bare, []Update{
		{Old: blob2, New: blob1, Ref: mRef},
	})
	if res.ExitCode == 0 {
		t.Fatalf("pre-abandon re-push accepted: stdout %q", res.Stdout)
	}
	for _, want := range []string{"R1", "abandoned", "gs sync"} {
		if !strings.Contains(res.Stderr, want) {
			t.Errorf("stderr %q does not mention %q", res.Stderr, want)
		}
	}
	// No phantom patchset was appended to the abandoned review.
	rec, _, err = storetest.LoadReview(context.Background(), tr.bare, "R1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Patchsets) != patchsetsBefore {
		t.Errorf("R1 patchsets = %d after rejected push, want %d", len(rec.Patchsets), patchsetsBefore)
	}

	// Push 3: a synced client amends R2. Its manifest has no abandoned row
	// and its Old is the on-disk blob2: it must be unaffected by the
	// rejection above.
	c := tr.commit("c.txt", "c")
	tr.pushBranch("feature", "refs/heads/feature")
	m3 := &manifest.Manifest{
		Branch:    "feature",
		BranchTip: c,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R2", TipSHA: c}},
	}
	blob3 := tr.hashManifestBlob(m3)
	res = preReceive(t, srv, tr.bare, []Update{
		{Old: b, New: c, Ref: "refs/heads/feature"},
		{Old: blob2, New: blob3, Ref: mRef},
	})
	if res.ExitCode != 0 {
		t.Fatalf("synced post-abandon push rejected: exit %d, stderr %q", res.ExitCode, res.Stderr)
	}
}

// TestRewriteManifestRefClassifiesDiskCASRefusal pins the manifest-rewrite
// race (issue #167): a concurrent write lands on disk between the caller's
// read and the rewrite, so the on-disk old-oid CAS refuses. That refusal must classify as
// ErrManifestContention (so the HTTP call sites map it to a retriable 409
// instead of a 500) and leave the on-disk ref at the concurrent writer's
// value. The empty-expectedOld creation case racing a concurrent creation is
// the same contention and must classify too.
func TestRewriteManifestRefClassifiesDiskCASRefusal(t *testing.T) {
	tr := newTestRepo(t)
	ctx := context.Background()
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")

	const mRef = "refs/gitstack/branches/feature/manifest"
	m1 := &manifest.Manifest{
		Branch:    "feature",
		BranchTip: a,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}},
	}
	blob1 := tr.hashManifestBlob(m1)
	tr.updateRef(mRef, blob1)

	// The caller reads blob1 and starts building its rewrite; a concurrent
	// receive-pack write moves the ref to blob2 in the gap. The disk CAS is
	// the guard.
	m2 := &manifest.Manifest{
		Branch:    "feature",
		BranchTip: a,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}, {ReviewID: "R2", TipSHA: a}},
	}
	blob2 := tr.hashManifestBlob(m2)
	tr.updateRef(mRef, blob2)

	m3 := &manifest.Manifest{Branch: "feature", BranchTip: "", Reviews: nil}
	blob3 := tr.hashManifestBlob(m3)
	err := RewriteManifestRef(ctx, storetest.MustOpen(t, tr.bare), tr.bare, "feature", blob3, blob1)
	if !errors.Is(err, ErrManifestContention) {
		t.Fatalf("RewriteManifestRef with stale expectedOld = %v, want ErrManifestContention", err)
	}
	if got := gitBareForHookTest(t, tr.bare, "rev-parse", mRef); got != blob2 {
		t.Errorf("on-disk manifest ref = %s after refused rewrite, want %s (untouched)", got, blob2)
	}

	// Creation case: expectedOld "" asserts the ref must not exist, but a
	// concurrent creation beat us to it — same contention, same classification.
	err = RewriteManifestRef(ctx, storetest.MustOpen(t, tr.bare), tr.bare, "feature", blob3, "")
	if !errors.Is(err, ErrManifestContention) {
		t.Fatalf("RewriteManifestRef with empty expectedOld over existing ref = %v, want ErrManifestContention", err)
	}
	if got := gitBareForHookTest(t, tr.bare, "rev-parse", mRef); got != blob2 {
		t.Errorf("on-disk manifest ref = %s after refused creation, want %s (untouched)", got, blob2)
	}

	// The remedy works: re-read (blob2) and retry succeeds.
	if err := RewriteManifestRef(ctx, storetest.MustOpen(t, tr.bare), tr.bare, "feature", blob3, blob2); err != nil {
		t.Fatalf("retry with re-read expectedOld: %v", err)
	}
	if got := gitBareForHookTest(t, tr.bare, "rev-parse", mRef); got != blob3 {
		t.Errorf("on-disk manifest ref = %s after retry, want %s", got, blob3)
	}
}

// TestRewriteManifestRefDoesNotClassifyLockContention pins the discriminator's
// negative half: an update-ref failure with the ref STILL at expectedOld must
// surface unclassified, not as ErrManifestContention. A stale ref-file lock is
// the canonical such failure — and refs.UpdateRef's stderr match turns it into
// the same refs.ErrNonFastForward sentinel as a real old-oid mismatch, so a
// refactor to 'errors.Is(err, refs.ErrNonFastForward) -> contention' would
// misclassify exactly this case; the ErrNonFastForward assertion below proves
// this input is that conflated one.
func TestRewriteManifestRefDoesNotClassifyLockContention(t *testing.T) {
	tr := newTestRepo(t)
	ctx := context.Background()
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")

	const mRef = "refs/gitstack/branches/feature/manifest"
	m1 := &manifest.Manifest{
		Branch:    "feature",
		BranchTip: a,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}},
	}
	blob1 := tr.hashManifestBlob(m1)
	tr.updateRef(mRef, blob1)

	// Plant a stale lock at the loose-ref path (update-ref creates its lock
	// there even for packed refs); the ref itself stays at blob1 = expectedOld.
	lock := filepath.Join(tr.bare, "refs", "gitstack", "branches", "feature", "manifest.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(lock) })

	m2 := &manifest.Manifest{Branch: "feature", BranchTip: "", Reviews: nil}
	blob2 := tr.hashManifestBlob(m2)
	err := RewriteManifestRef(ctx, storetest.MustOpen(t, tr.bare), tr.bare, "feature", blob2, blob1)
	if err == nil {
		t.Fatal("RewriteManifestRef succeeded through a held ref lock; want error")
	}
	if !errors.Is(err, refs.ErrNonFastForward) {
		t.Fatalf("lock-contention error = %v, want refs.ErrNonFastForward (the conflated sentinel)", err)
	}
	if errors.Is(err, ErrManifestContention) {
		t.Fatalf("lock-contention error = %v; must NOT classify as ErrManifestContention", err)
	}
	if got := gitBareForHookTest(t, tr.bare, "rev-parse", mRef); got != blob1 {
		t.Errorf("on-disk manifest ref = %s, want %s (unmoved)", got, blob1)
	}
}

// TestDeleteManifestRef pins that the delete primitive removes the
// branch's manifest ref, after a force rewrite wrote it, and is a no-op on
// a ref that never existed.
func TestDeleteManifestRef(t *testing.T) {
	tr := newTestRepo(t)
	ctx := context.Background()
	blob := tr.hashManifestBlob(&manifest.Manifest{Branch: "feature"})
	if err := ForceRewriteManifestRef(ctx, storetest.MustOpen(t, tr.bare), tr.bare, "feature", blob); err != nil {
		t.Fatalf("ForceRewriteManifestRef: %v", err)
	}
	if !tr.refExists("refs/gitstack/branches/feature/manifest") {
		t.Fatal("no manifest ref after ForceRewriteManifestRef")
	}
	if err := DeleteManifestRef(ctx, storetest.MustOpen(t, tr.bare), tr.bare, "feature"); err != nil {
		t.Fatalf("DeleteManifestRef: %v", err)
	}
	if tr.refExists("refs/gitstack/branches/feature/manifest") {
		t.Error("manifest ref still exists after DeleteManifestRef")
	}
	// Deleting a manifest ref that never existed is a no-op, not an error
	// (the eject path calls it best-effort on branches without manifests).
	if err := DeleteManifestRef(ctx, storetest.MustOpen(t, tr.bare), tr.bare, "never-pushed"); err != nil {
		t.Fatalf("DeleteManifestRef on absent ref: %v", err)
	}
}
