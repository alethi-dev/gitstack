// Package syncop implements `gs sync` — pull the server's authoritative
// branch manifest, replace the local copy if they differ, clear the
// push-rejected sidecar. Idempotent. On a review branch a server-side restack
// also resets the local branch to the rebased tip; on trunk (the remote's
// default branch) sync fast-forwards the local branch to the remote so a
// freshly landed stack shows up after checkout.
package syncop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gs/commitop"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/gitexec"
	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/gs/lane"
	"github.com/alethi-dev/gitstack/internal/gs/push"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/gs/stackbase"
	"github.com/alethi-dev/gitstack/internal/gs/trunk"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// EnsureHydrated is the lazy-hydration path for commands that read the local
// manifest in a fresh checkout: zero-cost when the manifest is already on
// disk for the current branch, and a single server fetch otherwise. On
// success it prints one info line to w so the side effect is visible.
//
// Soft-fails by design — a missing config, unreachable server, or empty
// server-side state all return nil and let the calling command run with
// whatever state is on disk. We don't want hydration failures to block a
// read command that would otherwise have worked. The one error it returns
// is the server's review storage being unavailable: the branch may have a
// stack the server cannot show, so a caller about to act on "no stack"
// stops, and the others say why.
func EnsureHydrated(ctx context.Context, cfg *config.Config, repo, workdir string, w io.Writer) error {
	branch, berr := currentBranch(ctx, workdir)
	if berr != nil || branch == "" {
		return nil
	}
	switch local, err := manifest.LoadForBranch(workdir, branch); {
	case err == nil && local != nil:
		// Already have a manifest for this branch. Nothing to do.
		return nil
	case errors.Is(err, manifest.ErrNotFound):
		// Fresh checkout or never-synced branch — fall through and fetch.
	default:
		// Branch-mismatch or parse error: let the calling command's own
		// load surface a precise error to the user.
		return nil
	}
	if cfg == nil || repo == "" {
		return nil
	}
	client := reviewclient.New(cfg)
	bm, err := reviewclient.FetchBranch(ctx, client, repo, branch)
	if reviewclient.IsErrorCode(err, reviewclient.CodeReviewStorageUnavailable) {
		// The branch may well have a stack the server cannot show right
		// now. Carrying on as if it had none is what misleads (a carve over
		// the whole branch, "manifest: not found"), so say why instead.
		return err
	}
	if err != nil || bm == nil || bm.Manifest == nil {
		return nil
	}
	if err := manifest.Save(workdir, bm.Manifest); err != nil {
		return nil
	}
	if blob, mberr := manifest.MarshalBlob(bm.Manifest); mberr == nil {
		_ = repostate.UpdateManifestMirrorRef(ctx, workdir, branch, blob)
	}
	// A lane push leases on the manifest gs adopted.
	_ = lane.FetchLease(ctx, workdir, "origin", lane.For(ctx, workdir, branch))
	_, _ = fmt.Fprintf(w, "gs: hydrated %d review(s) for branch %s from server\n", len(bm.Manifest.Reviews), branch)
	return nil
}

// Opts tunes Run.
type Opts struct {
	// ManifestOnly reconciles the manifest and never rebases the stack.
	ManifestOnly bool
	// DiscardLocalEdits lets the reconcile adopt the server's stack over a
	// local change to the stack's shape the server never saw (see
	// repostate.UnpushedStackEdit). Sync refuses without it.
	DiscardLocalEdits bool
	// TakeRemote resets the branch to the server's stack even when that
	// drops local commits no review covers: a contributor taking a
	// maintainer's edit to their lane over work they had not pushed. The
	// dropped tip is kept under refs/gitstack/backup/ and named.
	TakeRemote bool

	// abandon abandons a review on the server; Run binds it. nil leaves
	// a dropped carve open and names it instead (see retireDroppedCarves).
	abandon func(ctx context.Context, reviewID, reason string) error
	// replaced asks the server which commits a history rewrite replaced;
	// Run binds it. nil asks nothing.
	replaced replacedFunc
}

// Run is the package entrypoint wired up by cmd/gs. It reconciles the local
// manifest with the server and, unless opts.ManifestOnly is set, rebases the
// stack onto a moved base (origin/<trunk>) and pushes the result.
func Run(ctx context.Context, cfg *config.Config, repo, workdir string, w io.Writer, opts Opts) error {
	// Refuse to start a fresh sync while any rebase is already paused — a bare
	// `gs sync` must not silently continue someone else's (or its own) rebase.
	if st, _ := gsstate.Read(workdir); st != nil && st.Kind == gsstate.KindRebaseInProgress {
		if st.Operation == gsstate.OpSyncRestack {
			return repostate.RecoveryErr("a sync rebase is already in progress",
				"gs sync --continue   (or 'gs sync --abort' to discard)")
		}
		return repostate.RecoveryErr("a rebase is already in progress", resumeHint(st.Operation))
	}
	client := reviewclient.New(cfg)
	server := func(branch string) (fetchFunc, branchReviewsFunc) {
		fetch := memoFetch(func(ctx context.Context) (*reviewclient.BranchManifest, error) {
			return reviewclient.FetchBranch(ctx, client, repo, branch)
		})
		reviews := memoBranchReviews(func(ctx context.Context) ([]reviewclient.ReviewSummary, error) {
			return reviewclient.BranchReviews(ctx, client, repo, branch)
		})
		return fetch, reviews
	}
	opts.abandon = func(ctx context.Context, reviewID, reason string) error {
		return client.Do(ctx, "POST", "/repos/"+repo+"/reviews/"+reviewID+"/abandon", map[string]any{"reason": reason}, nil)
	}
	opts.replaced = serverReplaced(client, repo)
	return runSync(ctx, workdir, w, opts, server, defaultRestackPush)
}

// fetchFunc fetches the server's manifest for the branch it is bound to.
type fetchFunc = func(context.Context) (*reviewclient.BranchManifest, error)

// serverFunc binds the server lookups a sync makes to the branch it syncs.
type serverFunc func(branch string) (fetchFunc, branchReviewsFunc)

// runSync is Run after the paused-rebase guard, with the server and the
// restack push injected so tests can drive it offline. A detached HEAD on
// the stack (gs checkout R<n>) is synced from the branch and put back on the
// same review afterwards (see attachDetachedStack).
func runSync(ctx context.Context, workdir string, w io.Writer, opts Opts, server serverFunc, pushFn restackPushFn) error {
	pos, err := attachDetachedStack(ctx, workdir, opts)
	if err != nil {
		return err
	}
	err = syncBranch(ctx, workdir, w, opts, server, pushFn)
	if pos != nil {
		if note := pos.restore(ctx, workdir); note != "" {
			if _, werr := io.WriteString(w, note); err == nil {
				err = werr
			}
		}
	}
	return err
}

// syncBranch reconciles the manifest of the current branch and brings the
// stack onto its moved base.
func syncBranch(ctx context.Context, workdir string, w io.Writer, opts Opts, server serverFunc, pushFn restackPushFn) error {
	branch, err := currentBranch(ctx, workdir)
	if err != nil {
		return err
	}
	if err := moveOver(ctx, workdir, branch, w, opts); err != nil {
		return err
	}
	fetch, reviews := server(branch)
	// gs sync --abort puts back the manifest as it was before the sync.
	var snapshot []byte
	local, _ := manifest.LoadForBranch(workdir, branch)
	if local != nil {
		snapshot, _ = manifest.MarshalPersistent(local)
	}
	// Name what --discard-local-edits is about to drop, before the reconcile
	// overwrites the local manifest that holds it.
	var (
		dropped   repostate.StackEdit
		serverMan *manifest.Manifest
	)
	if opts.DiscardLocalEdits && local != nil {
		if bm, ferr := fetch(ctx); ferr == nil && bm != nil && bm.Manifest != nil {
			dropped, serverMan = repostate.UnpushedStackEdit(ctx, workdir, branch, local, bm, reviews), bm.Manifest
		}
	}
	// Reviews that landed behind this clone's back come off the bottom of the
	// stack before the reconcile, which would otherwise keep them.
	droppedNote, handled, err := landedRowsStep(ctx, workdir, opts, fetch, reviews, pushFn)
	if handled || err != nil {
		if err != nil {
			return err
		}
		_, err = io.WriteString(w, droppedNote)
		return err
	}
	out, err := runWith(ctx, workdir, fetch, reviews, opts)
	if err != nil {
		return err
	}
	// Retire the reviews the dropped change carved. A heal can keep the
	// local stack instead ("next: gs push"); retireDroppedCarves leaves
	// alone every review the local manifest still lists.
	kept, _ := manifest.LoadForBranch(workdir, branch)
	discardNote := editDiscardNote(dropped, retireDroppedCarves(ctx, dropped, serverMan, kept, reviews, opts.abandon))
	// What the sync adopted is what the next lane push leases on.
	if t := lane.For(ctx, workdir, branch); t.IsLane() {
		if lerr := lane.FetchLease(ctx, workdir, "origin", t); lerr != nil {
			fmt.Fprintf(w, "warning: could not read the server's manifest for %s: %v\n", branch, lerr)
		}
	}

	// After reconciling with the server, finish a server rebase that stopped
	// part way, or else rebase the stack onto a moved base.
	restackMsg, handled, err := partialRestackStep(ctx, workdir, opts.ManifestOnly, reviews, snapshot, pushFn)
	if err != nil {
		return err
	}
	if !handled {
		restackMsg, err = restackStep(ctx, workdir, opts.ManifestOnly, pushFn)
		if err != nil {
			return err
		}
	}
	_, err = io.WriteString(w, droppedNote+discardNote+composeSyncOutput(out, restackMsg))
	return err
}

// composeSyncOutput merges the manifest-reconcile output with the restack
// output. When the restack actually rebased (and pushed), advisories emitted
// by run are superseded by the "rebased ..." outcome: the byte-equal path's
// "already in sync" (the sync was not a no-op after all), reconcile's "needs
// a manual rebase", and the keep-path's "next: gs push" (the restack's own
// push already published the kept manifest). Drop them so the lines don't
// contradict each other.
func composeSyncOutput(out, restackMsg string) string {
	if restackMsg != "" && (strings.Contains(out, "already in sync") ||
		strings.Contains(out, "need a manual rebase") ||
		strings.Contains(out, "next: gs push")) {
		out = ""
	}
	return out + restackMsg
}

// Continue resumes a paused `gs sync` rebase after the user staged the conflict
// resolution, then pushes the rebased stack. It only acts on a sync-initiated
// rebase; a paused commit/amend is left for its own --continue.
func Continue(ctx context.Context, workdir string, w io.Writer) error {
	if st, _ := gsstate.Read(workdir); st == nil || st.Operation != gsstate.OpSyncRestack {
		return repostate.RecoveryErr("no sync rebase to continue", "gs sync")
	}
	cres, err := commitop.Continue(ctx, workdir)
	if err != nil {
		return err
	}
	res, err := push.Push(ctx, push.Opts{Workdir: workdir})
	if err != nil {
		return err
	}
	if _, err := io.WriteString(w, "synced; stack rebased onto the base\n"); err != nil {
		return err
	}
	for _, id := range cres.Emptied {
		if _, err := fmt.Fprintf(w, "%s now changes nothing: the base and the reviews below it hold all of its changes\nnext: gs review abandon %s\n", id, id); err != nil {
			return err
		}
	}
	_, err = io.WriteString(w, res.ResolveOutcomeLines())
	return err
}

// Abort unwinds a paused `gs sync` rebase, restoring the pre-sync stack.
func Abort(ctx context.Context, workdir string, w io.Writer) error {
	if st, _ := gsstate.Read(workdir); st == nil || st.Operation != gsstate.OpSyncRestack {
		return repostate.RecoveryErr("no sync rebase to abort", "gs sync")
	}
	if err := commitop.Abort(ctx, workdir); err != nil {
		return err
	}
	_, err := io.WriteString(w, "aborted sync; stack restored\n")
	return err
}

// restackPushFn abstracts the post-rebase push so tests can drive restackOnto
// offline; production uses defaultRestackPush.
type restackPushFn func(ctx context.Context, workdir string) (*push.Result, error)

func defaultRestackPush(ctx context.Context, workdir string) (*push.Result, error) {
	return push.Push(ctx, push.Opts{Workdir: workdir})
}

// restackStep fetches origin/<base> (the stack's base: trunk unless the
// stack lands into another branch) and, when the base has moved past the
// stack, rebases the stack onto it and pushes. It returns "" (nothing to say)
// when there is no work: manifestOnly, on the base itself, detached HEAD, or
// base unchanged.
func restackStep(ctx context.Context, workdir string, manifestOnly bool, pushFn restackPushFn) (string, error) {
	if manifestOnly {
		return "", nil
	}
	branch, err := headBranch(ctx, workdir)
	if err != nil {
		return "", nil // detached HEAD: no stack branch to rebase
	}
	base := stackbase.Resolve(ctx, workdir, "origin", branch)
	if branch == base {
		return "", nil // on trunk: maybeSyncTrunk already fast-forwarded it
	}
	if err := trunk.Fetch(ctx, workdir, "origin", base); err != nil {
		return "", fmt.Errorf("fetch origin/%s: %w", base, err)
	}
	newBase, err := trunk.RevParse(ctx, workdir, "refs/remotes/origin/"+base)
	if err != nil {
		return "", err
	}
	// A stack that lands into another branch may still sit on trunk (it was
	// just retargeted): its own commits start at the trunk fork point, not
	// the base's, or the rebase would carry trunk into the base.
	var forkRefs []string
	if tb := trunk.DefaultBranch(ctx, workdir, "origin"); tb != base && tb != branch {
		_ = trunk.Fetch(ctx, workdir, "origin", tb) // best-effort: a stale ref still bounds the stack
		if gitexec.RefExists(ctx, workdir, "refs/remotes/origin/"+tb) {
			forkRefs = append(forkRefs, "refs/remotes/origin/"+tb)
		}
	}
	return restackOnto(ctx, workdir, newBase, base, pushFn, forkRefs...)
}

// restackOnto rebases the current stack onto newBase (human name baseName) and
// pushes via pushFn. forkRefs bound where the stack's own commits start (see
// commitop.RestackOnto). Split from restackStep so tests can drive it offline.
func restackOnto(ctx context.Context, workdir, newBase, baseName string, pushFn restackPushFn, forkRefs ...string) (string, error) {
	if dirty, _ := isDirty(ctx, workdir); dirty {
		return "", repostate.RecoveryErr("you have uncommitted changes",
			"commit or stash, then gs sync")
	}
	res, err := commitop.RestackOnto(ctx, workdir, newBase, forkRefs...)
	if err != nil {
		if errors.Is(err, commitop.ErrRebaseConflict) {
			return "", repostate.RecoveryErr(
				"rebasing the stack onto "+baseName+" hit a conflict",
				"resolve, gs add <files>, then gs sync --continue   (or 'gs sync --abort' to discard)")
		}
		return "", err
	}
	if len(res.Rebased) == 0 {
		return "", nil // base did not move past the stack
	}
	pres, err := pushFn(ctx, workdir)
	if err != nil {
		// The local rebase already succeeded (branch moved, pending-force set),
		// so surface that and point at the finishing step — a bare `gs sync`
		// would now no-op (base already current) and not retry the push.
		return "", repostate.RecoveryErr(
			fmt.Sprintf("the stack was rebased onto %s locally, but pushing failed: %v", baseName, err),
			"gs push")
	}
	msg := fmt.Sprintf("rebased %s onto %s\n", strings.Join(res.Rebased, " "), baseName)
	if pres != nil {
		msg += pres.ResolveOutcomeLines()
	}
	return msg, nil
}

// resumeHint names the resume command for a non-sync paused rebase.
func resumeHint(op gsstate.OperationKind) string {
	switch op {
	case gsstate.OpAmendReplace:
		return "gs amend --continue   (or 'gs amend --abort' to discard)"
	case gsstate.OpRevert:
		return "gs revert --continue   (or 'gs revert --abort' to discard)"
	default:
		return "gs commit --continue   (or 'gs commit --abort' to discard)"
	}
}

// run is the testable inner loop. It takes a fetcher that has already been
// closed over the branch+repo so the test can inject a fake server response
// without faking the HTTP layer.
func run(ctx context.Context, workdir string, fetch func(context.Context) (*reviewclient.BranchManifest, error)) (string, error) {
	return runWith(ctx, workdir, fetch, nil, Opts{})
}

// branchReviewsFunc lists every review on the branch in any status (open,
// landed, abandoned) with its patchsets' commits. nil skips the lookups that
// need it.
type branchReviewsFunc func(context.Context) ([]reviewclient.ReviewSummary, error)

// lister adapts f, which is bound to branch, to repostate's per-branch
// lister shape; asking about any other branch is an error, never a wrong
// answer. A nil f stays nil so repostate skips the server question.
func (f branchReviewsFunc) lister(branch string) repostate.BranchReviewsFunc {
	if f == nil {
		return nil
	}
	return func(ctx context.Context, b string) ([]reviewclient.ReviewSummary, error) {
		if b != branch {
			return nil, fmt.Errorf("review list is bound to %s, not %s", branch, b)
		}
		return f(ctx)
	}
}

// memoFetch wraps a server-manifest fetch so a sync asks the server once.
func memoFetch(f func(context.Context) (*reviewclient.BranchManifest, error)) func(context.Context) (*reviewclient.BranchManifest, error) {
	var (
		done bool
		out  *reviewclient.BranchManifest
		err  error
	)
	return func(ctx context.Context) (*reviewclient.BranchManifest, error) {
		if !done {
			out, err = f(ctx)
			done = true
		}
		return out, err
	}
}

// memoBranchReviews wraps f so the server is asked at most once per sync, and
// only when a path actually needs the list.
func memoBranchReviews(f branchReviewsFunc) branchReviewsFunc {
	var (
		done bool
		out  []reviewclient.ReviewSummary
		err  error
	)
	return func(ctx context.Context) ([]reviewclient.ReviewSummary, error) {
		if !done {
			out, err = f(ctx)
			done = true
		}
		return out, err
	}
}

// runWith is run plus the branch-reviews lookup that lets a reset drop local
// commits the server already keeps (see adoptRecordedOrphans) and lets a
// carve that never held the server's rows adopt them (see
// healMissingServerRows). opts.DiscardLocalEdits lets it adopt the server's stack
// over an unpushed local stack edit (see repostate.UnpushedStackEdit).
func runWith(ctx context.Context, workdir string, fetch func(context.Context) (*reviewclient.BranchManifest, error), reviews branchReviewsFunc, opts Opts) (string, error) {
	discardLocal := opts.DiscardLocalEdits
	local, lerr := manifest.Load(workdir)
	if lerr != nil && !errors.Is(lerr, manifest.ErrNotFound) {
		return "", lerr
	}

	branch, _ := currentBranch(ctx, workdir)

	// Ownership guard: the manifest file is a single slot per worktree and may
	// hold another branch's state (the user switched branches with plain git).
	// Sync reconciles only the current branch, so a foreign manifest is out of
	// scope: never compare it against this branch's server state and never
	// clear it — between `gs review create` and the next `gs push` it is the
	// only copy of the new review's stack row.
	var foreignNote string
	foreignUnpushed := ""
	if local != nil && branch != "" && local.Branch != "" && local.Branch != branch {
		foreignNote = fmt.Sprintf("leaving manifest for %s in place (currently on %s)\n", local.Branch, branch)
		if len(local.Reviews) > 0 && !repostate.ManifestMirrored(ctx, workdir, local) {
			foreignUnpushed = local.Branch
		}
		local = nil
	}

	hadPushRejected := false
	if pr, _ := manifest.LoadPushRejected(workdir); pr != nil {
		// A block is nothing a sync repairs, and it drops the blocked
		// user's lanes: say so rather than read the branch as landed.
		if pr.Code == "blocked" {
			return "", &repostate.Recovery{Msg: pr.Reason, Code: "blocked"}
		}
		hadPushRejected = true
	}

	bm, err := fetch(ctx)
	if err != nil {
		if reviewclient.IsErrorCode(err, "branch_not_found") {
			out, herr := handleBranchNotFound(ctx, workdir, branch, local, hadPushRejected, reviews)
			if herr != nil {
				return "", herr
			}
			return foreignNote + out, nil
		}
		return "", fmt.Errorf("fetch server manifest: %w", err)
	}

	if bm == nil || bm.Manifest == nil {
		// No review state on the server for this branch. When that branch is
		// trunk (the remote's default branch), the user is here after landing a
		// stack — bring the local trunk up to date with the remote before the
		// manifest bookkeeping, so a refusal (dirty tree, unlanded local
		// commits) changes nothing.
		trunkMsg, terr := maybeSyncTrunk(ctx, workdir)
		if terr != nil {
			return "", terr
		}
		var b strings.Builder
		if local != nil {
			hadReviews := len(local.Reviews) > 0
			// "Server has no manifest" has two very different readings. A
			// mirrored local manifest (the server saw it at some point) means
			// the stack landed and this copy is stale bookkeeping — clear it.
			// An UNMIRRORED one with reviews is a carve the server has never
			// seen (`gs review create --no-push`): the file is the only copy
			// of the stack mapping, and clearing it would destroy the carve.
			// Keep it and point at the push that publishes it, unless the
			// server lists every review in it as landed or abandoned: that
			// push would be refused, and its refusal points back here.
			if hadReviews && !repostate.ManifestMirrored(ctx, workdir, local) &&
				!repostate.ManifestRetired(ctx, local, reviews.lister(branch)) {
				_ = manifest.ClearPushRejected(workdir)
				b.WriteString("local stack has changes the server has not seen; keeping local manifest\nnext: gs push\n")
				b.WriteString(trunkMsg)
				return foreignNote + b.String(), nil
			}
			if err := manifest.Clear(workdir); err != nil {
				return "", err
			}
			repostate.ClearManifestMirrorRef(ctx, workdir, branch)
			b.WriteString("cleared local manifest (server has no reviews on this branch)\n")
			if hadReviews && trunkMsg == "" {
				// The cleared manifest had reviews and the server now reports
				// none: the whole stack landed. Move the branch onto the base
				// tip so ancestry-based tools see it as merged.
				b.WriteString(reconcileLandedBranch(ctx, workdir, branch,
					stackbase.ForManifest(ctx, workdir, "origin", branch, local)))
			}
		}
		_ = manifest.ClearPushRejected(workdir)
		b.WriteString(trunkMsg)
		if b.Len() == 0 {
			return foreignNote + "already in sync\n", nil
		}
		return foreignNote + b.String(), nil
	}

	if local != nil {
		localBlob, lerr := manifest.MarshalBlob(local)
		serverBlob, serr := manifest.MarshalBlob(bm.Manifest)
		if lerr == nil && serr == nil && bytes.Equal(localBlob, serverBlob) {
			// Byte-equal manifests are not the whole story: the BRANCH REF
			// can disagree with the branch_tip both manifests record — an
			// interrupted server-side rebase or a pre-fix abandon-of-top left
			// refs/heads/<branch> behind. "already in sync" here wedged the
			// branch permanently: the push hook rejects on the tip mismatch
			// and pointed back at this very command. When either the local
			// branch ref or (behind the push-rejected latch) the remote
			// branch ref resolves to something other than branch_tip, fall
			// through to the reconcile, which resets the local branch
			// (guarded against orphaning uncovered commits) and arms
			// pending-force so the next push repairs the server's ref.
			if !branchRefsDivergedFromTip(ctx, workdir, branch, local.BranchTip, hadPushRejected) {
				_ = manifest.ClearPushRejected(workdir)
				_ = repostate.UpdateManifestMirrorRef(ctx, workdir, branch, serverBlob)
				return "already in sync\n", nil
			}
		}
	}

	// Server differs from local with a non-nil manifest: a restack or drift.
	// Reconciling persists the server manifest into the single manifest slot;
	// when that slot holds another branch's UNPUSHED carve, the save would
	// destroy the only copy of that stack mapping — refuse and name the way
	// out. A mirrored foreign manifest is recoverable, so reconcile may
	// overwrite it.
	if foreignUnpushed != "" {
		return "", repostate.RecoveryErr(
			fmt.Sprintf("the manifest slot holds an unpushed stack for %s; syncing %s would overwrite it", foreignUnpushed, branch),
			fmt.Sprintf("gs checkout %s && gs push   (publish the stack, then re-run gs sync here)", foreignUnpushed),
		)
	}
	out, rerr := reconcileWith(ctx, workdir, branch, local, bm, reviews, discardLocal, opts.TakeRemote)
	if rerr != nil {
		return "", rerr
	}
	return foreignNote + out, nil
}

func handleBranchNotFound(ctx context.Context, workdir, branch string, local *manifest.Manifest, hadPushRejected bool, reviews branchReviewsFunc) (string, error) {
	trunkMsg, terr := maybeSyncTrunk(ctx, workdir)
	if terr != nil {
		return "", terr
	}
	branchLabel := branch
	if branchLabel == "" {
		branchLabel = "the current branch"
	}
	// The mirror ref is deleted below, so a manifest kept here can never
	// again read as server-seen. Keep it only when it may be live work: a
	// stack whose reviews the server lists as landed or abandoned (the
	// branch was deleted after its stack landed) is leftover bookkeeping, and
	// keeping it would block every other branch in the clone.
	landed := local != nil && len(local.Reviews) > 0 && repostate.ManifestRetired(ctx, local, reviews.lister(branch))
	if local != nil && (len(local.Reviews) == 0 || landed) {
		if err := manifest.Clear(workdir); err != nil {
			return "", err
		}
	}
	_ = manifest.ClearPushRejected(workdir)
	_ = manifest.RemovePendingForce(workdir, branch)
	repostate.ClearManifestMirrorRef(ctx, workdir, branch)
	if t := lane.For(ctx, workdir, branch); t.IsLane() {
		// The server retired the lane (its stack landed, or a maintainer
		// dropped it): the manifest gs leased on is gone, and the next
		// push leases on its absence.
		_ = lane.SetLease(ctx, workdir, t, "")
	}
	if trunkMsg != "" {
		// On trunk the absence of server branch state is expected, and "next:
		// gs push" would be wrong advice — report only the trunk update.
		return trunkMsg, nil
	}
	if landed {
		// The branch was deleted after its stack landed (a web land that
		// deleted it, gs repo prune, a lane retired by its land): reconcile
		// it as a landed branch the server kept, which resets it when the
		// stack's content is all upstream and says so when commits on top
		// are not.
		if note := reconcileLandedBranch(ctx, workdir, branch, stackbase.ForManifest(ctx, workdir, "origin", branch, local)); note != "" {
			return note, nil
		}
		return fmt.Sprintf("%s was deleted on the server after its stack landed\nnext: gs cleanup\n", branchLabel), nil
	}
	msg := fmt.Sprintf("server has no branch state for %s; nothing to sync", branchLabel)
	if hadPushRejected {
		msg = fmt.Sprintf("server has no branch state for %s; cleared last-push recovery marker", branchLabel)
	}
	return msg + "\nnext: gs push\n", nil
}

// maybeSyncTrunk brings the local trunk branch up to date with the remote when
// `gs sync` runs on trunk itself. The post-land flow ends with the stack on
// the remote default branch; users who check out trunk and sync expect it to
// move. It returns ("", nil) when not applicable: HEAD detached or not on the
// remote's default branch, or no origin remote configured.
//
// The move follows cleanup's checkoutBase safety rules via the shared trunk
// package: fast-forward when possible; when local trunk has diverged, reset it
// only if a read-only merge-tree check proves its unique commits are already
// landed upstream (the squash-land case); otherwise refuse. Any refusal
// happens before refs or the working tree change.
func maybeSyncTrunk(ctx context.Context, workdir string) (string, error) {
	const remote = "origin"
	if exec.CommandContext(ctx, "git", "-C", workdir, "remote", "get-url", remote).Run() != nil {
		return "", nil
	}
	head, err := headBranch(ctx, workdir)
	if err != nil {
		// Detached HEAD: there is no checked-out trunk to move.
		return "", nil
	}
	base := trunk.DefaultBranch(ctx, workdir, remote)
	if head != base {
		return "", nil
	}
	if err := trunk.Fetch(ctx, workdir, remote, base); err != nil {
		return "", fmt.Errorf("fetch %s/%s: %w", remote, base, err)
	}
	baseRef := "refs/remotes/" + remote + "/" + base
	localSHA, err := trunk.RevParse(ctx, workdir, "refs/heads/"+base)
	if err != nil {
		return "", err
	}
	remoteSHA, err := trunk.RevParse(ctx, workdir, baseRef)
	if err != nil {
		return "", err
	}
	if localSHA == remoteSHA {
		return fmt.Sprintf("%s is up to date with %s/%s\n", base, remote, base), nil
	}
	dirty, derr := isDirty(ctx, workdir)
	if derr != nil {
		return "", fmt.Errorf("check working tree: %w", derr)
	}
	if dirty {
		return "", errors.New("you have uncommitted changes; commit or stash, then gs sync")
	}
	short := remoteSHA
	if len(short) >= 12 {
		short = short[:12]
	}
	if !trunk.Diverged(ctx, workdir, "refs/heads/"+base, baseRef) {
		if out, err := exec.CommandContext(ctx, "git", "-C", workdir, "merge", "--ff-only", "-q", baseRef).CombinedOutput(); err != nil {
			return "", fmt.Errorf("fast-forward %s to %s/%s: %w\n%s", base, remote, base, err, strings.TrimSpace(string(out)))
		}
		return fmt.Sprintf("fast-forwarded %s to %s/%s (%s)\n", base, remote, base, short), nil
	}
	if trunk.ChangesLanded(ctx, workdir, base, baseRef) {
		if err := resetHard(ctx, workdir, remoteSHA); err != nil {
			return "", fmt.Errorf("reconcile %s to %s/%s: %w", base, remote, base, err)
		}
		return fmt.Sprintf("reconciled %s to %s/%s (local commits already landed upstream)\n", base, remote, base), nil
	}
	return "", fmt.Errorf("local %s has diverged from %s/%s and carries commits not present upstream; refusing to discard them automatically\n"+
		"next: gs switch -c <branch>   (puts your commits on a branch of their own)\n"+
		"      then gs sync, gs review create -t \"...\", and land it; gs cleanup then brings %s back to %s/%s", base, remote, base, base, remote, base)
}

// reconcileLandedBranch is the terminal-land counterpart of reconcile: after
// the FINAL review on a branch lands, the server clears its branch state and
// the local branch ref is left at the pre-squash commits, where ancestry
// checks (`git branch --merged`, worktree managers, editor integrations)
// wrongly report unmerged work. When it is provably safe, reset the branch
// to the base tip and record pending-force (the remote branch ref still
// holds the old SHAs, so the next push must force-with-lease).
//
// Safe means ALL of: HEAD is attached to the branch in this worktree (a
// branch checked out elsewhere cannot be reset without desyncing that
// worktree), the tree is clean, and a read-only merge-tree check proves the
// stack's own content is already upstream — unpushed commits on top fail
// that check and are never discarded. Commits the branch shares with
// origin/<trunk> are not the stack's (a stack retargeted to a release branch
// can still sit on main) and are not judged.
//
// The land already succeeded, so every guard failure returns a note instead
// of an error. base is the branch the stack landed into.
func reconcileLandedBranch(ctx context.Context, workdir, branch, base string) string {
	const remote = "origin"
	if exec.CommandContext(ctx, "git", "-C", workdir, "remote", "get-url", remote).Run() != nil {
		return ""
	}
	if base == "" || base == branch {
		return ""
	}
	if head, err := headBranch(ctx, workdir); err != nil || head != branch {
		return fmt.Sprintf("stack landed; %s not reset (not checked out here)\nnext: gs cleanup %s\n", branch, branch)
	}
	if err := trunk.Fetch(ctx, workdir, remote, base); err != nil {
		return fmt.Sprintf("stack landed; %s not reset (fetch %s/%s failed: %v)\n", branch, remote, base, err)
	}
	baseRef := "refs/remotes/" + remote + "/" + base
	if !gitexec.RefExists(ctx, workdir, baseRef) {
		return ""
	}
	if dirty, derr := isDirty(ctx, workdir); derr != nil || dirty {
		return fmt.Sprintf("stack landed; %s not reset (uncommitted changes)\nnext: commit or stash, then gs sync\n", branch)
	}
	if !trunk.StackChangesLanded(ctx, workdir, branch, baseRef, stackbase.ForkRefs(ctx, workdir, remote, branch)...) {
		return fmt.Sprintf("stack landed; %s not reset (it has commits whose content is not on %s)\n", branch, base)
	}
	target, err := trunk.RevParse(ctx, workdir, baseRef)
	if err != nil {
		return ""
	}
	if err := resetHard(ctx, workdir, target); err != nil {
		return fmt.Sprintf("stack landed; reset of %s failed: %v\n", branch, err)
	}
	if err := manifest.AddPendingForce(workdir, branch); err != nil {
		return fmt.Sprintf("reconciled %s to %s/%s, but recording pending force failed: %v\n", branch, remote, base, err)
	}
	short := target
	if len(short) >= 12 {
		short = short[:12]
	}
	return fmt.Sprintf("reconciled %s to %s/%s (%s) - stack landed\n", branch, remote, base, short)
}

// reconcile handles the "server differs, manifest non-nil" case: it resets the
// local branch to the server's rebased top tip (clean path), refuses on a dirty
// tree, and leaves needs_rebase reviews for the author. It always persists the
// server manifest JSON + manifest ref except on the dirty-tree refusal. local
// is the clone's own manifest (nil when absent or foreign) — used to recognize
// a stack that is simply ahead of the server after a failed push, and to keep
// a stack edit the server never saw (see repostate.UnpushedStackEdit).
func reconcile(ctx context.Context, workdir, branch string, local *manifest.Manifest, bm *reviewclient.BranchManifest, reviews branchReviewsFunc) (string, error) {
	return reconcileWith(ctx, workdir, branch, local, bm, reviews, false, false)
}

// reconcileWith is reconcile; discardLocal lets it adopt the server's
// manifest over an unpushed stack edit instead of keeping it or refusing.
func reconcileWith(ctx context.Context, workdir, branch string, local *manifest.Manifest, bm *reviewclient.BranchManifest, reviews branchReviewsFunc, discardLocal, takeRemote bool) (string, error) {
	// (a) Dirty-tree guard FIRST — change NOTHING on refusal. A failed status
	// check must surface as an error: treating it as "clean" would let a
	// destructive reset proceed against an unknown working-tree state.
	dirty, derr := isDirty(ctx, workdir)
	if derr != nil {
		return "", fmt.Errorf("check working tree: %w", derr)
	}
	if dirty {
		return "", errors.New("you have uncommitted changes; commit or stash, then gs sync")
	}

	// (b) Any open reviews flagged needs_rebase?
	var flagged []reviewclient.ReviewSummary
	for _, r := range bm.Reviews {
		if r.NeedsRebase {
			flagged = append(flagged, r)
		}
	}

	// A stack edit the server never saw (a split, fold, or reorder whose
	// push did not happen): adopting the server's manifest would drop it,
	// and for a fold the reset below would even take the folded commits off
	// the branch. When the server has not moved since this clone last saw
	// it, the local manifest is simply ahead: keep it, and the restack
	// carries it and its push publishes it. When the server moved too,
	// refuse and name the edit. Every path below that writes the server
	// manifest over the local one checks again before it does.
	edit := repostate.UnpushedStackEdit(ctx, workdir, branch, local, bm, reviews)
	if edit.Change != "" && !discardLocal {
		if !edit.ServerUnchanged {
			return "", editRefusal(edit)
		}
		if head, herr := headBranch(ctx, workdir); herr == nil && head == branch {
			if sha, serr := trunk.RevParse(ctx, workdir, "HEAD"); serr == nil && sha == local.BranchTip {
				_ = manifest.ClearPushRejected(workdir)
				return fmt.Sprintf("local stack has changes the server has not seen (%s); keeping local manifest\nnext: gs push\n", edit.Change), nil
			}
		}
		// Otherwise the branch is not where the local manifest says (say,
		// commits above the stack): let the guards below explain, refusing
		// before any write.
	}

	saveManifest := func() error {
		if err := manifest.Save(workdir, bm.Manifest); err != nil {
			return err
		}
		_ = manifest.ClearPushRejected(workdir)
		if blob, mberr := manifest.MarshalBlob(bm.Manifest); mberr == nil {
			_ = repostate.UpdateManifestMirrorRef(ctx, workdir, branch, blob)
		}
		return nil
	}

	if len(flagged) > 0 {
		if edit.Change != "" && !discardLocal {
			return "", editRefusal(edit)
		}
		// Conflict path: do NOT move refs/heads/<branch>. Still save the
		// server manifest so the local view tracks the server.
		if err := saveManifest(); err != nil {
			return "", err
		}
		var b strings.Builder
		fmt.Fprintf(&b, "synced manifest; %d review(s) need a manual rebase (branch not reset):\n", len(flagged))
		for _, r := range flagged {
			onto := r.RebaseOntoSHA
			if len(onto) >= 12 {
				onto = onto[:12]
			}
			fmt.Fprintf(&b, "  %s needs rebase onto %s; rebase locally then gs push\n", render.SafeLine(r.ReviewID), render.SafeLine(onto))
		}
		return b.String(), nil
	}

	// Clean path: reset the branch to the new top tip.
	target := bm.Manifest.BranchTip
	if target == "" {
		// No tip to reset to (degenerate); just persist the manifest.
		if edit.Change != "" && !discardLocal {
			return "", editRefusal(edit)
		}
		if err := saveManifest(); err != nil {
			return "", err
		}
		return fmt.Sprintf("synced %d review(s) from server\n", len(bm.Manifest.Reviews)), nil
	}

	if !objectExists(ctx, workdir, target) {
		// Materialize the rebased commits by fetching the top open review's
		// latest patchset pin. That tip's history contains all lower commits.
		var fetchErr error
		if topID, num, ok := topOpenReviewPatchset(bm); ok {
			ref := fmt.Sprintf("refs/gitstack/reviews/%s/patchsets/%d", topID, num)
			fetchErr = gitFetchRef(ctx, workdir, ref)
		}
		if !objectExists(ctx, workdir, target) {
			if fetchErr != nil {
				return "", fmt.Errorf("server tip %s not found locally; fetch failed: %w; cannot reset %s", target, fetchErr, branch)
			}
			return "", fmt.Errorf("server tip %s not found locally after fetch; cannot reset %s", target, branch)
		}
	}

	// `reset --hard` moves whatever HEAD points at. The branch name may have
	// come from currentBranch's LoadLastBranch fallback (detached HEAD), so a
	// reset here could clobber the wrong ref while we claim to reset <branch>.
	// Refuse unless HEAD is actually on the target branch.
	head, herr := headBranch(ctx, workdir)
	if herr != nil || head != branch {
		return "", fmt.Errorf("gs sync: HEAD is not on %s (on %q); checkout %s before syncing", branch, head, branch)
	}

	// Data-loss guard: resetting to the server tip discards every local commit
	// not reachable from it. That is correct for a normal restack (the local
	// branch holds pre-rebase duplicates whose content is already on the server
	// tip), but a committed-but-uncovered local commit — e.g. work committed
	// after the last push, then a rejected push that routed the user here — is
	// not on the server at all and would be orphaned silently. Detect that and
	// refuse, naming the SHA(s) and how to recover, before touching any ref.
	// Commits on origin/<trunk> or origin/<base> (before or after a retarget)
	// are on the server already: a reset that drops them loses nothing.
	bases := []string{bm.Manifest.Base}
	if local != nil {
		bases = append(bases, local.Base)
	}
	forkRefs := stackbase.ForkRefs(ctx, workdir, "origin", branch, bases...)
	orphans, oerr := orphanRisk(ctx, workdir, branch, target, forkRefs)
	if oerr != nil {
		return "", fmt.Errorf("check for commits a reset would discard: %w", oerr)
	}
	// Local-only commits that are recorded versions of this branch's reviews
	// (pre-land copies of landed reviews, an abandoned review, superseded
	// patchsets) are pinned on the server, so the reset loses nothing.
	var dropped []string
	if len(orphans) > 0 {
		if ids, ok := adoptRecordedOrphans(ctx, workdir, target, forkRefs, reviews); ok {
			dropped, orphans = ids, nil
		}
	}
	backup := ""
	if len(orphans) > 0 && !takeRemote {
		msg, healed, herr := healAheadOfServer(ctx, workdir, branch, local, bm, reviews)
		if herr != nil {
			return "", herr
		}
		if healed {
			return msg, nil
		}
		picks, lines := localOnlyCommits(ctx, workdir, target, forkRefs, orphans, reviews)
		if t := lane.For(ctx, workdir, branch); t.IsLane() {
			return "", errors.New(laneTakeRemoteRefusal(ctx, branch, lines, picks, t, reviews))
		}
		return "", errors.New(orphanRefusal(branch, target, lines, picks))
	}
	var picks []string
	if len(orphans) > 0 {
		// gs sync --take-remote: the server's stack wins; keep the local
		// tip where the user can get it back.
		picks, _ = localOnlyCommits(ctx, workdir, target, forkRefs, orphans, reviews)
		var berr error
		if backup, berr = keepBackup(ctx, workdir, branch); berr != nil {
			return "", fmt.Errorf("keep the local commits before taking the server's stack: %w", berr)
		}
	}

	if edit.Change != "" && !discardLocal {
		return "", editRefusal(edit)
	}

	// When HEAD already sits at the target the "reset" below is a no-op: the
	// divergence being repaired is the SERVER's branch ref, and
	// saying "reset <branch>" would claim a local move that never happened.
	alreadyAtTarget := false
	if head, herr := trunk.RevParse(ctx, workdir, "HEAD"); herr == nil && head == target {
		alreadyAtTarget = true
	}

	if err := resetHard(ctx, workdir, target); err != nil {
		return "", fmt.Errorf("reset %s to %s: %w", branch, target, err)
	}

	// The reset rewrote the local branch to the server's rebased history, which
	// has diverged from the branch ref still on the server. Record pending-force
	// so the author's next `gs push` force-updates the branch automatically
	// (with --force-with-lease) — no manual --force needed.
	if err := manifest.AddPendingForce(workdir, branch); err != nil {
		return "", fmt.Errorf("record pending force for %s: %w", branch, err)
	}
	// The pending force is a force-with-lease armed from
	// refs/remotes/origin/<branch>. A server that moves the branch onto the
	// rebased stack after a partial land leaves that ref naming the pre-land
	// tip, so the next push would be rejected ("remote ref changed").
	// Refresh it; best-effort, as offline the push fails on the network anyway.
	_ = trunk.FetchStack(ctx, workdir, "origin", branch)

	if err := saveManifest(); err != nil {
		return "", err
	}

	short := target
	if len(short) >= 12 {
		short = short[:12]
	}
	if alreadyAtTarget {
		return fmt.Sprintf("synced %d review(s); %s already at %s; the server branch ref is stale\nnext: gs push   (repairs the server branch ref)\n",
			len(bm.Manifest.Reviews), branch, short), nil
	}
	msg := fmt.Sprintf("synced %d review(s); reset %s to %s\n", len(bm.Manifest.Reviews), branch, short)
	if backup != "" {
		msg += fmt.Sprintf("took the server's stack; your local commits are kept at %s\n", backup)
		if len(picks) > 0 {
			msg += fmt.Sprintf("next: gs pick %s, then gs push   (brings them back on top of the stack)\n", strings.Join(picks, " "))
		}
	}
	if len(dropped) > 0 {
		msg += fmt.Sprintf("dropped old local copies of %s (the server keeps every version)\n", strings.Join(dropped, ", "))
	}
	return msg, nil
}

// recordedCommits maps each commit of every patchset of reviews to its review
// ID.
func recordedCommits(reviews []reviewclient.ReviewSummary) map[string]string {
	out := map[string]string{}
	for _, r := range reviews {
		for _, ps := range r.Patchsets {
			if ps.TipSHA != "" {
				out[ps.TipSHA] = r.ReviewID
			}
			for _, sha := range ps.CommitSHAs {
				out[sha] = r.ReviewID
			}
		}
	}
	return out
}

// adoptRecordedOrphans reports whether every commit a reset to target would
// discard is a recorded version of one of this branch's reviews, returning
// those review IDs in order. Commits forkRefs reach are on the server
// already and are not asked about. Any unrecognized commit, or a failed
// lookup, keeps the data-loss refusal.
func adoptRecordedOrphans(ctx context.Context, workdir, target string, forkRefs []string, reviews branchReviewsFunc) ([]string, bool) {
	if reviews == nil {
		return nil, false
	}
	args := append([]string{"-C", workdir, "rev-list", "--reverse", "--end-of-options", "HEAD"}, excluded(target, forkRefs)...)
	out, err := exec.CommandContext(ctx, "git", args...).Output()
	if err != nil {
		return nil, false
	}
	list, err := reviews(ctx)
	if err != nil {
		return nil, false
	}
	known := recordedCommits(list)
	var ids []string
	seen := map[string]bool{}
	for _, sha := range strings.Fields(string(out)) {
		id, ok := known[sha]
		if !ok {
			return nil, false
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, len(ids) > 0
}

// topOpenReviewPatchset returns the top open review's ID and its latest
// patchset number, matched from bm.Reviews by the last manifest row's ReviewID.
func topOpenReviewPatchset(bm *reviewclient.BranchManifest) (string, int, bool) {
	if bm == nil || bm.Manifest == nil || len(bm.Manifest.Reviews) == 0 {
		return "", 0, false
	}
	topID := bm.Manifest.Reviews[len(bm.Manifest.Reviews)-1].ReviewID
	for _, r := range bm.Reviews {
		if r.ReviewID != topID {
			continue
		}
		num := 0
		for _, ps := range r.Patchsets {
			if ps.Num > num {
				num = ps.Num
			}
		}
		if num == 0 {
			return "", 0, false
		}
		return topID, num, true
	}
	return "", 0, false
}

// isDirty reports whether the working tree has uncommitted changes to TRACKED
// files (staged or unstaged), via `git status --porcelain --untracked-files=no`.
//
// Untracked files are deliberately ignored: the reconcile only ever runs
// `git reset --hard`, which rewrites tracked files but leaves untracked files
// in place. Refusing on untracked files would block without protecting
// anything — they survive the reset (this also tolerates the untracked
// `.gitignore` that older gs versions left in a fresh checkout).
// Dirty reports whether workdir has uncommitted changes to tracked files,
// the changes every sync refuses to touch.
func Dirty(ctx context.Context, workdir string) (bool, error) {
	return isDirty(ctx, workdir)
}

func isDirty(ctx context.Context, workdir string) (bool, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", workdir, "status", "--porcelain", "--untracked-files=no").Output()
	if err != nil {
		return false, err
	}
	return len(bytes.TrimSpace(out)) > 0, nil
}

// orphanRisk returns the commits a reset of branch to target would discard
// without recovering them anywhere: commits reachable from HEAD but from
// neither target nor forkRefs (the remote branches the stack may sit on,
// whose commits the server keeps) whose changes are NOT already present on
// target. It returns nil when the reset loses no committed work: HEAD is at
// or behind target, or every such commit is a pre-rebase duplicate of
// content target already contains (the normal server-side restack, where
// local holds the old SHAs; after a retarget the local branch also still
// holds trunk commits the new base lacks). Lines are "<short-sha> <subject>",
// oldest-first.
func orphanRisk(ctx context.Context, workdir, branch, target string, forkRefs []string) ([]string, error) {
	lines, err := commitLines(ctx, workdir, append([]string{"HEAD"}, excluded(target, forkRefs)...)...)
	if err != nil {
		return nil, err
	}
	if len(lines) == 0 {
		// HEAD is an ancestor of target (fast-forward) or equal: nothing local
		// would be left behind.
		return nil, nil
	}
	// There are commits on HEAD that target can't reach. Use the same
	// squash/rebase-aware content check `gs cleanup` uses: if target already
	// contains everything the branch introduces, those commits are duplicates
	// and the reset loses no work.
	if trunk.StackChangesLanded(ctx, workdir, branch, target, forkRefs...) {
		return nil, nil
	}
	return lines, nil
}

// healAheadOfServer recognizes the wedged-clone shape a failed push leaves
// behind: the LOCAL manifest covers the branch tip, so the stack is ahead of
// the server — an earlier push simply never arrived — not drifted under a
// foreign client. Resetting would discard finished work, so instead record
// the server's manifest as the local view (the mirror ref the push-time
// divergence guard compares against) and clear the push-rejected gate; a
// plain `gs push` then retries cleanly. The branch, working tree, and local
// manifest file are left untouched.
//
// healed=false (declined) unless ALL hold:
//   - HEAD equals the local manifest's branch tip — every local commit is
//     covered by the local stack;
//   - every server review is one this clone already tracks — a foreign review
//     ID means another client pushed; healMissingServerRows then decides
//     whether it is a carve that never held the server's rows (adopt them)
//     or genuine drift (keep the refusal);
//   - the server tip is an ancestor of HEAD (a failed push of appended work),
//     OR pending-force is recorded for the branch (a failed push after a local
//     history rewrite — restack and amend both record it, and only a
//     successful push clears it). Without this, a same-review revision pushed
//     from another clone would satisfy the two checks above and the heal would
//     ping-pong the user between gs push and gs sync instead of refusing.
//
// healed=true with a non-nil error means the shape was recognized but the
// mirror-ref write failed — the caller must surface that, not claim success,
// because the realignment IS the heal.
func healAheadOfServer(ctx context.Context, workdir, branch string, local *manifest.Manifest, bm *reviewclient.BranchManifest, reviews branchReviewsFunc) (string, bool, error) {
	if local == nil || local.BranchTip == "" || bm == nil || bm.Manifest == nil {
		return "", false, nil
	}
	head, err := trunk.RevParse(ctx, workdir, "HEAD")
	if err != nil || head != local.BranchTip {
		return "", false, nil
	}
	known := make(map[string]struct{}, len(local.Reviews))
	for _, r := range local.Reviews {
		known[r.ReviewID] = struct{}{}
	}
	for _, r := range bm.Manifest.Reviews {
		if _, ok := known[r.ReviewID]; !ok {
			return healMissingServerRows(ctx, workdir, branch, local, bm, head, reviews)
		}
	}
	if !isAncestor(ctx, workdir, bm.Manifest.BranchTip, head) && !pendingForceRecorded(workdir, branch) {
		return "", false, nil
	}
	// A pending force proves the clone rewrote its own stack, not that the
	// server still takes it: a row the server lists as landed or abandoned
	// gets the push refused, and the refusal sends the user back here.
	if hasClosedRows(ctx, local, reviews) {
		return "", false, nil
	}
	blob, berr := manifest.MarshalBlob(bm.Manifest)
	if berr != nil {
		return "", true, fmt.Errorf("recognized an ahead-of-server stack but failed to encode the server manifest: %w", berr)
	}
	if uerr := repostate.UpdateManifestMirrorRef(ctx, workdir, branch, blob); uerr != nil {
		return "", true, fmt.Errorf("recognized an ahead-of-server stack but failed to realign the manifest mirror ref: %w", uerr)
	}
	// Refresh the remote-tracking ref before pointing at gs push: with
	// pending-force recorded the retry is a force-with-lease, and its lease
	// is armed from refs/remotes/origin/<branch>. After an abandon-of-top
	// that ref can still name the abandoned tip, so every retry is rejected
	// ("remote ref changed") and push/sync point at each other forever.
	// Best-effort: offline, the push fails on the network anyway.
	_ = trunk.FetchStack(ctx, workdir, "origin", branch)
	_ = manifest.ClearPushRejected(workdir)
	return "local stack is ahead of the server (an earlier push may not have completed); branch left as-is\nnext: gs push\n", true, nil
}

// hasClosedRows reports whether the server lists any row of m as landed or
// abandoned. A nil lister or a failed lookup reports false.
func hasClosedRows(ctx context.Context, m *manifest.Manifest, reviews branchReviewsFunc) bool {
	if m == nil || reviews == nil {
		return false
	}
	list, err := reviews(ctx)
	if err != nil {
		return false
	}
	status := make(map[string]string, len(list))
	for _, r := range list {
		status[r.ReviewID] = r.Status
	}
	for _, r := range m.Reviews {
		if s := status[r.ReviewID]; s == "landed" || s == "abandoned" {
			return true
		}
	}
	return false
}

// healMissingServerRows recognizes a carve made in a checkout that never held
// the server's rows: a fresh clone, or a gs too old to carve on top of the
// server stack, commits on the pushed branch and carves a review whose
// manifest lists only its own rows. The push is refused because it leaves out
// the server's open reviews, and a reset would discard the carve. Instead,
// put the server's rows under the local-only ones and keep the branch: the
// next gs push reuses the refused review (its allocation already exists on
// the server) and lands on top of the server stack.
//
// healed=false (declined) unless ALL hold:
//   - HEAD equals the local manifest's branch tip (the caller checked);
//   - the server tip is a strict ancestor of HEAD — the carve sits on top of
//     the server stack, not beside it;
//   - the local rows are a common prefix of the server rows followed by a
//     non-empty set of extra rows, none of which the server manifest lists;
//   - every extra row's tip strictly descends from the server tip;
//   - every extra review is open on the server. A review abandoned on the web
//     would be refused again by the push, looping sync -> push -> sync.
//
// healed=true with a non-nil error means the shape was recognized but a
// write failed; the caller must surface it.
func healMissingServerRows(ctx context.Context, workdir, branch string, local *manifest.Manifest, bm *reviewclient.BranchManifest, head string, reviews branchReviewsFunc) (string, bool, error) {
	serverTip := bm.Manifest.BranchTip
	// This ancestry check is implied by the per-row ancestry check below as
	// long as the local manifest keeps its invariant that the last review's
	// tip equals branch_tip. manifest.Save enforces that on write, but
	// manifest.Load does not re-validate on read, so keep this as insurance
	// against a stale or hand-edited manifest: without it such a manifest
	// falls through to Save's Validate() and surfaces as a confusing "failed
	// to save the merged manifest" error instead of the orphan refusal.
	if serverTip == "" || serverTip == head || !isAncestor(ctx, workdir, serverTip, head) {
		return "", false, nil
	}
	server := bm.Manifest.Reviews
	common := 0
	for common < len(local.Reviews) && common < len(server) && local.Reviews[common].ReviewID == server[common].ReviewID {
		common++
	}
	extra := local.Reviews[common:]
	if len(extra) == 0 {
		return "", false, nil
	}
	onServer := make(map[string]bool, len(server))
	for _, r := range server {
		onServer[r.ReviewID] = true
	}
	for _, r := range extra {
		if onServer[r.ReviewID] || r.TipSHA == serverTip || !isAncestor(ctx, workdir, serverTip, r.TipSHA) {
			return "", false, nil
		}
	}
	if reviews == nil {
		return "", false, nil
	}
	list, err := reviews(ctx)
	if err != nil {
		return "", false, nil
	}
	status := make(map[string]string, len(list))
	for _, r := range list {
		status[r.ReviewID] = r.Status
	}
	for _, r := range extra {
		if status[r.ReviewID] != "open" {
			return "", false, nil
		}
	}

	merged := &manifest.Manifest{
		Branch:    bm.Manifest.Branch,
		BranchTip: head,
		Reviews:   append(slices.Clone(server), extra...),
		Resolves:  local.Resolves,
		Fixes:     unionFixes(bm.Manifest.Fixes, local.Fixes),
		Base:      bm.Manifest.Base,
	}
	if merged.Branch == "" {
		merged.Branch = branch
	}
	if err := manifest.Save(workdir, merged); err != nil {
		return "", true, fmt.Errorf("recognized a carve missing the server's reviews but failed to save the merged manifest: %w", err)
	}
	blob, berr := manifest.MarshalBlob(bm.Manifest)
	if berr != nil {
		return "", true, fmt.Errorf("recognized a carve missing the server's reviews but failed to encode the server manifest: %w", berr)
	}
	if uerr := repostate.UpdateManifestMirrorRef(ctx, workdir, branch, blob); uerr != nil {
		return "", true, fmt.Errorf("recognized a carve missing the server's reviews but failed to realign the manifest mirror ref: %w", uerr)
	}
	// As in healAheadOfServer: refresh the tracking ref a force-with-lease
	// push would arm from. Best-effort.
	_ = trunk.FetchStack(ctx, workdir, "origin", branch)
	_ = manifest.ClearPushRejected(workdir)

	missing := make([]string, 0, len(server)-common)
	for _, r := range server[common:] {
		missing = append(missing, r.ReviewID)
	}
	carved := make([]string, 0, len(extra))
	for _, r := range extra {
		carved = append(carved, r.ReviewID)
	}
	return fmt.Sprintf("your stack was missing the server's %s; added them under %s (branch left as-is)\nnext: gs push\n",
		strings.Join(missing, ", "), strings.Join(carved, ", ")), true, nil
}

// unionFixes returns a's issue references followed by b's that a lacks.
func unionFixes(a, b manifest.Refs) manifest.Refs {
	out := slices.Clone(a)
	for _, n := range b {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// branchRefsDivergedFromTip reports whether the branch's local ref or the
// remote branch ref resolves to a commit other than the manifest's
// branch_tip. Unresolvable refs (unborn branch, no remote branch) don't
// count: only a ref that positively points elsewhere is divergence.
//
// The local comparison is a free rev-parse and always runs. The remote
// comparison costs a network fetch, so it runs only when the push-rejected
// latch is set (pushRejected): the trap it exists to open — server-side ref
// damage with byte-equal manifests — is always entered through a rejected
// push, and paying a fetch on every healthy no-op sync would slow the common
// case to rule out a rare one. The tracking ref is refreshed with a fetch
// before it is trusted — it only moves on this clone's own fetches/pushes,
// and the divergences worth catching here are created server-side. When the
// fetch fails (offline, no origin), the remote comparison is skipped rather
// than trusted stale. It also stands down when pending-force is already
// recorded for the branch: after a land/restack the remote ref legitimately
// trails the manifest until the author's next push — the repair is queued,
// and re-running the reconcile every sync would make a redundant sync print
// "reset ..." forever instead of "already in sync".
func branchRefsDivergedFromTip(ctx context.Context, workdir, branch, tip string, pushRejected bool) bool {
	if branch == "" || tip == "" {
		return false
	}
	if sha, err := trunk.RevParse(ctx, workdir, "refs/heads/"+branch); err == nil && sha != "" && sha != tip {
		return true
	}
	if !pushRejected || pendingForceRecorded(workdir, branch) {
		return false
	}
	if err := trunk.FetchStack(ctx, workdir, "origin", branch); err != nil {
		return false
	}
	if sha, err := trunk.RevParse(ctx, workdir, trunk.StackTracking(ctx, workdir, "origin", branch)); err == nil && sha != "" && sha != tip {
		return true
	}
	return false
}

// isAncestor reports whether commit a is an ancestor of (or equal to) commit b.
func isAncestor(ctx context.Context, workdir, a, b string) bool {
	return exec.CommandContext(ctx, "git", "-C", workdir,
		"merge-base", "--is-ancestor", "--end-of-options", a, b).Run() == nil
}

// pendingForceRecorded reports whether the pending-force sidecar names the
// branch — i.e. a local history rewrite is awaiting its force-with-lease push.
func pendingForceRecorded(workdir, branch string) bool {
	pf, err := manifest.LoadPendingForce(workdir)
	if err != nil || pf == nil {
		return false
	}
	return slices.Contains(pf.Branches, branch)
}

// commitLines lists the commits revs select as "<short-sha> <subject>",
// oldest-first.
func commitLines(ctx context.Context, workdir string, revs ...string) ([]string, error) {
	args := append([]string{"-C", workdir, "log", "--reverse", "--no-color", "--format=%h %s", "--end-of-options"}, revs...)
	out, err := exec.CommandContext(ctx, "git", args...).Output()
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	return lines, nil
}

// orphanRefusal renders the reconcile data-loss refusal: it names the
// local commits a reset would drop and the gs commands that take the
// server's stack and bring them back on top.
func orphanRefusal(branch, target string, lines, picks []string) string {
	short := target
	if len(short) >= 12 {
		short = short[:12]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "refusing to reset %s to %s: it would discard %d committed local commit(s) not on the server:\n", branch, short, len(lines))
	for _, l := range lines {
		fmt.Fprintf(&b, "  %s\n", l)
	}
	b.WriteString(takeRemoteNext(branch, picks))
	return b.String()
}

// takeRemoteNext is the recovery for a stack that moved on the server while
// this clone holds commits it never pushed: take the server's stack (the
// local tip is kept under refs/gitstack/backup/), pick the commits back on
// top, and push.
func takeRemoteNext(branch string, picks []string) string {
	pick := "gs pick <commits>"
	if len(picks) > 0 {
		pick = "gs pick " + strings.Join(picks, " ")
	}
	return fmt.Sprintf("next: gs sync --take-remote   (takes the server's stack; your commits are kept under refs/gitstack/backup/%s/)\n"+
		"      then %s, then gs push   (brings them back on top of the stack)", branch, pick)
}

// localOnlyCommits narrows orphans, the commits a reset to target would
// drop, to the ones the server has no record of: a recorded version of one
// of this branch's reviews (a superseded patchset) is pinned there, and
// picking it would replay the old version onto the server's stack. It
// returns their short SHAs, for gs pick, and their "<short-sha> <subject>"
// lines, oldest-first. When the lookup fails every orphan counts.
func localOnlyCommits(ctx context.Context, workdir, target string, forkRefs, orphans []string, reviews branchReviewsFunc) (picks, lines []string) {
	all := func() ([]string, []string) {
		var shas []string
		for _, l := range orphans {
			shas = append(shas, strings.Fields(l)[0])
		}
		return shas, orphans
	}
	if reviews == nil {
		return all()
	}
	list, err := reviews(ctx)
	if err != nil {
		return all()
	}
	args := append([]string{"-C", workdir, "log", "--reverse", "--no-color", "--format=%H %h %s", "--end-of-options", "HEAD"}, excluded(target, forkRefs)...)
	out, err := exec.CommandContext(ctx, "git", args...).Output()
	if err != nil {
		return all()
	}
	known := recordedCommits(list)
	for _, l := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		full, rest, ok := strings.Cut(l, " ")
		if !ok || known[full] != "" {
			continue
		}
		short, _, _ := strings.Cut(rest, " ")
		picks = append(picks, short)
		lines = append(lines, rest)
	}
	if len(picks) == 0 {
		return all()
	}
	return picks, lines
}

// headBranch returns the short name of the branch HEAD currently points at, or
// an error when HEAD is detached (no symbolic ref). Used to confirm a clean
// `reset --hard` will move the intended branch ref and not a detached HEAD.
func headBranch(ctx context.Context, workdir string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", workdir, "symbolic-ref", "--quiet", "--short", "HEAD").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// objectExists reports whether the given commit object is present locally.
// excluded is target and refs as revisions a rev-list leaves out (^rev),
// the form that can follow --end-of-options, where --not cannot.
func excluded(target string, refs []string) []string {
	out := make([]string, 0, 1+len(refs))
	for _, r := range append([]string{target}, refs...) {
		out = append(out, "^"+r)
	}
	return out
}

func objectExists(ctx context.Context, workdir, sha string) bool {
	return exec.CommandContext(ctx, "git", "-C", workdir, "cat-file", "-e", "--end-of-options", sha+"^{commit}").Run() == nil
}

// gitFetchRef fetches a single ref from origin into the local object store.
// On failure it includes git's stderr so the caller can report the real cause
// (auth, network, pruned ref) instead of a bare exit status.
func gitFetchRef(ctx context.Context, workdir, ref string) error {
	out, err := exec.CommandContext(ctx, "git", "-C", workdir, "fetch", "origin", ref).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// resetHard moves the checked-out branch (HEAD + refs/heads/<branch>) and the
// working tree to the given commit.
func resetHard(ctx context.Context, workdir, sha string) error {
	id, err := gitexec.CommitID(ctx, workdir, sha)
	if err != nil {
		return err
	}
	return exec.CommandContext(ctx, "git", "-C", workdir, "reset", "--hard", id).Run()
}

// currentBranch is manifest.CurrentBranch with sync's wording for
// ErrNoBranch.
func currentBranch(ctx context.Context, workdir string) (string, error) {
	b, err := manifest.CurrentBranch(ctx, workdir)
	if errors.Is(err, manifest.ErrNoBranch) {
		return "", repostate.RecoveryErr("HEAD is on no branch, so there is nothing to sync", "gs switch <branch>, then gs sync")
	}
	return b, err
}

// laneTakeRemoteRefusal is the refusal of a sync of a contributor's lane
// whose server stack moved (a maintainer's edit) while the clone holds
// commits it never pushed: it names the patchset someone else pushed and
// offers the explicit take-remote.
func laneTakeRemoteRefusal(ctx context.Context, branch string, orphans, picks []string, t lane.Target, reviews branchReviewsFunc) string {
	var b strings.Builder
	if edit := maintainerEdit(ctx, t, reviews); edit != "" {
		fmt.Fprintf(&b, "%s was changed on the server by %s, and this clone has %d commit(s) it never pushed:\n", branch, edit, len(orphans))
	} else {
		fmt.Fprintf(&b, "%s moved on the server, and this clone has %d commit(s) it never pushed:\n", branch, len(orphans))
	}
	for _, l := range orphans {
		fmt.Fprintf(&b, "  %s\n", l)
	}
	b.WriteString(takeRemoteNext(branch, picks))
	return b.String()
}

// maintainerEdit names the newest patchset of the lane that someone other
// than its owner pushed ("R3 patchset 2, pushed by @bob"), "" when none.
func maintainerEdit(ctx context.Context, t lane.Target, reviews branchReviewsFunc) string {
	if reviews == nil {
		return ""
	}
	revs, err := reviews(ctx)
	if err != nil {
		return ""
	}
	out := ""
	for _, r := range revs {
		for _, ps := range r.Patchsets {
			if ps.PushedBy.ULID != "" && ps.PushedBy.ULID != t.Lane {
				who := ps.PushedBy.Handle
				if who == "" {
					who = ps.PushedBy.ULID
				}
				out = fmt.Sprintf("%s patchset %d, pushed by @%s", r.ReviewID, ps.Num, who)
			}
		}
	}
	return out
}

// keepBackup points refs/gitstack/backup/<branch>/<unix time> at the
// branch's tip, before a take-remote reset drops it, and returns the ref.
func keepBackup(ctx context.Context, workdir, branch string) (string, error) {
	tip, err := trunk.RevParse(ctx, workdir, "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	ref := fmt.Sprintf("refs/gitstack/backup/%s/%d", branch, time.Now().Unix())
	if out, err := exec.CommandContext(ctx, "git", "-C", workdir, "update-ref", ref, tip).CombinedOutput(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return ref, nil
}
