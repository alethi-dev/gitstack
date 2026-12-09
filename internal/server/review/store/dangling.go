package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// A dangling patchset is one whose tip commit the repository does not have.
// The old pre-receive produced them: a receive-pack killed after the pre-receive hook
// had appended a patchset row and written its GC pin, but before git migrated
// the pushed objects out of quarantine. The pin then pointed at nothing, and
// because receive-pack's connectivity check walks every ref, one such pin
// refused every push to the repository. The row made the review's historical
// patchset views fail. The two are found and repaired together here; the
// pre-receive hook, the reconcile poll, and the operator audit all use these
// two functions.

// DanglingPatchset is one patchset whose tip object is missing, seen from
// the pin ref, the record row, or both.
type DanglingPatchset struct {
	ReviewID string `json:"review_id"`
	Num      int    `json:"num"`
	// TipSHA is the missing object: the pin's target, or the row's tip_sha
	// when there is no pin.
	TipSHA string `json:"tip_sha"`
	// PinRef is refs/gitstack/reviews/<R>/patchsets/<Num> when the pin
	// exists, else "" (an operator already deleted it, or it was never
	// written).
	PinRef string `json:"pin_ref,omitempty"`
	// HasRow reports whether the review record still lists the patchset.
	HasRow bool `json:"has_row"`
}

// FindDanglingPatchsets reports every patchset pin under
// refs/gitstack/reviews/<R>/patchsets/ and every patchset row whose tip
// object the repository does not have. reviewIDs narrows the scan to those
// reviews; nil scans every review in the repo. Narrowed, it reads each
// review's record and skips one the store refuses to load
// (ErrInvalidRecord), which AuditReviews reports; repo-wide, it reads the
// patchset rows alone (PatchsetTips), leaving out a tip that is not an
// object id, so a record that does not load costs nothing but its bad
// tips. Any other failure to read fails the scan. The pins and objects
// are git's, in the repo at bare.
//
// The cost is one for-each-ref, one query (or one per review when
// narrowed), and one cat-file --batch-check over every candidate object:
// cheap enough to run before every push.
func FindDanglingPatchsets(ctx context.Context, h *Handle, bare string, reviewIDs []string) ([]DanglingPatchset, error) {
	eachRecord := func(add func(*Review)) error {
		if reviewIDs == nil {
			tips, err := h.PatchsetTips(ctx)
			if err != nil {
				return err
			}
			for i := 0; i < len(tips); {
				rev := &Review{ReviewID: tips[i].ReviewID}
				for ; i < len(tips) && tips[i].ReviewID == rev.ReviewID; i++ {
					rev.Patchsets = append(rev.Patchsets, Patchset{Num: tips[i].Num, TipSHA: tips[i].TipSHA})
				}
				add(rev)
			}
			return nil
		}
		for _, id := range reviewIDs {
			rec, _, err := h.LoadReview(ctx, id)
			if errors.Is(err, ErrNotFound) || errors.Is(err, ErrInvalidRecord) {
				continue
			}
			if err != nil {
				return err
			}
			add(rec)
		}
		return nil
	}
	return findDangling(ctx, bare, reviewIDs, eachRecord)
}

// findDangling is FindDanglingPatchsets over the records eachRecord hands
// to its add function: the pins and objects are git's, in the repo at
// bare. reviewIDs narrows the pins as it narrows the records.
func findDangling(ctx context.Context, bare string, reviewIDs []string, eachRecord func(add func(*Review)) error) ([]DanglingPatchset, error) {
	var want map[string]bool
	if reviewIDs != nil {
		want = make(map[string]bool, len(reviewIDs))
		for _, id := range reviewIDs {
			want[id] = true
		}
	}

	// Pins. for-each-ref with %(objectname) only: any atom that resolves
	// the object fails outright on exactly the refs this is looking for.
	type key struct {
		review string
		num    int
	}
	type candidate struct {
		DanglingPatchset
		rowTip string
	}
	cands := map[key]*candidate{}
	var pinTargets []string
	pinLines, err := refTargets(ctx, bare, "refs/gitstack/reviews/")
	if err != nil {
		return nil, err
	}
	for ref, sha := range pinLines {
		review, num, ok := parsePinRef(ref)
		if !ok || (want != nil && !want[review]) {
			continue
		}
		k := key{review, num}
		c := cands[k]
		if c == nil {
			c = &candidate{DanglingPatchset: DanglingPatchset{ReviewID: review, Num: num}}
			cands[k] = c
		}
		c.PinRef = ref
		c.TipSHA = sha
		pinTargets = append(pinTargets, sha)
	}

	// Rows. A record the store refuses to load is the audit's business, not
	// this scan's, so it is skipped rather than fatal.
	var rowTips []string
	addRows := func(rec *Review) {
		for _, ps := range rec.Patchsets {
			k := key{rec.ReviewID, ps.Num}
			c := cands[k]
			if c == nil {
				c = &candidate{DanglingPatchset: DanglingPatchset{ReviewID: rec.ReviewID, Num: ps.Num, TipSHA: ps.TipSHA}}
				cands[k] = c
			}
			c.HasRow = true
			c.rowTip = ps.TipSHA
			rowTips = append(rowTips, ps.TipSHA)
		}
	}
	if err := eachRecord(addRows); err != nil {
		return nil, err
	}
	if len(cands) == 0 {
		return nil, nil
	}

	missing, err := missingObjects(ctx, bare, append(pinTargets, rowTips...))
	if err != nil {
		return nil, err
	}
	var out []DanglingPatchset
	for _, c := range cands {
		pinMissing := c.PinRef != "" && missing[c.TipSHA]
		rowMissing := c.HasRow && missing[c.rowTip]
		if !pinMissing && !rowMissing {
			continue
		}
		d := c.DanglingPatchset
		if d.TipSHA == "" || (!pinMissing && rowMissing) {
			d.TipSHA = c.rowTip
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ReviewID != out[j].ReviewID {
			return out[i].ReviewID < out[j].ReviewID
		}
		return out[i].Num < out[j].Num
	})
	return out, nil
}

// RepairReport is what RepairDanglingPatchsets did (or, dry run, would do).
type RepairReport struct {
	// Refs are the pin refs deleted.
	Refs []string `json:"refs"`
	// Rows are the patchset rows dropped, as "<R>/<num>".
	Rows []string `json:"rows"`
}

// ReviewIDs lists the distinct reviews the repair touched, in order.
func (r RepairReport) ReviewIDs() []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range append(append([]string{}, r.Refs...), r.Rows...) {
		var id string
		if strings.HasPrefix(s, "refs/gitstack/reviews/") {
			id, _, _ = parsePinRef(s)
		} else {
			id, _, _ = strings.Cut(s, "/")
		}
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// RepairDanglingPatchsets removes what FindDanglingPatchsets reported: each
// pin ref is deleted guarded by the target the scan saw (a pin rewritten
// since is left alone and reported as an error), and each row is dropped
// from its review record through Mutate on h, only while the row still
// names the missing tip. A pin whose object exists is never touched, because the scan
// never reports one. The caller holds the repository's write lock.
func RepairDanglingPatchsets(ctx context.Context, h *Handle, bare string, found []DanglingPatchset, dryRun bool) (*RepairReport, error) {
	rep := &RepairReport{Refs: []string{}, Rows: []string{}}
	var batch strings.Builder
	for _, d := range found {
		if d.PinRef != "" {
			rep.Refs = append(rep.Refs, d.PinRef)
			fmt.Fprintf(&batch, "delete %s %s\n", d.PinRef, d.TipSHA)
		}
		if d.HasRow {
			rep.Rows = append(rep.Rows, fmt.Sprintf("%s/%d", d.ReviewID, d.Num))
		}
	}
	if dryRun {
		return rep, nil
	}
	if batch.Len() > 0 {
		if err := applyRefBatch(ctx, bare, batch.String()); err != nil {
			return nil, fmt.Errorf("delete dangling pins: %w", err)
		}
	}
	for _, d := range found {
		if !d.HasRow {
			continue
		}
		err := Mutate(ctx, h, d.ReviewID, func(r *Review) error {
			kept := r.Patchsets[:0]
			for _, ps := range r.Patchsets {
				if ps.Num == d.Num && ps.TipSHA == d.TipSHA {
					continue
				}
				kept = append(kept, ps)
			}
			r.Patchsets = kept
			return nil
		})
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, fmt.Errorf("drop patchset row %s/%d: %w", d.ReviewID, d.Num, err)
		}
	}
	return rep, nil
}

// parsePinRef splits refs/gitstack/reviews/<R>/patchsets/<num>.
func parsePinRef(ref string) (reviewID string, num int, ok bool) {
	rest, ok := strings.CutPrefix(ref, "refs/gitstack/reviews/")
	if !ok {
		return "", 0, false
	}
	reviewID, tail, ok := strings.Cut(rest, "/patchsets/")
	if !ok || reviewID == "" || strings.Contains(tail, "/") {
		return "", 0, false
	}
	n, err := strconv.Atoi(tail)
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return reviewID, n, true
}

// refTargets maps every ref under the prefixes to its object id, in one
// for-each-ref, without resolving the object (so refs at missing objects
// are listed, not fatal).
func refTargets(ctx context.Context, bare string, prefixes ...string) (map[string]string, error) {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare},
		append([]string{"for-each-ref", "--format=%(objectname) %(refname)"}, prefixes...)...)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("for-each-ref %s: %w\n%s", strings.Join(prefixes, " "), err, errb.String())
	}
	targets := map[string]string{}
	for _, line := range strings.Split(out.String(), "\n") {
		sha, ref, ok := strings.Cut(line, " ")
		if ok && sha != "" && ref != "" {
			targets[ref] = sha
		}
	}
	return targets, nil
}

// missingObjects reports which of shas the object store does not have, via
// one cat-file --batch-check.
func missingObjects(ctx context.Context, bare string, shas []string) (map[string]bool, error) {
	missing := map[string]bool{}
	if len(shas) == 0 {
		return missing, nil
	}
	seen := map[string]bool{}
	var in strings.Builder
	for _, sha := range shas {
		if sha == "" || seen[sha] {
			continue
		}
		seen[sha] = true
		in.WriteString(sha + "\n")
	}
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "cat-file", "--batch-check")
	cmd.Stdin = strings.NewReader(in.String())
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("cat-file --batch-check: %w\n%s", err, errb.String())
	}
	for _, line := range strings.Split(out.String(), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == "missing" {
			missing[fields[0]] = true
		}
	}
	return missing, nil
}
