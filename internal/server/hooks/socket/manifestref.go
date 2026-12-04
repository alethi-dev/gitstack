package socket

import (
	"context"
	"errors"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Server-side rewrites of a branch's manifest ref go through the
// primitives in this file rather than calling refs.UpdateRef or raw `git
// update-ref` directly, so every one records the manifest it wrote (rule 7
// of docs/design/2026-10-20-review-data-in-postgres.md: server manifest
// writes record themselves): the server wrote the matching records
// already, so when the records reflected the manifest the write replaced,
// they now reflect the new one (RecordServerManifest). Abandon alone
// writes a patchset after its manifest, and records with
// RewriteManifestRefUnrecorded and RecordServerManifest after that write.
//
// The caller must hold the repo's write lock (repolock.Acquire, bare its
// Dir). A push holds the same lease from its pre-receive until its
// receive-pack exits, so no rewrite comes between a push's hooks.

// ErrManifestContention reports that RewriteManifestRef refused a rewrite
// because the branch's manifest ref no longer matches the caller's
// expectedOld: a concurrent write landed between the caller's read and the
// CAS. The rewrite was built from a stale manifest and nothing was
// mutated; the caller should re-read the ref and retry (or surface a
// retriable error).
var ErrManifestContention = errors.New("manifest contention: the branch manifest moved concurrently")

// RewriteManifestRef CAS-advances branch's manifest ref from expectedOld to
// newBlob. An empty expectedOld asserts the ref does not exist yet
// (creation case), matching refs.UpdateRef. It records the new manifest
// through h (see above). Caller must hold the repo's write lock
// (repolock.Acquire) and h, not inside an Apply.
//
// The CAS refusing is classified as ErrManifestContention, discriminated
// from other update-ref failures by re-reading the ref: contention iff the
// current value (absent counts as empty, so a concurrent creation racing
// an empty expectedOld qualifies) differs from expectedOld. Failures with
// the ref still at expectedOld (ref-file lock contention, permissions), or
// where the re-read itself fails (repo gone), are returned unclassified.
func RewriteManifestRef(ctx context.Context, h *store.Handle, bare, branch, newBlob, expectedOld string) error {
	if err := RewriteManifestRefUnrecorded(ctx, bare, branch, newBlob, expectedOld); err != nil {
		return err
	}
	RecordServerManifest(ctx, h, bare, branch, expectedOld, newBlob)
	return nil
}

// RewriteManifestRefUnrecorded is RewriteManifestRef without the recording,
// for the one operation that writes a patchset after its manifest
// (abandon's absorbed patchset): it calls RecordServerManifest itself once
// that patchset is written, so a crash between the two leaves the branch
// owing a catch-up that records the patchset, rather than a recorded
// manifest ahead of its records.
func RewriteManifestRefUnrecorded(ctx context.Context, bare, branch, newBlob, expectedOld string) error {
	ref, err := refs.ManifestRef(branch)
	if err != nil {
		return err
	}
	if err := refs.UpdateRef(ctx, bare, ref, newBlob, expectedOld); err != nil {
		// Re-read to discriminate a CAS refusal from other failures. The
		// stderr-based refs.ErrNonFastForward sentinel is not enough on its
		// own: git's "cannot lock ref" phrasing covers both an old-oid
		// mismatch and ref-file lock contention, and only the former proves
		// the manifest moved. The current disk value is authoritative either
		// way: if it differs from expectedOld the caller's read is stale and
		// re-read + retry is the remedy, regardless of how update-ref phrased
		// the failure.
		cur, rerr := refs.ReadTip(ctx, bare, ref)
		if errors.Is(rerr, refs.ErrNoSuchRef) {
			cur, rerr = "", nil
		}
		if rerr == nil && cur != expectedOld {
			return fmt.Errorf("branch %s: manifest ref is at %s but rewrite expects %s: %w",
				branch, describeBlob(cur), describeBlob(expectedOld), ErrManifestContention)
		}
		return err
	}
	return nil
}

// describeBlob renders a manifest blob OID for an error message, spelling out
// the empty value ("" = ref absent / must-not-exist in the CAS convention).
func describeBlob(oid string) string {
	if oid == "" {
		return "(absent)"
	}
	return oid
}

// ForceRewriteManifestRef points branch's manifest ref at newBlob
// unconditionally (no CAS). Reserved for reconcile paths that re-derive the manifest from an
// external source of truth on every pass (e.g. the GitHub PR sync). It
// records the new manifest through h, from the manifest it replaced.
// Caller must hold the repo's write lock (repolock.Acquire) and h, not
// inside an Apply.
func ForceRewriteManifestRef(ctx context.Context, h *store.Handle, bare, branch, newBlob string) error {
	ref, err := refs.ManifestRef(branch)
	if err != nil {
		return err
	}
	before, err := manifestBefore(ctx, h, bare, ref)
	if err != nil {
		return err
	}
	if err := refs.ForceUpdateRef(ctx, bare, ref, newBlob); err != nil {
		return err
	}
	RecordServerManifest(ctx, h, bare, branch, before, newBlob)
	return nil
}

// DeleteManifestRef removes branch's manifest ref (an absent ref is a
// no-op). It clears the
// recorded manifest through h when that was the deleted one. Caller must
// hold the repo's write lock (repolock.Acquire) and h, not inside an
// Apply.
func DeleteManifestRef(ctx context.Context, h *store.Handle, bare, branch string) error {
	ref, err := refs.ManifestRef(branch)
	if err != nil {
		return err
	}
	before, err := manifestBefore(ctx, h, bare, ref)
	if err != nil {
		return err
	}
	if err := refs.DeleteRef(ctx, bare, ref); err != nil {
		return err
	}
	if before != "" {
		RecordServerManifest(ctx, h, bare, branch, before, "")
	}
	return nil
}

// manifestBefore is the blob the manifest ref holds before a write that
// does not compare it, for the recording: "" when there is none, and
// nothing read (no git) with no handle, which records nothing.
func manifestBefore(ctx context.Context, h *store.Handle, bare, ref string) (string, error) {
	if h == nil {
		return "", nil
	}
	return refTipIfAny(ctx, bare, ref)
}
