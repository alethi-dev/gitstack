package review

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/lane"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// syncManifestFromServer pulls the authoritative manifest from the server
// after a ref-rewriting verb (rebase, land, land --stack) and writes it
// locally. Calls `git fetch origin <branch>` first so the local branch ref
// tracks the server's rewritten commits — without it, the local branch would
// still point at the orphan pre-rebase SHA.
//
// The write is guarded against destroying unpushed state (issue #124): the
// manifest slot is a single file, and rows the server has never seen (a
// `gs review create --no-push` carve) exist nowhere else. Provenance comes
// from the mirror ref: rows recorded there are server-seen. Concretely:
//   - a foreign slot (another branch's manifest) with unpushed reviews is
//     left untouched;
//   - when the server returns {manifest: null} (e.g. after the last review
//     lands), server-seen rows are dropped but the trailing never-pushed
//     rows — the carve — are kept, with a push hint;
//   - when the server returns a manifest, its rows are adopted and only the
//     trailing never-pushed rows are re-appended. A row absent from the
//     server but present in the mirror was landed or abandoned elsewhere
//     and must not be resurrected.
//
// The mirror ref is maintained alongside the file, like gs sync does: it is
// pointed at the SERVER's blob after an adopt/merge (never the merged blob —
// that would mark the carve as server-seen and re-expose it to clearing),
// and deleted when the server has no manifest.
func syncManifestFromServer(ctx context.Context, c *client, workdir, repo, branch string) error {
	if err := fetchBranchFromOrigin(ctx, workdir, branch); err != nil {
		// Non-fatal: the server-side manifest is still the source of truth
		// for what gets written to disk. The user can `git fetch` themselves
		// if their ref drifted. Tests run without an origin and rely on this.
		// Surface the error inline so the user knows the local ref didn't
		// move, but don't abort the sync.
		fmt.Fprintf(os.Stderr, "warning: git fetch origin %s failed: %s\n", branch, render.Safe(err.Error()))
	}
	bm, err := reviewclient.FetchBranch(ctx, reviewclient.New(c.cfg), repo, branch)
	if err != nil {
		return err
	}

	existing, lerr := manifest.Load(workdir)
	if lerr != nil {
		existing = nil // absent or unreadable: nothing to protect
	}
	unpushed := existing != nil && len(existing.Reviews) > 0 &&
		!repostate.ManifestMirrored(ctx, workdir, existing)
	if existing != nil && existing.Branch != branch {
		if unpushed && !repostate.ManifestRetired(ctx, existing, c.branchReviews(repo)) {
			fmt.Fprintf(os.Stderr, "gs: keeping unpushed manifest for branch %s; not writing %s's manifest over it\nnext: gs checkout %s && gs push, then re-run the sync here\n", existing.Branch, branch, existing.Branch)
			return nil
		}
		// Recoverable foreign manifest: the slot is effectively free.
		existing, unpushed = nil, false
	}

	if bm.Manifest == nil {
		// Read the mirror for row provenance BEFORE deleting it: the server
		// has no manifest, so the ref goes away on every branch below.
		var tail []manifest.ManifestRow
		if unpushed {
			tail = neverPushedTail(ctx, workdir, branch, existing, nil)
		}
		repostate.ClearManifestMirrorRef(ctx, workdir, branch)
		switch {
		case len(tail) == 0:
			// Nothing never-pushed to protect: either the file was mirrored,
			// or every row was server-seen and the server dropping the
			// manifest means they landed or were abandoned.
			return manifest.Clear(workdir)
		case len(tail) == len(existing.Reviews):
			fmt.Fprintf(os.Stderr, "gs: server has no manifest for %s; keeping local manifest (unpushed reviews)\nnext: gs push\n", branch)
			return nil
		default:
			kept := &manifest.Manifest{Branch: branch, BranchTip: existing.BranchTip, Reviews: tail, Base: existing.Base}
			if err := manifest.Save(workdir, kept); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "gs: server has no manifest for %s; kept %d unpushed review(s), dropped the landed/abandoned rows\nnext: gs push\n", branch, len(tail))
			return nil
		}
	}

	toWrite := bm.Manifest
	if unpushed {
		toWrite = mergeRetainNeverPushed(ctx, workdir, branch, existing, bm.Manifest)
	}
	if err := manifest.Save(workdir, toWrite); err != nil {
		return err
	}
	if blob, berr := manifest.MarshalBlob(bm.Manifest); berr == nil {
		_ = repostate.UpdateManifestMirrorRef(ctx, workdir, branch, blob)
	}
	return nil
}

// mergeRetainNeverPushed adopts the server's rows and re-appends the local
// manifest's trailing rows that neither the server response nor the mirror
// ref knows — the unpushed carve sitting on top of the pushed stack. Rows in
// the mirror but missing from the response were landed or abandoned from
// elsewhere and are dropped, not resurrected. Only the contiguous trailing
// run is retained; an unknown row BELOW a known row has no coherent stack
// position and is dropped with the rest of the local prefix. When rows are
// retained, the local branch tip (the top retained tip) is kept too.
// (The server's Resolves are adopted as-is; local resolves live in the
// pending-resolves sidecar until push, so nothing is lost.)
func mergeRetainNeverPushed(ctx context.Context, workdir, branch string, local, server *manifest.Manifest) *manifest.Manifest {
	tail := neverPushedTail(ctx, workdir, branch, local, server.Reviews)
	if len(tail) == 0 {
		return server
	}
	merged := *server
	merged.Reviews = append(append([]manifest.ManifestRow{}, server.Reviews...), tail...)
	merged.BranchTip = local.BranchTip
	return &merged
}

// neverPushedTail returns the trailing run of local rows whose review id
// appears neither in serverRows nor in the branch's mirror ref — the rows
// that exist nowhere but this file.
func neverPushedTail(ctx context.Context, workdir, branch string, local *manifest.Manifest, serverRows []manifest.ManifestRow) []manifest.ManifestRow {
	seen := make(map[string]struct{}, len(serverRows))
	for _, r := range serverRows {
		seen[r.ReviewID] = struct{}{}
	}
	if mm := repostate.LoadManifestMirror(ctx, workdir, branch); mm != nil {
		for _, r := range mm.Reviews {
			seen[r.ReviewID] = struct{}{}
		}
	}
	tailStart := len(local.Reviews)
	for tailStart > 0 {
		if _, ok := seen[local.Reviews[tailStart-1].ReviewID]; ok {
			break
		}
		tailStart--
	}
	return local.Reviews[tailStart:]
}

func fetchBranchFromOrigin(ctx context.Context, workdir, branch string) error {
	// Check whether an origin remote is configured. The local sandbox seed
	// path always has one, but unit tests against httptest don't.
	check := exec.CommandContext(ctx, "git", "remote")
	check.Dir = workdir
	remotes, err := check.Output()
	if err != nil {
		return fmt.Errorf("git remote: %w", err)
	}
	hasOrigin := false
	for _, r := range strings.Split(strings.TrimSpace(string(remotes)), "\n") {
		if r == "origin" {
			hasOrigin = true
			break
		}
	}
	if !hasOrigin {
		return nil
	}
	// Try a force-update of the local branch ref to track the server. This
	// fails when <branch> is the currently checked-out branch (git refuses to
	// update HEAD's branch ref via fetch); fall back to a plain fetch so at
	// least refs/remotes/origin/<branch> moves, and the user can choose to
	// reset themselves.
	t := lane.For(ctx, workdir, branch)
	force := exec.CommandContext(ctx, "git", "fetch", "origin",
		"+"+t.TipRef()+":refs/heads/"+branch, t.FetchRefspec("origin"))
	force.Dir = workdir
	if out, err := force.CombinedOutput(); err == nil {
		return nil
	} else if !strings.Contains(string(out), "refusing to fetch into branch") &&
		!strings.Contains(string(out), "checked out at") {
		// Surface non-checkout-related failures.
		return fmt.Errorf("git fetch origin %s: %w: %s", branch, err, out)
	}
	plain := exec.CommandContext(ctx, "git", "fetch", "origin", t.FetchRefspec("origin"))
	plain.Dir = workdir
	if out, err := plain.CombinedOutput(); err != nil {
		return fmt.Errorf("git fetch origin %s: %w: %s", branch, err, out)
	}
	return nil
}

// branchReviews lists a branch's reviews in repo, in any status, for the
// retired-manifest check that frees a slot held by a landed stack.
func (c *client) branchReviews(repo string) repostate.BranchReviewsFunc {
	if c == nil || c.cfg == nil {
		return nil
	}
	return func(ctx context.Context, branch string) ([]reviewclient.ReviewSummary, error) {
		return reviewclient.BranchReviews(ctx, reviewclient.New(c.cfg), repo, branch)
	}
}
