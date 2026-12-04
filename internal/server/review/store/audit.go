package store

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// AuditFinding kinds. Each names a different reason a meta ref cannot be
// read as a review, so an operator can tell a planted option-shaped record
// (validation) from a body that is not a review at all (decode).
const (
	// AuditKindDecode: the blob is not a Review JSON document (parse error,
	// unknown fields).
	AuditKindDecode = "decode"
	// AuditKindValidation: the blob decodes but fails validateReview, the
	// same rule LoadReview and ListReviews enforce.
	AuditKindValidation = "validation"
	// AuditKindPin: a patchset pin, or a patchset row on an otherwise valid
	// record, names a tip object the repository does not have (issue #263).
	// The record loads, so nothing else reports it, but the pin refuses
	// every push to the repository and the row breaks the review's
	// historical patchset views. See FindDanglingPatchsets.
	AuditKindPin = "pin"
)

// Drift kinds (AuditReport.Drift): where a repo has its records and git
// out of step. Records and pins, manifests and counters are written in two
// stores (Postgres and git), one after the other, so a crash or a restore
// between the two leaves them apart.
const (
	// AuditKindUnpinned: a patchset row on a record that loads has no pin
	// ref, or a pin at another commit, so nothing keeps its tip reachable
	// once the branch moves on.
	AuditKindUnpinned = "unpinned"
	// AuditKindManifest: a live branch's manifest and the records disagree:
	// a row naming a review with no record or with another branch, an open
	// review whose latest patchset is not the row's tip, an open review on
	// the branch the manifest does not list (a #301 stray), or a manifest
	// that does not parse. An open review with no patchset (a carve not yet
	// pushed) is not one.
	AuditKindManifest = "manifest"
	// AuditKindCatchUp: a live branch's records do not reflect its manifest
	// (its recorded manifest is another blob, or none), on two reads: a
	// push is owed a catch-up, which the next push, operation or the minute
	// job runs.
	AuditKindCatchUp = "catch_up"
	// AuditKindOrphanPin: a patchset pin of a review that has no record,
	// and that no manifest owed a catch-up lists.
	AuditKindOrphanPin = "orphan_pin"
	// AuditKindCounter: a patchset pin or a manifest row names a review
	// number the review counter would hand out again.
	AuditKindCounter = "counter"
)

// AuditFinding is one record the store would refuse to load, or (Kind
// AuditKindPin) one patchset whose tip object is missing, or one drift
// between the records and git (AuditReport.Drift).
type AuditFinding struct {
	ReviewID string `json:"review_id"`
	// Ref is "" for a record finding, for a pin or unpinned finding the
	// pin ref ("" when only the record row remains), for a manifest or
	// catch-up finding the manifest ref.
	Ref string `json:"ref"`
	// BlobSHA is the record's version for a record finding; for a pin
	// finding the missing tip, for a manifest or catch-up finding the
	// manifest blob.
	BlobSHA string `json:"blob_sha"`
	Kind    string `json:"kind"`
	Error   string `json:"error"`
	// Branch is the branch of a manifest or catch-up finding.
	Branch string `json:"branch,omitempty"`
	// Patchset is the patchset number of a pin finding; 0 otherwise.
	Patchset int `json:"patchset,omitempty"`
	// HasRow reports, for a pin finding, whether the record still lists the
	// patchset.
	HasRow bool `json:"has_row,omitempty"`
}

// AuditReport is the result of AuditReviews for one repository.
type AuditReport struct {
	// Walked is the number of review records inspected.
	Walked int `json:"walked"`
	// Invalid lists the records the store would refuse, in review-id order,
	// followed by the dangling patchsets (Kind AuditKindPin) of the records
	// it would load.
	Invalid []AuditFinding `json:"invalid"`
	// ForeignRefs lists every ref outside the namespaces this forge owns
	// (refs/heads, refs/tags, refs/gitstack, refs/reviews, refs/for), such
	// as refs/pull/* left behind by an import that predates #253. They are
	// informational: the review store never reads them, and whether they
	// should go is an operator's call.
	ForeignRefs []string `json:"foreign_refs"`
	// Drift lists where the records and git are out of step (the drift
	// kinds above), sorted by kind, branch, review and patchset.
	// Informational, like ForeignRefs: PruneInvalidReviews never acts on
	// them.
	Drift []AuditFinding `json:"drift,omitempty"`
}

// HasFindings reports whether the audit found anything worth an operator's
// attention: an invalid record, a foreign ref, or drift.
func (r *AuditReport) HasFindings() bool {
	return len(r.Invalid) > 0 || len(r.ForeignRefs) > 0 || len(r.Drift) > 0
}

// DriftAtRisk reports whether the drift holds a kind that puts data at
// risk: a tip nothing pins (AuditKindUnpinned), a review number that could
// be handed out again (AuditKindCounter), or a pin with no record
// (AuditKindOrphanPin). Manifest and catch-up drift is reported but heals
// with the next push or catch-up, or is an operator's call.
func (r *AuditReport) DriftAtRisk() bool {
	for _, f := range r.Drift {
		switch f.Kind {
		case AuditKindUnpinned, AuditKindCounter, AuditKindOrphanPin:
			return true
		}
	}
	return false
}

// nativeRefPrefixes are the ref namespaces this forge writes or serves.
// Anything else in a repository is foreign to it.
var nativeRefPrefixes = []string{
	"refs/heads/", "refs/tags/", "refs/gitstack/", "refs/reviews/", "refs/for/",
}

func isNativeRef(ref string) bool {
	for _, p := range nativeRefPrefixes {
		if strings.HasPrefix(ref, p) {
			return true
		}
	}
	return false
}

// AuditReviews reads every review record h serves and reports each one the
// store would refuse to load, without aborting on the first, plus every
// patchset whose tip object is missing (FindDanglingPatchsets) and every
// ref of the repo at bare outside the forge's own namespaces, and the
// drift between the records and git (auditDrift). It is the read side of PruneInvalidReviews and the only way
// to see what a repo imported before #253 was left holding: ListReviews on
// such a repo fails closed, which is precisely what makes the bad records
// invisible to every other read path.
func AuditReviews(ctx context.Context, h *Handle, bare string) (*AuditReport, error) {
	rep := &AuditReport{Invalid: []AuditFinding{}, ForeignRefs: []string{}}

	var recs []*Review
	scan, err := h.ScanReviewRecords(ctx, func(r Record) { recs = append(recs, r.Review) })
	if err != nil {
		return nil, err
	}
	rep.Walked = scan.Walked
	rep.Invalid = append(rep.Invalid, scan.Unloadable...)
	sort.Slice(rep.Invalid, func(i, j int) bool { return rep.Invalid[i].ReviewID < rep.Invalid[j].ReviewID })

	dangling, err := findDangling(ctx, bare, nil, func(add func(*Review)) error {
		for _, r := range recs {
			add(r)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, d := range dangling {
		where := "pin and record row"
		switch {
		case d.PinRef == "":
			where = "record row (pin already gone)"
		case !d.HasRow:
			where = "pin (no record row)"
		}
		rep.Invalid = append(rep.Invalid, AuditFinding{
			ReviewID: d.ReviewID, Ref: d.PinRef, BlobSHA: d.TipSHA, Kind: AuditKindPin,
			Patchset: d.Num, HasRow: d.HasRow,
			Error: fmt.Sprintf("patchset %d %s points at an object the repository does not have", d.Num, where),
		})
	}

	unloadable := make(map[string]bool, len(scan.Unloadable))
	for _, f := range scan.Unloadable {
		unloadable[f.ReviewID] = true
	}
	if rep.Drift, err = auditDrift(ctx, h, bare, recs, unloadable, dangling); err != nil {
		return nil, err
	}

	all, err := listRefs(ctx, bare, "")
	if err != nil {
		return nil, err
	}
	for _, ref := range all {
		if !isNativeRef(ref) {
			rep.ForeignRefs = append(rep.ForeignRefs, ref)
		}
	}
	return rep, nil
}

// PruneReport is the result of PruneInvalidReviews.
type PruneReport struct {
	DryRun bool `json:"dry_run"`
	// Findings are the records selected for removal: exactly AuditReviews'
	// Invalid list at the time of the call.
	Findings []AuditFinding `json:"findings"`
	// Refs are the refs deleted, or with DryRun the refs that would be.
	Refs []string `json:"refs"`
	// Rows are the patchset rows dropped from records that stay, as
	// "<R>/<num>", or with DryRun the rows that would be.
	Rows []string `json:"rows"`
	// Records are the review records deleted, or with DryRun the ones that
	// would be.
	Records []string `json:"records,omitempty"`
}

// PruneInvalidReviews deletes every review record AuditReviews flags, and
// nothing else: a well-formed record stays even when it is plainly foreign,
// because only a record the store already refuses to load can be removed
// without an operator's judgment. Foreign refs outside the review
// namespaces, and the audit's drift, are reported by the audit but never
// touched here.
//
// A pin finding (AuditKindPin) is on a record that loads, so the record
// stays: only the dangling pin is deleted, guarded by the target the audit
// saw, and only the phantom row is dropped (RepairDanglingPatchsets). A pin
// whose object exists is never touched.
//
// For each flagged record it removes the record, the
// refs/gitstack/reviews/<R>/patchsets/* GC pins, and the review's ops. The
// pins protect tips only a loadable record could name, so once the record
// is gone they pin nothing the forge knows about. The ops go for a sharper
// reason: they are keyed by review id alone, and a planted record's id may
// sit above the repo's allocator, so leaving them would let a future review
// allocated the same id inherit comments and approvals that were never made
// on it.
//
// The records and their ops go first, in one unit of work that compares
// each record's version with the one the audit saw and refuses
// (ErrContention) when any moved, and the pins after it, as one
// update-ref --stdin batch, since no git runs inside a unit; a failure
// there leaves pins that name no record, which keep only their commits.
//
// The caller holds the repository's write lock and h, opened after it.
func PruneInvalidReviews(ctx context.Context, h *Handle, bare string, dryRun bool) (*PruneReport, error) {
	audit, err := AuditReviews(ctx, h, bare)
	if err != nil {
		return nil, err
	}
	var records []AuditFinding
	var dangling []DanglingPatchset
	for _, f := range audit.Invalid {
		if f.Kind == AuditKindPin {
			dangling = append(dangling, DanglingPatchset{ReviewID: f.ReviewID, Num: f.Patchset, TipSHA: f.BlobSHA, PinRef: f.Ref, HasRow: f.HasRow})
			continue
		}
		records = append(records, f)
	}
	refsToDelete, batch, err := prunePlan(ctx, bare, records)
	if err != nil {
		return nil, err
	}
	rep := &PruneReport{DryRun: dryRun, Findings: audit.Invalid, Refs: refsToDelete, Rows: []string{}}
	for _, f := range records {
		rep.Records = append(rep.Records, f.ReviewID)
	}
	// Dangling patchsets on records that stay. A pin under a record being
	// deleted is already in prunePlan's list, so it is left out here.
	deleting := map[string]bool{}
	for _, f := range records {
		deleting[f.ReviewID] = true
	}
	var keep []DanglingPatchset
	for _, d := range dangling {
		if !deleting[d.ReviewID] {
			keep = append(keep, d)
		}
	}
	repair, err := RepairDanglingPatchsets(ctx, h, bare, keep, true)
	if err != nil {
		return nil, err
	}
	rep.Refs = append(rep.Refs, repair.Refs...)
	rep.Rows = repair.Rows
	if dryRun || (len(rep.Refs) == 0 && len(rep.Rows) == 0 && len(rep.Records) == 0) {
		return rep, nil
	}
	if len(rep.Records) > 0 {
		if err := deleteRecords(ctx, h, records); err != nil {
			return nil, err
		}
	}
	if batch != "" {
		if err := applyRefBatch(ctx, bare, batch); err != nil {
			return nil, err
		}
	}
	if _, err := RepairDanglingPatchsets(ctx, h, bare, keep, false); err != nil {
		return nil, err
	}
	return rep, nil
}

// deleteRecords deletes the flagged records and their ops through h, in one
// unit of work, each only while its version is still the one the audit saw
// (AuditFinding.BlobSHA): ErrContention, with nothing deleted, when one
// moved or went.
func deleteRecords(ctx context.Context, h *Handle, findings []AuditFinding) error {
	return Apply(ctx, h, func(w Writer) error {
		for _, f := range findings {
			versions, err := w.ReviewVersions(ctx, []string{f.ReviewID})
			if err != nil {
				return err
			}
			if versions[f.ReviewID] != f.BlobSHA {
				return fmt.Errorf("%w: %s changed since the audit", ErrContention, f.ReviewID)
			}
			if err := w.DeleteReview(ctx, f.ReviewID); err != nil {
				return err
			}
			if err := w.DeleteReviewOps(ctx, f.ReviewID); err != nil {
				return err
			}
		}
		return nil
	})
}

// prunePlan turns the audit's findings into the pins to delete and the
// update-ref --stdin batch that deletes them. The pins are listed now and
// deleted unconditionally.
func prunePlan(ctx context.Context, bare string, findings []AuditFinding) (refsToDelete []string, batch string, err error) {
	refsToDelete = []string{}
	var b strings.Builder
	for _, f := range findings {
		subs, err := listRefs(ctx, bare, fmt.Sprintf("refs/gitstack/reviews/%s/patchsets/", f.ReviewID))
		if err != nil {
			return nil, "", err
		}
		for _, ref := range subs {
			refsToDelete = append(refsToDelete, ref)
			fmt.Fprintf(&b, "delete %s\n", ref)
		}
	}
	return refsToDelete, b.String(), nil
}

// applyRefBatch runs one update-ref --no-deref --stdin transaction. A
// guarded line whose ref no longer holds the expected value fails the whole
// batch, so nothing in it is deleted.
func applyRefBatch(ctx context.Context, bare, batch string) error {
	del := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "update-ref", "--no-deref", "--stdin")
	del.Stdin = strings.NewReader(batch)
	if out, err := del.CombinedOutput(); err != nil {
		return fmt.Errorf("update-ref --stdin: %w\n%s", err, out)
	}
	return nil
}
