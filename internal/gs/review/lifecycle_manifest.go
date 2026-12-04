package review

import (
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// applySplitMutation rewrites the manifest after a successful POST to
// /reviews/{id}/split. The row with reviewID is replaced by two rows in order:
//
//	[{reviewID, tip: atSHA}, {newReviewID, tip: <old tip>}]
//
// branch_tip is unchanged — the top of the stack still terminates at the same
// commit, the split just inserted a boundary.
func applySplitMutation(m *manifest.Manifest, reviewID, newReviewID, atSHA string) error {
	idx := -1
	for i, r := range m.Reviews {
		if r.ReviewID == reviewID {
			idx = i
			break
		}
	}
	if idx == -1 {
		return fmt.Errorf("gs review split: %s not in manifest", reviewID)
	}
	oldTip := m.Reviews[idx].TipSHA
	if atSHA == oldTip {
		return fmt.Errorf("gs review split: at_commit_sha equals the review tip; nothing to split")
	}
	rebuilt := make([]manifest.ManifestRow, 0, len(m.Reviews)+1)
	rebuilt = append(rebuilt, m.Reviews[:idx]...)
	rebuilt = append(rebuilt,
		manifest.ManifestRow{ReviewID: reviewID, TipSHA: atSHA},
		manifest.ManifestRow{ReviewID: newReviewID, TipSHA: oldTip},
	)
	rebuilt = append(rebuilt, m.Reviews[idx+1:]...)
	m.Reviews = rebuilt
	return nil
}

// applyMergeMutation rewrites the manifest after a successful POST to
// /reviews/merge_adjacent. The kept id is the lower one (design §6). The upper
// row is dropped and the lower row's tip_sha is bumped to the upper row's old
// tip_sha. branch_tip is unchanged.
func applyMergeMutation(m *manifest.Manifest, lowerID, upperID string) error {
	lo, up := -1, -1
	for i, r := range m.Reviews {
		if r.ReviewID == lowerID {
			lo = i
		}
		if r.ReviewID == upperID {
			up = i
		}
	}
	if lo == -1 || up == -1 {
		return fmt.Errorf("gs review fold: %s or %s not in manifest", lowerID, upperID)
	}
	if up != lo+1 {
		return fmt.Errorf("gs review fold: %s and %s are not adjacent in manifest", lowerID, upperID)
	}
	m.Reviews[lo].TipSHA = m.Reviews[up].TipSHA
	m.Reviews = append(m.Reviews[:up], m.Reviews[up+1:]...)
	return nil
}

// applyReorderMutation rewrites the manifest's row order to match order. The
// input must be a permutation of the existing manifest's review_ids; if not,
// returns an error and leaves the manifest untouched. branch_tip is
// recomputed = last row's tip after the reorder.
func applyReorderMutation(m *manifest.Manifest, order []string) error {
	if len(order) != len(m.Reviews) {
		return fmt.Errorf("gs review reorder: id list length %d != manifest length %d", len(order), len(m.Reviews))
	}
	existing := make(map[string]manifest.ManifestRow, len(m.Reviews))
	for _, r := range m.Reviews {
		existing[r.ReviewID] = r
	}
	rebuilt := make([]manifest.ManifestRow, 0, len(order))
	seen := make(map[string]struct{}, len(order))
	for _, id := range order {
		row, ok := existing[id]
		if !ok {
			return fmt.Errorf("gs review reorder: id list does not match manifest (%s not present)", id)
		}
		if _, dup := seen[id]; dup {
			return fmt.Errorf("gs review reorder: id list contains %s twice", id)
		}
		seen[id] = struct{}{}
		rebuilt = append(rebuilt, row)
	}
	m.Reviews = rebuilt
	m.BranchTip = m.Reviews[len(m.Reviews)-1].TipSHA
	return nil
}

// applyAbandonMutation drops the row for reviewID. If it was the topmost,
// branch_tip is recomputed; if it was the only row, branch_tip becomes "".
func applyAbandonMutation(m *manifest.Manifest, reviewID string) error {
	idx := -1
	for i, r := range m.Reviews {
		if r.ReviewID == reviewID {
			idx = i
			break
		}
	}
	if idx == -1 {
		return fmt.Errorf("gs review abandon: %s not in manifest", reviewID)
	}
	wasTop := idx == len(m.Reviews)-1
	m.Reviews = append(m.Reviews[:idx], m.Reviews[idx+1:]...)
	if wasTop {
		if len(m.Reviews) == 0 {
			m.BranchTip = ""
		} else {
			m.BranchTip = m.Reviews[len(m.Reviews)-1].TipSHA
		}
	}
	return nil
}

// revParse runs `git rev-parse <ref>` in workdir and returns the resolved SHA.
// Used to canonicalize user-supplied refs (e.g. "HEAD~2") to the 40-char form
// the manifest validator requires.
func revParse(ctx context.Context, workdir, ref string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "rev-parse", ref)
	cmd.Dir = workdir
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git rev-parse %s: %w", ref, err)
	}
	return strings.TrimSpace(string(out)), nil
}
