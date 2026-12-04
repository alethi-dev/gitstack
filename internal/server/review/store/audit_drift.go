package store

import (
	"context"
	"fmt"
	"sort"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/stackref"
)

// auditDrift reports where the records h serves and the repo's git refs at
// bare are out of step. The records live in one store and the pins,
// manifests and branches in another, written one after the other (pins
// before the records in a catch-up, the records before the manifest in a
// create), so a crash or a restore between the two leaves them apart, and
// nothing else reads both to say so. recs are the records that load, unloadable the ids of those
// that do not (the audit reports them already), dangling what the
// dangling-patchset scan found.
//
// It costs one for-each-ref over the branches and the forge's refs and one
// cat-file --batch over the manifests, plus the recorded manifests and the
// next review number from the store, and, when a branch looks owed a
// catch-up, one more for-each-ref and read of the recorded manifests to
// leave out a push that was only in flight (the audit takes no lock).
// Every disagreement is a finding, never an error; an error is a read that
// failed.
func auditDrift(ctx context.Context, h *Handle, bare string, recs []*Review, unloadable map[string]bool, dangling []DanglingPatchset) ([]AuditFinding, error) {
	targets, err := refTargets(ctx, bare, "refs/heads/", refs.LaneRefPrefix, "refs/gitstack/")
	if err != nil {
		return nil, err
	}
	type pinKey struct {
		review string
		num    int
	}
	heads := map[string]bool{}       // stack keys (refs.Stack.Key), owner branches and lanes
	manifests := map[string]string{} // stack key to manifest blob
	pins := map[pinKey]string{}      // to the pin's target
	named := 0                       // the highest review number a pin or a manifest row names
	namedBy := ""
	name := func(id, by string) {
		if n := reviewIDNumber(id); reviewid.Valid(id) && n > named {
			named, namedBy = n, by
		}
	}
	for ref, sha := range targets {
		if st, kind, ok, err := refs.ParseStackRef(ref); ok && kind == stackref.TipRef {
			if err == nil {
				heads[st.Key()] = true
			}
			continue
		}
		if review, num, ok := parsePinRef(ref); ok {
			pins[pinKey{review, num}] = sha
			name(review, "patchset pin "+ref)
			continue
		}
		if st, kind, ok, err := refs.ParseStackRef(ref); ok && kind == stackref.ManifestRef && err == nil {
			manifests[st.Key()] = sha
		}
	}

	var out []AuditFinding

	// Patchset rows without a pin at their tip. A row whose tip is missing
	// too is the dangling scan's pin finding already.
	missingTip := map[pinKey]bool{}
	for _, d := range dangling {
		if d.HasRow {
			missingTip[pinKey{d.ReviewID, d.Num}] = true
		}
	}
	byID := make(map[string]*Review, len(recs))
	for _, r := range recs {
		byID[r.ReviewID] = r
		for _, ps := range r.Patchsets {
			k := pinKey{r.ReviewID, ps.Num}
			pin, ok := pins[k]
			if missingTip[k] || pin == ps.TipSHA {
				continue
			}
			ref := fmt.Sprintf("refs/gitstack/reviews/%s/patchsets/%d", r.ReviewID, ps.Num)
			msg := fmt.Sprintf("patchset %d has no pin ref, so nothing keeps its tip %s reachable once the branch moves on", ps.Num, ps.TipSHA)
			if ok {
				msg = fmt.Sprintf("patchset %d's pin ref points at %s, not at its tip %s", ps.Num, pin, ps.TipSHA)
			}
			out = append(out, AuditFinding{ReviewID: r.ReviewID, Ref: ref, BlobSHA: ps.TipSHA, Kind: AuditKindUnpinned,
				Patchset: ps.Num, HasRow: true, Error: msg})
		}
	}

	// The manifests, live or not: any row names a review number.
	branches := make([]string, 0, len(manifests))
	blobs := make([]string, 0, len(manifests))
	for branch, blob := range manifests {
		branches = append(branches, branch)
		blobs = append(blobs, blob)
	}
	parsed := make(map[string]*manifest.Manifest, len(manifests))
	parseErr := map[string]string{}
	if err := forEachBlob(ctx, bare, blobs, func(i int, body []byte) error {
		if body == nil {
			parseErr[branches[i]] = "its blob " + blobs[i] + " is missing"
			return nil
		}
		m, err := manifest.UnmarshalBlob(body)
		if err != nil {
			parseErr[branches[i]] = err.Error()
			return nil
		}
		parsed[branches[i]] = m
		for _, row := range m.Reviews {
			name(row.ReviewID, "the manifest of "+branches[i])
		}
		return nil
	}); err != nil {
		return nil, err
	}

	// Live branches: the records against the manifest they should reflect.
	recorded, err := h.RecordedBranches(ctx)
	if err != nil {
		return nil, err
	}
	// Open reviews with a patchset: a carve still waiting for its first push
	// has none, and no manifest lists it until that push.
	openOn := map[string][]*Review{}
	for _, r := range recs {
		if r.Status == StatusOpen && len(r.Patchsets) > 0 {
			openOn[r.BranchName] = append(openOn[r.BranchName], r)
		}
	}
	var owed []AuditFinding
	owedRows := map[string]bool{} // the reviews an owed manifest lists
	for branch := range heads {
		blob, hasManifest := manifests[branch]
		mRef, err := refs.ManifestRef(branch)
		if err != nil {
			mRef = "refs/gitstack/branches/" + branch + "/manifest"
		}
		finding := func(reviewID, msg string) AuditFinding {
			return AuditFinding{ReviewID: reviewID, Branch: branch, Ref: mRef, BlobSHA: blob, Kind: AuditKindManifest, Error: msg}
		}
		if !hasManifest {
			for _, r := range openOn[branch] {
				out = append(out, finding(r.ReviewID, fmt.Sprintf("%s is open on %s, which has no manifest", r.ReviewID, branch)))
			}
			continue
		}
		if rb := recorded[branch]; rb.Manifest != blob {
			was := "nothing"
			if rb.Manifest != "" {
				was = "manifest " + rb.Manifest
			}
			msg := fmt.Sprintf("the review records of %s reflect %s, not its manifest %s: a push is owed a catch-up", branch, was, blob)
			if rb.Failures > 0 {
				msg += fmt.Sprintf(", which failed %d times in a row (%s)", rb.Failures, rb.Error)
			}
			owed = append(owed, AuditFinding{Branch: branch, Ref: mRef, BlobSHA: blob, Kind: AuditKindCatchUp, Error: msg})
			if m := parsed[branch]; m != nil {
				for _, row := range m.Reviews {
					owedRows[row.ReviewID] = true
				}
			}
			continue
		}
		m, ok := parsed[branch]
		if !ok {
			out = append(out, finding("", fmt.Sprintf("the manifest of %s cannot be read: %s", branch, parseErr[branch])))
			continue
		}
		listed := map[string]bool{}
		for _, row := range m.Reviews {
			listed[row.ReviewID] = true
			r := byID[row.ReviewID]
			switch {
			case unloadable[row.ReviewID]:
			case r == nil:
				out = append(out, finding(row.ReviewID, fmt.Sprintf("the manifest of %s lists %s, which has no record", branch, row.ReviewID)))
			case r.BranchName != branch:
				out = append(out, finding(row.ReviewID, fmt.Sprintf("the manifest of %s lists %s, whose record is on %s", branch, row.ReviewID, r.BranchName)))
			case r.Status == StatusOpen && latestTip(r) != row.TipSHA:
				has := "it has no patchset"
				if tip := latestTip(r); tip != "" {
					has = "its latest patchset is at " + tip
				}
				out = append(out, finding(row.ReviewID, fmt.Sprintf("the manifest of %s lists %s at %s, but %s", branch, row.ReviewID, row.TipSHA, has)))
			}
		}
		for _, r := range openOn[branch] {
			if !listed[r.ReviewID] {
				out = append(out, finding(r.ReviewID, fmt.Sprintf("%s is open on %s, but the manifest of %s does not list it", r.ReviewID, branch, branch)))
			}
		}
	}

	// The audit takes no lock, so a push in flight shows as owed until its
	// catch-up commits. Read the owed branches once more and report only
	// those still owed.
	if len(owed) > 0 {
		still, err := stillOwed(ctx, h, bare, owed)
		if err != nil {
			return nil, err
		}
		out = append(out, still...)
	}

	// Pins with no record: left by a prune whose pin delete failed after
	// its records went, or a carve whose rollback failed. A catch-up writes
	// a new review's pins before its record, so a pin of a review an owed
	// manifest lists is a catch-up still to come, not an orphan.
	for k := range pins {
		if byID[k.review] == nil && !unloadable[k.review] && !owedRows[k.review] {
			out = append(out, AuditFinding{ReviewID: k.review, Ref: fmt.Sprintf("refs/gitstack/reviews/%s/patchsets/%d", k.review, k.num),
				BlobSHA: pins[k], Kind: AuditKindOrphanPin, Patchset: k.num,
				Error: fmt.Sprintf("patchset pin %d of %s names no record", k.num, k.review)})
		}
	}

	// A review number a pin or a manifest row holds that the counter would
	// hand out again.
	next, err := h.NextReviewID(ctx)
	if err != nil {
		return nil, err
	}
	if named >= next {
		id := fmt.Sprintf("R%d", named)
		out = append(out, AuditFinding{ReviewID: id, Kind: AuditKindCounter,
			Error: fmt.Sprintf("the next review number is %d, but %s already names %s: a review created now could take a number in use", next, namedBy, id)})
	}

	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Branch != b.Branch {
			return a.Branch < b.Branch
		}
		if a.ReviewID != b.ReviewID {
			return a.ReviewID < b.ReviewID
		}
		return a.Patchset < b.Patchset
	})
	return out, nil
}

// stillOwed rereads the manifest refs and the recorded manifests and
// returns the catch-up findings whose branch still owes one: its manifest
// ref is there and its records reflect another blob.
func stillOwed(ctx context.Context, h *Handle, bare string, owed []AuditFinding) ([]AuditFinding, error) {
	targets, err := refTargets(ctx, bare, "refs/gitstack/branches/", refs.LaneManifestRefPrefix)
	if err != nil {
		return nil, err
	}
	recorded, err := h.RecordedBranches(ctx)
	if err != nil {
		return nil, err
	}
	var out []AuditFinding
	for _, f := range owed {
		blob, ok := targets[f.Ref]
		if ok && recorded[f.Branch].Manifest != blob {
			out = append(out, f)
		}
	}
	return out, nil
}

// latestTip is the tip of r's highest-numbered patchset, "" when it has
// none.
func latestTip(r *Review) string {
	tip, num := "", 0
	for _, ps := range r.Patchsets {
		if ps.Num > num {
			tip, num = ps.TipSHA, ps.Num
		}
	}
	return tip
}
