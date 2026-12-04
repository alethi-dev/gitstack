package socket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/redact"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// SkipPush is the operator's way out for a branch whose catch-up keeps
// failing (docs/design/2026-10-20-review-data-in-postgres.md, A push,
// "skip-push force-records"). Stamping the recorded manifest alone would
// leave the records behind the manifest, and a land plans from record tips,
// so it would land stale content without a word. Instead, for each manifest
// row whose tip differs from its review's latest patchset, it appends a
// patchset attributed to the system user, without classifying it:
// force_push, which resets the review's LGTMs as it should for content
// nobody classified, or initial for a review with no patchset (a record it
// creates, when the review has none). Then it sets the recorded manifest
// to the manifest ref, which also clears the branch's strikes. Pins first,
// then one unit of work, as a catch-up writes.
//
// A row whose slice git cannot read (a tip gc pruned after a long outage,
// say: the reason its catch-up failed) gets no patchset and is reported
// unreadable; it is recorded as the records have it, so landing that
// review is refused (records_behind) until it is pushed again, and the
// next push is classified against a tip git has. A manifest that cannot
// be read at all is recorded as a manifest with no rows, writing no
// patchset: the next push to the branch is then recorded from nothing.
//
// With dryRun it writes nothing and reports what it would write. The caller
// holds the repo's write lock (repolock.Acquire, bare its Dir) and h.
// repoDefault is the repo's default branch, repoQual its "ns/name".
func SkipPush(ctx context.Context, h *store.Handle, bare, branch, repoDefault, repoQual string, dryRun bool) (*gitserver.SkipPushReport, error) {
	rep := &gitserver.SkipPushReport{Branch: branch, DryRun: dryRun, Patchsets: []gitserver.SkippedPatchset{}}
	manifestRef, err := refs.ManifestRef(branch)
	if err != nil {
		return nil, err
	}
	blob, err := refTipIfAny(ctx, bare, manifestRef)
	if err != nil {
		return nil, err
	}
	if blob == "" {
		return nil, fmt.Errorf("branch %s has no manifest; nothing to record", branch)
	}
	rep.Manifest = blob
	recorded, err := h.RecordedBranch(ctx, branch)
	if err != nil {
		return nil, err
	}
	rep.Recorded, rep.Failures, rep.LastError = recorded.Manifest, recorded.Failures, recorded.Error

	body, err := catBlobEnv(ctx, bare, nil, blob)
	if err != nil {
		return nil, fmt.Errorf("read manifest %s: %w", blob, err)
	}
	var plans []*plannedPatchset
	baseBranch := repoDefault
	if baseBranch == "" {
		baseBranch = "main"
	}
	m, perr := parseManifest(body)
	if perr != nil {
		rep.Unreadable = perr.Error()
		body = []byte("null")
	} else {
		baseBranch = recordedStackBase(ctx, h, bare, branch, m, baseBranch)
		rows, err := skipPlans(ctx, h, bare, m, baseBranch)
		if err != nil {
			return nil, err
		}
		var unreadable []skipRow
		for _, r := range rows {
			sp := gitserver.SkippedPatchset{ReviewID: r.reviewID, ToTip: r.tip, FromTip: r.fromTip, Unreadable: r.unreadable}
			if p := r.plan; p != nil {
				sp.Num, sp.Kind, sp.Created = p.num, p.kind, p.stored == nil
				plans = append(plans, p)
			} else {
				unreadable = append(unreadable, r)
			}
			rep.Patchsets = append(rep.Patchsets, sp)
		}
		if len(unreadable) > 0 {
			if body, err = recordedWithout(m, unreadable); err != nil {
				return nil, err
			}
		}
	}
	if dryRun {
		return rep, nil
	}

	for _, p := range plans {
		if err := store.WritePatchsetPin(ctx, bare, p.reviewID, p.num, p.newRow.TipSHA); err != nil {
			return nil, fmt.Errorf("patchset pin %s/%d: %w", p.reviewID, p.num, err)
		}
	}
	err = store.Apply(ctx, h, func(w store.Writer) error {
		if err := w.RecordManifest(ctx, branch, recorded.Manifest, blob, body); err != nil {
			if errors.Is(err, store.ErrContention) {
				return fmt.Errorf("the branch was recorded while skip-push read it; run it again to see what is left: %w", err)
			}
			return err
		}
		if len(plans) == 0 {
			return nil
		}
		n, err := w.AllocatePushID(ctx)
		if err != nil {
			return fmt.Errorf("allocate push_id: %w", err)
		}
		pushID := fmt.Sprintf("P%d", n)
		for _, p := range inReviewOrder(plans) {
			rec, version, err := w.LoadReview(ctx, p.reviewID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("load review %s: %w", p.reviewID, err)
			}
			if version != p.storedVersion {
				return fmt.Errorf("%w: %s", errRecordsMoved, p.reviewID)
			}
			ps := newPatchset(rec, p, pushID, refs.SystemULID)
			if rec == nil {
				rec = autoCreatedReview(p, branch, baseBranch, refs.SystemULID, ps)
			} else {
				rec.Patchsets = append(rec.Patchsets, ps)
			}
			if repoQual != "" {
				rec.Repo = repoQual
			}
			if _, err := w.SaveReview(ctx, rec, version); err != nil {
				return fmt.Errorf("record patchset %s/%d: %w", p.reviewID, ps.Num, err)
			}
			if store.ResetsLGTMs(p.kind) {
				if err := withdrawLGTMs(ctx, w, p.reviewID); err != nil {
					return fmt.Errorf("lgtm reset %s: %w", p.reviewID, err)
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	rep.Written = true
	return rep, nil
}

// skipRow is what a skip-push does with one manifest row that its review's
// records are behind: a patchset (plan), or nothing, when git cannot read
// the row's slice (unreadable says why: a tip gc pruned after an outage,
// say), which is what wedged the branch's catch-up in the first place.
type skipRow struct {
	index      int
	reviewID   string
	tip        string
	fromTip    string
	plan       *plannedPatchset
	unreadable string
}

// skipPlans is what each row of m owes a skip-push, in manifest order:
// a patchset for every row whose tip is not its review's latest patchset
// tip, unclassified, unless git cannot read the row's slice.
func skipPlans(ctx context.Context, h *store.Handle, bare string, m *manifest.Manifest, baseBranch string) ([]skipRow, error) {
	var rows []skipRow
	for i, row := range m.Reviews {
		rec, version, err := h.LoadReview(ctx, row.ReviewID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("load review %s: %w", row.ReviewID, err)
		}
		if errors.Is(err, store.ErrNotFound) {
			rec, version = nil, ""
		}
		newRow := rowInManifest{ReviewID: row.ReviewID, TipSHA: row.TipSHA, BaseSHA: baseSHAFor(m, i)}
		kind := store.PatchsetKindInitial
		var oldRow rowInManifest
		hadOld := false
		sr := skipRow{index: i, reviewID: row.ReviewID, tip: row.TipSHA}
		if rec != nil && len(rec.Patchsets) > 0 {
			latest := rec.Patchsets[len(rec.Patchsets)-1]
			if latest.TipSHA == row.TipSHA {
				continue
			}
			kind = store.PatchsetKindForcePush
			oldRow = rowInManifest{ReviewID: row.ReviewID, TipSHA: latest.TipSHA, BaseSHA: latest.BaseSHA}
			hadOld = true
			sr.fromTip = latest.TipSHA
		}
		snap, err := snapshotSlice(ctx, bare, nil, baseBranch, newRow)
		if err != nil {
			sr.unreadable = redact.OneLine(err.Error(), 300)
			rows = append(rows, sr)
			continue
		}
		num, _ := nextPatchsetNum(rec)
		sr.plan = &plannedPatchset{
			index: i, reviewID: row.ReviewID, newRow: newRow, oldRow: oldRow, hadOld: hadOld, kind: kind,
			stored: rec, storedVersion: version, snap: snap, num: num,
		}
		rows = append(rows, sr)
	}
	return rows, nil
}

// recordedWithout is the manifest body a skip-push records when it writes
// no patchset for the unreadable rows: m with each such row as the records
// have it, at its review's latest patchset tip, or left out when the
// review has no patchset. The recorded body is what the records reflect,
// so the next push of such a review is classified against a tip git has,
// rather than wedging on the unreadable one again.
func recordedWithout(m *manifest.Manifest, unreadable []skipRow) ([]byte, error) {
	at := make(map[int]skipRow, len(unreadable))
	for _, r := range unreadable {
		at[r.index] = r
	}
	out := *m
	out.Reviews = nil
	for i, row := range m.Reviews {
		if r, ok := at[i]; ok {
			if r.fromTip == "" {
				continue
			}
			row.TipSHA = r.fromTip
		}
		out.Reviews = append(out.Reviews, row)
	}
	return json.Marshal(&out)
}
