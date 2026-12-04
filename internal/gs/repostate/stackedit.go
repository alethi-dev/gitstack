package repostate

import (
	"context"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// StackEdit is a change to the stack's shape (reviews added, dropped, or
// reordered) that the local manifest carries and the server has never seen:
// a `gs review split`, `fold`, or `reorder` whose push did not happen, or a
// `gs review create --no-push` carve. The server already holds the reviews
// such an edit creates, but not the manifest rows that give them commits, so
// adopting the server's manifest over it folds the commits back where they
// were and leaves a new review open with nothing in it.
type StackEdit struct {
	// Change names the edit ("adds R9; drops R3"); "" when there is none.
	Change string
	// Added are the reviews only the local manifest lists.
	Added []string
	// ServerUnchanged reports that the server's manifest is still the one
	// this clone last saw (the mirror ref; see MirrorCurrent), so
	// the local manifest is simply ahead of it.
	ServerUnchanged bool
}

// UnpushedStackEdit compares the local manifest with the mirror ref (the last
// manifest this clone saw on the server) and the server's current manifest
// bm. Local reviews that differ from the mirror's are an edit only this
// clone holds, unless the server already has exactly the local rows (an
// abandon the server applied itself). With no mirror ref there is no way to
// tell a local edit from a server change (a fresh clone), so it reports none
// and callers behave as they always have.
//
// It also reports none when the difference is not one a gs verb makes, so
// the caller restores the server's rows: every verb that takes a review
// out of the stack (fold, abandon, land) closes it on the server first, so a
// dropped row whose review the server still holds open is a lost row (a
// hand-edited manifest, an old client), not an edit. Likewise an added
// review the server has since closed (reviews lists the branch's reviews in
// any status; nil skips that check) has nothing left to carry.
func UnpushedStackEdit(ctx context.Context, workdir, branch string, local *manifest.Manifest, bm *reviewclient.BranchManifest, reviews func(context.Context) ([]reviewclient.ReviewSummary, error)) StackEdit {
	if local == nil || bm == nil || bm.Manifest == nil || branch == "" {
		return StackEdit{}
	}
	mirror := LoadManifestMirror(ctx, workdir, branch)
	if mirror == nil {
		return StackEdit{}
	}
	ids, mirrorIDs := RowIDs(local), RowIDs(mirror)
	if slices.Equal(ids, mirrorIDs) || slices.Equal(local.Reviews, bm.Manifest.Reviews) {
		return StackEdit{}
	}
	var e StackEdit
	var dropped []string
	for _, id := range ids {
		if !slices.Contains(mirrorIDs, id) {
			e.Added = append(e.Added, id)
		}
	}
	for _, id := range mirrorIDs {
		if !slices.Contains(ids, id) {
			dropped = append(dropped, id)
		}
	}
	for _, r := range bm.Reviews {
		if r.Status == "open" && slices.Contains(dropped, r.ReviewID) {
			return StackEdit{}
		}
	}
	if len(e.Added) > 0 && reviews != nil {
		if list, err := reviews(ctx); err == nil {
			for _, r := range list {
				if r.Status != "" && r.Status != "open" && slices.Contains(e.Added, r.ReviewID) {
					return StackEdit{}
				}
			}
		}
	}
	var parts []string
	if len(e.Added) > 0 {
		parts = append(parts, "adds "+strings.Join(e.Added, ", "))
	}
	if len(dropped) > 0 {
		parts = append(parts, "drops "+strings.Join(dropped, ", "))
	}
	if len(parts) == 0 {
		parts = append(parts, "reorders "+strings.Join(ids, ", "))
	}
	e.Change = strings.Join(parts, "; ")
	e.ServerUnchanged = MirrorCurrent(mirror, bm)
	return e
}

// RowIDs lists m's review ids, bottom-up.
func RowIDs(m *manifest.Manifest) []string {
	ids := make([]string, 0, len(m.Reviews))
	for _, r := range m.Reviews {
		ids = append(ids, r.ReviewID)
	}
	return ids
}
