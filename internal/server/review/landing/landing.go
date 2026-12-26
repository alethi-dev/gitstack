// Package landing implements the atomic-land engine: it plans, builds, restacks,
// and commits a stack of reviews onto its base branch using a journal + single
// CAS linearization point + idempotent reconciliation. It is transport-agnostic;
// the HTTP handler in internal/server/httpapi maps its typed errors to responses.
package landing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// LandErr is a typed land failure the handler maps to writeErrDetails /
// writeInternalErr. Status >= 500 are scrubbed before reaching the client.
type LandErr struct {
	Status  int
	Code    string
	Msg     string
	Details map[string]any
}

// Plan is a validated snapshot of a stack ready to build + commit.
type Plan struct {
	TargetID     string
	Branch       string
	BaseSnapshot string            // main tip at snapshot time
	Landing      []*store.Review   // R1..Rk in position order
	Uppers       []*store.Review   // Rk+1..Rn in position order
	Versions     map[string]string // reviewID -> record version at snapshot (CAS precondition)
	// BehindBase is set when the landing stack no longer sits on top of the
	// current base (main advanced since it was pushed). The build step then
	// three-way applies each squash slice (land-from-behind) instead of
	// adopting the tip tree wholesale, which would silently revert main's new
	// commits; a rebase slice is replayed either way. A conflict during that
	// replay surfaces as behind_base, so the author only rebases by hand when
	// there is a genuine textual conflict.
	BehindBase bool
	// LandedBy is who landed the plan: the landing user's ULID, or
	// refs.AutomergeULID. Each landed review records it as LandedByULID,
	// except that an automerge land credits every review to its own author
	// (see applyRecord). The caller sets it after BuildPlan; empty records
	// nothing (legacy behaviour).
	LandedBy string
	// ReviewURLPrefix is the absolute URL of the repo's reviews, ending in
	// "/" (https://gitstack.sh/acme/api/reviews/). A land commit the server
	// creates then carries a "Reviewed-on: <prefix><review id>" trailer (see
	// buildLandedCommit). The caller sets it after BuildPlan; empty adds none.
	ReviewURLPrefix string
	// KeepAuthors makes a squash land of each review authored by its
	// slice's first commit's author, with a Co-authored-by trailer for
	// every other author in it, instead of the lander: a contributor's
	// lane, whose commits a maintainer lands. The committer stays the
	// server's.
	KeepAuthors bool
	// Authors are the people the squash lands of an owner branch are
	// authored as, by review id: each review's author (gitserver
	// local's reviewAuthors fills it from the app's ResolveIdentity). A
	// review missing from it is authored as the land's own identity. A
	// lane's squash (KeepAuthors) and every rebase land keep their
	// commits' authors instead. The committer stays the server's.
	Authors map[string]Author
	// Checks are the required checks the app's land gate held the land to
	// under a policy.star (gitserver.Verdict.Checks). Each landed review
	// records them as LandedChecks. The caller sets it after the gate; nil
	// records nothing.
	Checks []string
}

// Author is a squash land's git author.
type Author struct {
	Name, Email string
}

// BuildPlan acquires the snapshot and validates R1..Rk. Returns a LandErr
// (caller maps to writeErrDetails) or a plan ready for build+commit. The
// records are read through h, the operation's handle, and the plan's
// versions are h's, so only ApplyJournal on a handle of the same repo can
// compare them. Caller MUST already hold the repo's write lock
// (repolock.Acquire), with bare its write's Dir.
func BuildPlan(ctx context.Context, h *store.Handle, bare, repoQual, branch, targetID string) (*Plan, *LandErr) {
	// The stack is what the branch manifest lists (store.OpenStack), so an
	// open review whose row is gone (a stray) is never swept into
	// the plan, and its position cannot make the stack look non-contiguous.
	open, hasManifest, err := store.OpenStackRecords(ctx, h, bare, repoQual, branch)
	if err != nil {
		return nil, &LandErr{500, "list", err.Error(), nil}
	}
	return BuildPlanFrom(ctx, h, bare, branch, targetID, open, hasManifest)
}

// BuildPlanFrom is BuildPlan over the branch's open stack as the caller
// read it (store.OpenStackRecords, through h, outside any unit of work):
// the plan's record versions are the ones that read saw, so the land's
// commit refuses if a record changed since.
func BuildPlanFrom(ctx context.Context, h *store.Handle, bare, branch, targetID string, open []store.Record, hasManifest bool) (*Plan, *LandErr) {
	all := store.Reviews(open)
	versions := make(map[string]string, len(open))
	for _, r := range open {
		versions[r.Review.ReviewID] = r.Version
	}

	// Whole-stack contiguity: positions must be exactly 1..len. A manifest
	// orders the stack by its rows, so only a branch without one still
	// depends on positions for its order.
	for i, r := range all {
		if !hasManifest && r.PositionInStack != i+1 {
			return nil, &LandErr{409, "dependency_not_landed", "stack is not contiguous",
				map[string]any{"review_id": r.ReviewID, "position_in_stack": r.PositionInStack}}
		}
	}
	// Find target position k.
	k := -1
	for i, r := range all {
		if r.ReviewID == targetID {
			k = i + 1
			break
		}
	}
	if k < 0 {
		rev, _, lerr := h.LoadReview(ctx, targetID)
		if hasManifest && lerr == nil && rev.Status == store.StatusOpen && rev.BranchName == branch {
			return nil, &LandErr{409, "not_in_stack",
				"review " + targetID + " is open on " + branch + " but not in its stack (the branch manifest does not list it): " +
					"push it, or abandon it if it is left over from an earlier stack",
				map[string]any{"review_id": targetID}}
		}
		if lerr == nil && rev.Status == store.StatusLanded && rev.BranchName == branch {
			// A retry of a land that was interrupted after the base moved:
			// the reconcile before the plan (or the catch-up job) finished
			// it, so the review is already on its base.
			return nil, &LandErr{409, "already_landed",
				"review " + targetID + " has already landed (an earlier land of it finished); there is nothing left to submit",
				map[string]any{"review_id": targetID, "landed_commit": rev.LandedCommitSHA}}
		}
		return nil, &LandErr{404, "unknown_review_id", "no such open review on branch", nil}
	}

	baseSnapshot, err := refs.GitOut(ctx, bare, "rev-parse", "refs/heads/"+all[0].BaseBranch)
	if err != nil {
		return nil, &LandErr{500, "base_branch_missing", err.Error(), nil}
	}
	// Landing moves the base's ref. A base that is the stack's own branch or
	// carries an open stack of its own would have that ref moved out from
	// under its reviews (the push path refuses such a base; this is the
	// backstop for a stack that predates the check, or a base that gained
	// reviews after the stack was pushed).
	if lerr := checkLandBase(ctx, h, branch, all[0].BaseBranch); lerr != nil {
		return nil, lerr
	}

	plan := &Plan{
		TargetID: targetID, Branch: branch, BaseSnapshot: baseSnapshot,
		Landing: all[:k], Uppers: all[k:], Versions: map[string]string{},
	}

	// The records can fall behind the manifest (a push not yet recorded, a restore, a
	// skip-push in progress): landing from them would land stale content
	// without a word, since the plan lands each review's latest recorded
	// tip. Refuse instead; the next push records what is owed first.
	var manifestTips map[string]string
	if hasManifest {
		if manifestTips, err = store.ManifestTips(ctx, bare, branch); err != nil {
			return nil, &LandErr{500, "manifest", err.Error(), nil}
		}
	}

	behindBase := false
	for i, rev := range plan.Landing {
		// Snapshot the record version (CAS precondition for Phase 4), as
		// the stack's read saw it.
		plan.Versions[rev.ReviewID] = versions[rev.ReviewID]

		if rev.NeedsRebase {
			return nil, needsRebaseErr(rev)
		}
		if len(rev.Patchsets) == 0 {
			return nil, &LandErr{409, "behind_base_branch", "no patchsets yet",
				map[string]any{"review_id": rev.ReviewID}}
		}
		if tip, ok := manifestTips[rev.ReviewID]; ok && tip != rev.Patchsets[len(rev.Patchsets)-1].TipSHA {
			return nil, recordsAndManifestDisagree(rev, tip, all[0].BaseBranch)
		}
		// M2: is the stack on top of the current base? baseSnapshot must be
		// an ancestor of this review's tip. Checking the recorded BaseSHA
		// against main would be wrong for k>1: an upper review's base is the
		// previous review's tip, which is never an ancestor of main. If main
		// advanced past where the stack was built, it won't be an ancestor of
		// the tip, and the build replays the slices onto it.
		ps := rev.Patchsets[len(rev.Patchsets)-1]
		below := ""
		if i > 0 {
			below = plan.Landing[i-1].Patchsets[len(plan.Landing[i-1].Patchsets)-1].TipSHA
		}
		if lerr := checkRecordedBase(ctx, bare, rev, ps.BaseSHA, all[0].BaseBranch, baseSnapshot, below); lerr != nil {
			return nil, lerr
		}
		ok, aerr := GitIsAncestor(ctx, bare, baseSnapshot, ps.TipSHA)
		if aerr != nil {
			return nil, &LandErr{500, "ancestry", aerr.Error(), nil}
		}
		if !ok {
			// The stack is behind the base. Both land kinds replay the slice
			// onto the moved base at build time; only a genuine textual
			// conflict refuses, as behind_base.
			behindBase = true
		}
	}
	plan.BehindBase = behindBase
	if lerr := checkLandingLinear(ctx, bare, plan.Landing, baseSnapshot); lerr != nil {
		return nil, lerr
	}
	// Snapshot upper record versions too (they're rewritten in Phase 4).
	for _, rev := range plan.Uppers {
		plan.Versions[rev.ReviewID] = versions[rev.ReviewID]
	}
	return plan, nil
}

// checkLandingLinear refuses the land when the commits it would carry
// (the top landing review's latest tip, past baseTip) hold a merge commit
// (SliceMerge), whatever the land kind, naming the lowest landing review
// that holds it. One git process judges the whole batch; only a refusal
// spends more, to find the review.
func checkLandingLinear(ctx context.Context, bare string, landing []*store.Review, baseTip string) *LandErr {
	tip := func(r *store.Review) string { return r.Patchsets[len(r.Patchsets)-1].TipSHA }
	merge, err := SliceMerge(ctx, bare, tip(landing[len(landing)-1]), baseTip)
	if err != nil {
		return &LandErr{500, "ancestry", err.Error(), nil}
	}
	if merge == "" {
		return nil
	}
	for _, rev := range landing {
		if ok, aerr := GitIsAncestor(ctx, bare, merge, tip(rev)); aerr != nil {
			return &LandErr{500, "ancestry", aerr.Error(), nil}
		} else if ok {
			return mergeInReview(rev.ReviewID, merge)
		}
	}
	return mergeInReview(landing[len(landing)-1].ReviewID, merge)
}

// recordsAndManifestDisagree is BuildPlan's refusal for a landing review
// whose latest recorded tip is not the tip the branch's manifest names.
// Either the records are behind (a push not recorded yet: pushing again
// records it), or ahead: the manifest names one of the review's earlier
// patchsets, so the server moved the review past it and the manifest was
// never brought along (a gs review rebase --stack stopped between reviews,
// or the server stopped before its manifest write). Pushing again does
// nothing for that case; finishing the rebase does, and so does gs sync,
// which replays the reviews above onto the moved ones and pushes.
func recordsAndManifestDisagree(rev *store.Review, manifestTip, base string) *LandErr {
	latest := rev.Patchsets[len(rev.Patchsets)-1].TipSHA
	details := map[string]any{"review_id": rev.ReviewID, "recorded_tip": latest, "manifest_tip": manifestTip}
	for _, ps := range rev.Patchsets[:len(rev.Patchsets)-1] {
		if ps.TipSHA != manifestTip {
			continue
		}
		return &LandErr{409, "records_ahead",
			"the review records are ahead of the branch's manifest: the server moved " + rev.ReviewID + " to " + shortTip(latest) +
				" but the manifest still names " + shortTip(manifestTip) + " (a stack rebase that stopped part way). " +
				"Run gs review rebase --stack --onto " + base + " again to finish it, or gs sync, which replays the rest of the stack onto it and pushes",
			details}
	}
	return &LandErr{409, "records_behind", "the review records are behind the manifest; push again", details}
}

// shortTip is a commit id cut to 12 characters for a message.
func shortTip(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// checkRecordedBase refuses to land rev when its latest patchset records a
// base (recorded, "" for the bottom review's merge-base sentinel) carrying
// commits that are neither on the base branch (baseTip, baseBranch's tip)
// nor under the review below it in the land (below, "" for the bottom
// review). The review's diff, its approvals and the landing policy start at
// the recorded base, so such commits are in no review, while the land takes
// the review's whole tip. Only a server rebase onto a commit off the base
// branch records such a base (RebaseReview refuses that now); this keeps a
// record made before from landing.
func checkRecordedBase(ctx context.Context, bare string, rev *store.Review, recorded, baseBranch, baseTip, below string) *LandErr {
	if recorded == "" || recorded == baseTip || recorded == below {
		return nil
	}
	args := []string{"rev-list", "--max-count=1", recorded, "--not", baseTip}
	if below != "" {
		args = append(args, below)
	}
	out, err := refs.GitOut(ctx, bare, append(args, "--")...)
	if err != nil {
		return &LandErr{500, "ancestry", err.Error(), nil}
	}
	if strings.TrimSpace(out) == "" {
		return nil
	}
	return &LandErr{409, "foreign_base",
		rev.ReviewID + " records its base at " + shortTip(recorded) + ", which is not on " + baseBranch +
			", so the commits under it are in no review and would land with it. Run gs review rebase --stack --onto " + baseBranch +
			" (it replays only the reviews' own commits), then gs sync",
		map[string]any{"review_id": rev.ReviewID, "base_sha": recorded, "base_branch": baseBranch}}
}

// checkLandBase refuses to land branch's stack into base when base is the
// branch itself or carries open reviews (see store.CheckStackBase).
func checkLandBase(ctx context.Context, h *store.Handle, branch, base string) *LandErr {
	if base == branch {
		return &LandErr{409, "bad_base", "cannot land " + branch + " into itself; retarget the stack with gs review rebase --stack --onto <branch>",
			map[string]any{"base_branch": base}}
	}
	stacked, err := store.BranchHasOpenReviews(ctx, h, base)
	if err != nil {
		return &LandErr{500, "list", err.Error(), nil}
	}
	if stacked {
		return &LandErr{409, "bad_base", "cannot land into " + base + ": it has open reviews of its own; land or abandon them first, or retarget this stack with gs review rebase --stack --onto <branch>",
			map[string]any{"base_branch": base}}
	}
	return nil
}

// landKind is the kind rev lands with: the request's, else the review's
// stored default, where the retired merge kind lands as squash
// (store.LandKind).
func landKind(reqMergeKind string, rev *store.Review) string {
	if reqMergeKind != "" {
		return reqMergeKind
	}
	return store.LandKind(rev.DefaultMergeKind)
}

type LandedRec struct {
	ReviewID  string
	CommitSHA string
	// BaseSHA is the base tip the review landed onto: the base snapshot
	// for the land's first review, the review below's CommitSHA for the
	// others.
	BaseSHA   string
	MergeKind string
}

// BuildLandedHistoryWithOptions produces the new base tip by landing
// plan.Landing in order onto baseSnapshot. No refs are moved. A landing
// review whose replay onto the moved base conflicts returns a
// *LandConflictErr with code behind_base and the conflicting files (caller
// maps to 409).
func BuildLandedHistoryWithOptions(ctx context.Context, bare string, plan *Plan, reqMergeKind, reqMsg string, opts gitcmd.CommitOptions) (string, []LandedRec, error) {
	runningBase := plan.BaseSnapshot
	var landed []LandedRec
	for _, rev := range plan.Landing {
		ps := rev.Patchsets[len(rev.Patchsets)-1]
		mk := landKind(reqMergeKind, rev)
		if _, _, ok := store.CheckMergeKind(mk); !ok {
			// Unreachable in practice: the git side validates merge_kind
			// (400) before planning. Plain error, not a LandConflictErr, so it
			// never mis-maps to a 409.
			return "", nil, fmt.Errorf("invalid merge_kind %q for review %s", mk, rev.ReviewID)
		}
		msg := targetMsg(reqMsg, len(landed), len(plan.Landing))
		url := reviewedOn(plan.ReviewURLPrefix, rev.ReviewID)
		revOpts := opts
		if a := plan.Authors[rev.ReviewID]; a.Name != "" && a.Email != "" {
			revOpts.Identity.AuthorName, revOpts.Identity.AuthorEmail = a.Name, a.Email
		}
		if plan.KeepAuthors && mk != store.MergeKindRebase {
			var err error
			if msg, revOpts, err = sliceAuthorship(ctx, bare, rev, &ps, msg, revOpts); err != nil {
				return "", nil, fmt.Errorf("land %s: %w", rev.ReviewID, err)
			}
		}
		var (
			sha       string
			conflicts []string
			err       error
		)
		switch {
		case mk == store.MergeKindRebase:
			// A rebase land always replays the slice onto runningBase: the
			// current base, or the commit the review below just landed as. A
			// slice already there fast-forwards with its own commits.
			sha, conflicts, err = buildRebaseLand(ctx, bare, &ps, runningBase, url, opts)
		case plan.BehindBase:
			// Land-from-behind: the base moved past where this squash slice
			// was built, so its tip tree no longer sits on top of runningBase.
			// Replay the slice (three-way) onto runningBase and squash the
			// result, instead of adopting the tip tree wholesale (which would
			// revert the base's newer commits).
			sha, conflicts, err = buildSquashFromBehind(ctx, bare, rev, &ps, runningBase, msg, url, revOpts)
		default:
			sha, err = buildLandedCommit(ctx, bare, rev, &ps, runningBase, mk, msg, url, revOpts)
		}
		if err != nil {
			// A hard git/infra failure (worktree add, rev-parse, commit-tree),
			// distinct from a textual conflict, which arrives via conflicts.
			// A plain error maps to a scrubbed 500, rather than a client-facing
			// 409 that leaks git stderr and mislabels a transient server fault
			// as "rebase yourself".
			return "", nil, fmt.Errorf("land %s (%s): %w", rev.ReviewID, mk, err)
		}
		if len(conflicts) > 0 {
			// A textual conflict with the moved base is the only case that
			// still needs the author to rebase by hand.
			return "", nil, &LandConflictErr{Code: "behind_base",
				Msg:           "review " + rev.ReviewID + " conflicts with the moved base branch; rebase and push",
				ReviewID:      rev.ReviewID,
				ConflictFiles: conflicts}
		}
		landed = append(landed, LandedRec{ReviewID: rev.ReviewID, CommitSHA: sha, BaseSHA: runningBase, MergeKind: mk})
		runningBase = sha
	}
	return runningBase, landed, nil
}

// needsRebaseErr refuses a land through rev, flagged needs_rebase: a
// rebase or an earlier land found it conflicts with its base, and only a
// push of it rebased onto that base clears the flag.
func needsRebaseErr(rev *store.Review) *LandErr {
	details := map[string]any{"review_id": rev.ReviewID, "required_action": "gs sync, resolve, then gs push"}
	msg := "review " + rev.ReviewID + " conflicts with its base branch; rebase and push"
	if len(rev.RebaseConflictFiles) > 0 {
		details["conflicting_files"] = rev.RebaseConflictFiles
	}
	return &LandErr{409, "needs_rebase", msg, details}
}

// LandConflictErr is returned by build/restack for a landing-review failure.
// ConflictFiles is populated for a land-from-behind textual conflict (Code
// "behind_base"), naming the files the author must resolve by hand.
type LandConflictErr struct {
	Code          string
	Msg           string
	ReviewID      string
	ConflictFiles []string
}

func (e *LandConflictErr) Error() string { return e.Msg }

// targetMsg applies the caller-supplied message only to the TARGET review — the
// last (top) review in the landing set, which is the one the user actually
// submitted. Landing `gs submit R<target>` lands the whole stack bottom-up
// through the target, so the reviews beneath it land as a consequence and must
// keep their own default squash message. (Applying the message to the first
// /bottom review mislabeled that commit with the target's message.)
func targetMsg(reqMsg string, idx, total int) string {
	if idx == total-1 {
		return reqMsg
	}
	return ""
}

type RestackRec struct {
	ReviewID       string
	NewTip         string
	NewPosition    int
	NewPatchsetNum int
	// M3 tree/commit fields, resolved here where git is available so applyRecord
	// (which has no ctx/bare) can set them on the appended patchset.
	NewTipTree string   // NewTip^{tree}
	BaseTree   string   // base^{tree} (the rebase target's tree)
	CommitSHAs []string // base..NewTip, oldest-first
}

type FlagRec struct {
	ReviewID      string
	NewPosition   int
	ConflictFiles []string
	// Onto is the stable base the author should rebase the flagged sub-stack
	// onto: the last cleanly-restacked tip before the first conflict (newMain
	// when the first upper conflicts immediately). Every review in the flagged
	// suffix shares this value — the client resolves bottom-up from here, so
	// suffix reviews don't get the (uncommitted, still-conflicted) tip of the
	// review below them. It is informational; recovery is `gs sync` + local
	// restack, which recomputes the stack regardless.
	Onto string
}

// RestackUppersWithOptions rebases plan.Uppers onto newMain in order. k is the
// number of reviews being landed (used to decrement positions). Once one upper
// conflicts, it and every upper above it are flagged (suffix) at the shared
// Onto base (see FlagRec.Onto). No refs are moved.
func RestackUppersWithOptions(ctx context.Context, bare string, plan *Plan, newMain string, k int, opts gitcmd.CommitOptions) ([]RestackRec, []FlagRec, error) {
	var restacked []RestackRec
	var flagged []FlagRec
	newBase := newMain
	conflicted := false
	for _, rev := range plan.Uppers {
		newPos := rev.PositionInStack - k
		ps := rev.Patchsets[len(rev.Patchsets)-1]
		if conflicted {
			flagged = append(flagged, FlagRec{ReviewID: rev.ReviewID, NewPosition: newPos, Onto: newBase})
			continue
		}
		tip, conflicts, err := TryRebaseSliceWithOptions(ctx, bare, &ps, newBase, opts)
		var merge *MergeInSliceError
		if errors.As(err, &merge) {
			// An upper whose slice holds a merge is never replayed: the
			// replay would carry in the merged commits under a rebase
			// patchset that keeps its LGTMs. It waits, flagged as a
			// conflict does, for its author to rebuild it without merges.
			conflicted = true
			flagged = append(flagged, FlagRec{ReviewID: rev.ReviewID, NewPosition: newPos, Onto: newBase})
			continue
		}
		if err != nil {
			return nil, nil, err // hard error aborts the whole land
		}
		if len(conflicts) > 0 {
			conflicted = true
			flagged = append(flagged, FlagRec{ReviewID: rev.ReviewID, NewPosition: newPos,
				ConflictFiles: conflicts, Onto: newBase})
			continue
		}
		// M3: resolve the tree/commit fields for the rebased patchset. The new
		// patchset's base is newBase (what we rebased onto).
		newTipTree, terr := refs.GitOut(ctx, bare, "rev-parse", tip+"^{tree}")
		if terr != nil {
			return nil, nil, fmt.Errorf("resolve tip tree for %s: %w", rev.ReviewID, terr)
		}
		baseTree, berr := refs.GitOut(ctx, bare, "rev-parse", newBase+"^{tree}")
		if berr != nil {
			return nil, nil, fmt.Errorf("resolve base tree for %s: %w", rev.ReviewID, berr)
		}
		// rev-list emits newest-first; reverse to oldest-first to match push order.
		revList, rerr := refs.GitOut(ctx, bare, "rev-list", newBase+".."+tip)
		if rerr != nil {
			return nil, nil, fmt.Errorf("rev-list for %s: %w", rev.ReviewID, rerr)
		}
		commitSHAs := refs.ReverseLines(refs.SplitLines(strings.TrimSpace(revList)))
		restacked = append(restacked, RestackRec{
			ReviewID: rev.ReviewID, NewTip: tip, NewPosition: newPos,
			NewPatchsetNum: ps.Num + 1,
			NewTipTree:     newTipTree,
			BaseTree:       baseTree,
			CommitSHAs:     commitSHAs,
		})
		newBase = tip
	}
	return restacked, flagged, nil
}

// Journal is one land operation's staged record set. Its ULID doubles as the
// LandID of every review it lands, and LandedBy is the lander recorded on
// them, so a crash-recovered apply still groups them under the same land.
type Journal struct {
	ULID         string       `json:"ulid"`
	BaseBranch   string       `json:"base_branch"`
	BaseSnapshot string       `json:"base_snapshot"`
	NewMain      string       `json:"new_main"`
	LandedBy     string       `json:"landed_by,omitempty"`
	Uppers       []string     `json:"uppers,omitempty"` // open reviews above the landed batch; each landed review records them as UppersAtLand
	Checks       []string     `json:"checks,omitempty"` // Plan.Checks; each landed review records them as LandedChecks
	Records      []journalRec `json:"records"`

	// MirrorPush records that the land pushes NewMain to the base branch's
	// GitHub mirror before its base CAS (CommitLandPushing). Recovery
	// finishes such a land instead of discarding it.
	MirrorPush bool `json:"mirror_push,omitempty"`
}

type journalRec struct {
	ReviewID       string   `json:"review_id"`
	Action         string   `json:"action"` // "landed" | "restacked" | "flagged"
	Position       int      `json:"position,omitempty"`
	LandedCommit   string   `json:"landed_commit,omitempty"`
	LandedBase     string   `json:"landed_base,omitempty"` // the base tip the review landed onto
	MergeKind      string   `json:"merge_kind,omitempty"`
	NewTip         string   `json:"new_tip,omitempty"`
	NewPatchsetNum int      `json:"new_patchset_num,omitempty"`
	BaseSHA        string   `json:"base_sha,omitempty"`
	ConflictFiles  []string `json:"conflict_files,omitempty"`
	Onto           string   `json:"onto,omitempty"`
	BlobSnapshot   string   `json:"blob_snapshot"` // CAS precondition: the record version the plan read (named when it was always a blob id)
	// M3 tree/commit fields for a restacked patchset.
	NewTipTree string   `json:"new_tip_tree,omitempty"`
	BaseTree   string   `json:"base_tree,omitempty"`
	CommitSHAs []string `json:"commit_shas,omitempty"`
}

// CommitLand is CommitLandPushing with nothing to push first.
func CommitLand(ctx context.Context, h *store.Handle, bare string, plan *Plan, newMain string,
	landed []LandedRec, restacked []RestackRec, flagged []FlagRec) error {
	return CommitLandPushing(ctx, h, bare, plan, newMain, landed, restacked, flagged, nil)
}

// CommitLandPushing is the only ref-moving phase. Caller holds the
// repo's write lock (repolock.Acquire, bare its Dir) and h, the
// operation's handle on the repo's review data (the one BuildPlan read
// the plan through): the journal and the records go through it.
//
// Order: write journal → pin restacked tips → push → UpdateRefCAS(main)
// (THE linearization point) → one unit of work: the records (per-review
// SaveReview CAS-abort) and the journal's delete. On main-CAS failure
// NOTHING else has changed and the journal is deleted before returning a
// typed base_moved error.
//
// push, when set, puts newMain on the base branch's GitHub mirror before the
// base moves here, so the base never moves past a tip the mirror refused. An
// error from it abandons the land like a lost CAS and is returned as is. The
// journal already describes the land when push runs and records that it
// does (Journal.MirrorPush), so a crash between the push and the CAS is
// finished by ReconcilePending rather than discarded.
func CommitLandPushing(ctx context.Context, h *store.Handle, bare string, plan *Plan, newMain string,
	landed []LandedRec, restacked []RestackRec, flagged []FlagRec, push func(context.Context) error) error {

	jULID, err := ulid.New()
	if err != nil {
		return fmt.Errorf("mint journal ulid: %w", err)
	}
	j := BuildJournal(jULID, plan, newMain, landed, restacked, flagged)
	j.MirrorPush = push != nil
	if err := writeJournal(ctx, h, j); err != nil {
		return fmt.Errorf("write journal: %w", err)
	}
	// Pin restacked tips BEFORE the pivot so they survive a gc (objects exist;
	// the pin makes them reachable).
	pins := make([]store.PatchsetPin, len(restacked))
	for i, rr := range restacked {
		pins[i] = store.PatchsetPin{ReviewID: rr.ReviewID, Num: rr.NewPatchsetNum, TipSHA: rr.NewTip}
	}
	if err := store.WritePatchsetPins(ctx, bare, pins); err != nil {
		_ = deleteJournal(ctx, h, j.ULID)
		return fmt.Errorf("pin the restacked tips: %w", err)
	}
	// Roll back the pins we wrote above so an abandoned land doesn't leak
	// reachable orphan tips; main and review records are untouched.
	abandon := func() {
		for _, rr := range restacked {
			if pinRef, perr := refs.PatchsetRef(rr.ReviewID, rr.NewPatchsetNum); perr == nil {
				_ = deleteRefServer(ctx, bare, pinRef)
			}
		}
		_ = deleteJournal(ctx, h, j.ULID)
	}
	if push != nil {
		if err := push(ctx); err != nil {
			abandon()
			return err
		}
	}
	// THE linearization point.
	if err := UpdateRefCAS(ctx, bare, "refs/heads/"+plan.Landing[0].BaseBranch, newMain, plan.BaseSnapshot); err != nil {
		if errors.Is(err, ErrRefNotAtOld) {
			// git read the base and it was not at the snapshot: the base
			// moved, nothing of this land is published, and it is undone.
			abandon()
			return &landErrWrap{&LandErr{409, "base_moved", "base branch advanced concurrently; retry", nil}}
		}
		// Any other failure leaves the outcome unknown: under the cloud
		// storage commit step the base may have moved in the truth though
		// git reports an error (a lost answer from Postgres, a hook
		// that timed out). The journal and the pins stay, and
		// ReconcilePending, which runs under the next lock, finishes the
		// land if the base is at newMain and discards it if the base is
		// still at the snapshot. Abandoning here would delete the journal
		// of a land that may have happened.
		return fmt.Errorf("move the base branch (the land's journal is kept for recovery): %w", err)
	}
	// Apply records (idempotent absolute set), CAS-aborting on snapshot drift,
	// and retire the journal with them.
	if err := applyJournal(ctx, h, bare, j, plan.Versions, j.ULID); err != nil {
		// main already moved; reconciliation will finish on next read. Surface error.
		return fmt.Errorf("apply records (reconcile-on-read will heal): %w", err)
	}
	return nil
}

func BuildJournal(jULID string, plan *Plan, newMain string, landed []LandedRec, restacked []RestackRec, flagged []FlagRec) *Journal {
	baseBranch := "main"
	if len(plan.Landing) > 0 && plan.Landing[0].BaseBranch != "" {
		baseBranch = plan.Landing[0].BaseBranch
	}
	j := &Journal{ULID: jULID, BaseBranch: baseBranch, BaseSnapshot: plan.BaseSnapshot, NewMain: newMain,
		LandedBy: plan.LandedBy, Checks: plan.Checks}
	for _, u := range plan.Uppers {
		j.Uppers = append(j.Uppers, u.ReviewID)
	}
	for _, l := range landed {
		j.Records = append(j.Records, journalRec{ReviewID: l.ReviewID, Action: "landed",
			LandedCommit: l.CommitSHA, LandedBase: l.BaseSHA, MergeKind: l.MergeKind, BlobSnapshot: plan.Versions[l.ReviewID]})
	}
	for _, rr := range restacked {
		j.Records = append(j.Records, journalRec{ReviewID: rr.ReviewID, Action: "restacked",
			Position: rr.NewPosition, NewTip: rr.NewTip, NewPatchsetNum: rr.NewPatchsetNum,
			BaseSHA: positionBase(rr, restacked, newMain), Onto: newMain, BlobSnapshot: plan.Versions[rr.ReviewID],
			NewTipTree: rr.NewTipTree, BaseTree: rr.BaseTree, CommitSHAs: rr.CommitSHAs})
	}
	for _, f := range flagged {
		j.Records = append(j.Records, journalRec{ReviewID: f.ReviewID, Action: "flagged",
			Position: f.NewPosition, ConflictFiles: f.ConflictFiles, Onto: f.Onto,
			BlobSnapshot: plan.Versions[f.ReviewID]})
	}
	return j
}

// positionBase computes the restacked patchset BaseSHA: "" if it becomes the
// new bottom (position 1), else the new tip of the review directly below it.
func positionBase(rr RestackRec, restacked []RestackRec, newMain string) string {
	if rr.NewPosition == 1 {
		return "" // empty-base sentinel for the new bottom review
	}
	for _, other := range restacked {
		if other.NewPosition == rr.NewPosition-1 {
			return other.NewTip
		}
	}
	return newMain
}

// ApplyJournal writes each record's absolute desired-state through h; the
// restacked pins go to the git repo at bare. Idempotent: re-running after a
// partial apply produces the same state. versions is the plan's snapshot
// (Plan.Versions, read through a handle on the same repo): each save
// CAS-aborts against it on the first apply; with no snapshot (nil, the
// reconciliation path) it saves against the version it just loaded.
//
// The pins come first, then the records in one unit of work (no git runs
// inside it), so on Postgres a land's records apply whole or not at all,
// and a failure leaves the journal for recovery to finish.
func ApplyJournal(ctx context.Context, h *store.Handle, bare string, j *Journal, versions map[string]string) error {
	return applyJournal(ctx, h, bare, j, versions, "")
}

// applyJournal is ApplyJournal, deleting the journal retire names ("" for
// none) in the same unit of work as the records: a land, and its
// recovery, end with the records written and the journal gone together.
func applyJournal(ctx context.Context, h *store.Handle, bare string, j *Journal, versions map[string]string, retire string) error {
	// Every restacked tip is pinned again before the records (the land
	// pinned them before the base moved; recovery may run without them).
	// A pin is forced and names the tip the record will hold, so pinning a
	// record that is already applied rewrites the same pin.
	var pins []store.PatchsetPin
	for _, rec := range j.Records {
		if rec.Action == "restacked" {
			pins = append(pins, store.PatchsetPin{ReviewID: rec.ReviewID, Num: rec.NewPatchsetNum, TipSHA: rec.NewTip})
		}
	}
	if err := store.WritePatchsetPins(ctx, bare, pins); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	// The unit writes a record per landed and restacked review: a big
	// stack's gets more than the 5 seconds every unit has (at most
	// store.MaxUnitTimeout), or it would time out on every retry and its
	// journal would never be finished.
	unitCtx := store.WithUnitTimeout(ctx, 5*time.Second+time.Duration(len(j.Records))*100*time.Millisecond)
	ids := make([]string, len(j.Records))
	for i, rec := range j.Records {
		ids[i] = rec.ReviewID
	}
	return store.Apply(unitCtx, h, func(w store.Writer) error {
		// The journal's records, in one read inside the unit.
		recs, err := w.ListReviewRecords(ctx, store.Filter{ReviewIDs: ids})
		if err != nil {
			return err
		}
		byID := make(map[string]store.Record, len(recs))
		for _, r := range recs {
			byID[r.Review.ReviewID] = r
		}
		for _, rec := range j.Records {
			loaded, ok := byID[rec.ReviewID]
			if !ok {
				return fmt.Errorf("load %s: %w", rec.ReviewID, store.ErrNotFound)
			}
			cur, curVersion := loaded.Review, loaded.Version
			if alreadyApplied(cur, rec) {
				continue // idempotent
			}
			applyRecord(cur, j, rec, now)
			expected := curVersion
			if want, ok := versions[rec.ReviewID]; ok && want != "" {
				expected = want // CAS-abort against the plan snapshot on the first apply
			}
			saved, err := w.SaveReview(ctx, cur, expected)
			if err != nil {
				return fmt.Errorf("save %s: %w", rec.ReviewID, err)
			}
			byID[rec.ReviewID] = store.Record{Review: cur, Version: saved}
		}
		if retire != "" {
			return w.DeleteLandJournal(ctx, retire)
		}
		return nil
	})
}

func alreadyApplied(cur *store.Review, rec journalRec) bool {
	switch rec.Action {
	case "landed":
		return cur.Status == store.StatusLanded && cur.LandedCommitSHA == rec.LandedCommit
	case "restacked":
		return cur.PositionInStack == rec.Position && !cur.NeedsRebase &&
			len(cur.Patchsets) > 0 && cur.Patchsets[len(cur.Patchsets)-1].Num == rec.NewPatchsetNum
	case "flagged":
		return cur.NeedsRebase && cur.PositionInStack == rec.Position && cur.RebaseOntoSHA == rec.Onto
	}
	return false
}

func applyRecord(cur *store.Review, j *Journal, rec journalRec, now string) {
	switch rec.Action {
	case "landed":
		cur.Status = store.StatusLanded
		cur.LandedAt = now
		cur.LandedMergeKind = rec.MergeKind
		cur.LandedCommitSHA = rec.LandedCommit
		cur.LandedBaseSHA = rec.LandedBase
		cur.LandedByULID = j.LandedBy
		// Automerge only carries out what the author asked for, so the
		// review reads as landed by its author, not by automerge.
		if j.LandedBy == refs.AutomergeULID && cur.AuthorULID != "" {
			cur.LandedByULID = cur.AuthorULID
		}
		cur.LandID = j.ULID
		cur.UppersAtLand = append([]string(nil), j.Uppers...)
		cur.LandedChecks = append([]string(nil), j.Checks...)
	case "restacked":
		cur.PositionInStack = rec.Position
		cur.NeedsRebase = false
		cur.RebaseConflictFiles = nil
		cur.RebaseOntoSHA = ""
		cur.Patchsets = append(cur.Patchsets, store.Patchset{
			Num: rec.NewPatchsetNum, Kind: store.PatchsetKindRebase,
			TipSHA: rec.NewTip, TipTreeSHA: rec.NewTipTree,
			BaseSHA: rec.BaseSHA, BaseTreeSHA: rec.BaseTree, CommitSHAs: rec.CommitSHAs,
			OldTipSHA: lastTip(cur), BranchPushID: LandRestackPushID(rec.ReviewID),
			CreatedAt: now, PushedByULID: "server",
		})
	case "flagged":
		cur.PositionInStack = rec.Position
		cur.NeedsRebase = true
		cur.RebaseConflictFiles = rec.ConflictFiles
		cur.RebaseOntoSHA = rec.Onto
	}
}

// LandRestackPushID is the BranchPushID of the patchset a land appends when
// it rebases a review above the landed prefix onto the new main.
func LandRestackPushID(reviewID string) string {
	return "server-land-" + reviewID
}

func lastTip(r *store.Review) string {
	if len(r.Patchsets) == 0 {
		return ""
	}
	return r.Patchsets[len(r.Patchsets)-1].TipSHA
}

// landErrWrap lets CommitLand return a typed LandErr through the error interface.
type landErrWrap struct{ e *LandErr }

func (w *landErrWrap) Error() string { return w.e.Code + ": " + w.e.Msg }

// AsLandErr reports whether err carries a typed *LandErr (e.g. the base_moved
// CAS-failure from CommitLand) and returns it.
func AsLandErr(err error) (*LandErr, bool) {
	var w *landErrWrap
	if errors.As(err, &w) {
		return w.e, true
	}
	return nil, false
}

// WriteJournal records j as a pending land journal through h. A journal
// with its ULID must not exist.
func WriteJournal(ctx context.Context, h *store.Handle, j *Journal) error {
	return writeJournal(ctx, h, j)
}

func writeJournal(ctx context.Context, h *store.Handle, j *Journal) error {
	body, err := json.Marshal(j)
	if err != nil {
		return err
	}
	return store.Apply(ctx, h, func(w store.Writer) error {
		return w.WriteLandJournal(ctx, j.ULID, body)
	})
}

func deleteJournal(ctx context.Context, h *store.Handle, id string) error {
	return store.Apply(ctx, h, func(w store.Writer) error {
		return w.DeleteLandJournal(ctx, id)
	})
}

func deleteRefServer(ctx context.Context, bare, ref string) error {
	return gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "update-ref", "-d", ref).Run()
}

// ReconcilePending scans staging journals for bare and finishes or discards
// each: if main==NewMain and records are not fully applied, replay (idempotent);
// if main==BaseSnapshot, the land never committed — discard, unless it was
// pushing to the mirror (Journal.MirrorPush), which finishes it. Caller holds
// the repo's write lock (repolock.Acquire): a live land keeps its journal
// for the whole commit, so an unlocked reconcile could discard it before the base CAS, or apply it
// alongside the land's own ApplyJournal and fail that land's snapshot CAS.
// Readers check HasPending first and take the lock only when there is work.
// The journals and records go through h, the operation's handle, opened
// after the lock.
func ReconcilePending(ctx context.Context, h *store.Handle, bare string) error {
	ids, err := h.LandJournals(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		j, err := readJournal(ctx, h, id)
		if err != nil {
			continue // unreadable journal; leave for manual inspection
		}
		baseBranch := j.BaseBranch
		if baseBranch == "" {
			baseBranch = "main"
		}
		mainTip, err := refs.ReadTip(ctx, bare, "refs/heads/"+baseBranch)
		if errors.Is(err, refs.ErrNoSuchRef) {
			// The base branch is gone: nothing can land onto it, and a
			// journal kept for it would fail every later land's recovery.
			if err := discardJournal(ctx, h, bare, j, id); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		switch mainTip {
		case j.NewMain:
			if err := applyJournal(ctx, h, bare, j, nil /*no snapshot CAS during recovery*/, id); err != nil {
				return err
			}
		case j.BaseSnapshot:
			if j.MirrorPush {
				// The land stopped between its push to GitHub and its base
				// CAS, past the point of no return: the push most likely
				// reached GitHub, and discarding a land GitHub has would let
				// the next pull bring its commits in with none of its reviews
				// landed. So the land is finished. If the push never got out,
				// the base is one land ahead of GitHub, the state a pending
				// mirror push leaves, and the next land's push carries it.
				if err := UpdateRefCAS(ctx, bare, "refs/heads/"+baseBranch, j.NewMain, j.BaseSnapshot); err != nil {
					return err
				}
				if err := applyJournal(ctx, h, bare, j, nil, id); err != nil {
					return err
				}
				continue
			}
			if err := discardJournal(ctx, h, bare, j, id); err != nil {
				return err
			}
		default:
			// main is at neither: something moved it after the journal
			// was written. NewMain is a commit only this land built, so it
			// is in main's history exactly when the land's base CAS took
			// (a push or a GitHub pull may have moved main on since, and a
			// land would have reconciled this journal first): the land
			// happened and its records are finished. Otherwise it never
			// happened and the journal is discarded. A journal is retired
			// with its records, so one still here was never applied.
			landed, err := GitIsAncestor(ctx, bare, j.NewMain, mainTip)
			if err != nil {
				return err
			}
			if landed {
				if err := applyJournal(ctx, h, bare, j, nil, id); err != nil {
					return err
				}
				continue
			}
			if err := discardJournal(ctx, h, bare, j, id); err != nil {
				return err
			}
		}
	}
	return nil
}

// discardJournal drops the journal of a land that never happened, with
// the pins it wrote for its restacked reviews, as the land's own abandon
// does. A pin is deleted only while it still names the journal's tip (a
// compare-and-swap): the review may have taken that patchset number since,
// from a push, and its pin then belongs to that patchset.
func discardJournal(ctx context.Context, h *store.Handle, bare string, j *Journal, id string) error {
	for _, rec := range j.Records {
		if rec.Action != "restacked" {
			continue
		}
		if pinRef, err := refs.PatchsetRef(rec.ReviewID, rec.NewPatchsetNum); err == nil {
			if err := UpdateRefCAS(ctx, bare, pinRef, zeroOID, rec.NewTip); err != nil && !errors.Is(err, ErrRefNotAtOld) {
				log.WarnContext(ctx, "land recovery: delete a discarded land's pin", "ref", pinRef, "err", err)
			}
		}
	}
	return deleteJournal(ctx, h, id)
}

// zeroOID as UpdateRefCAS's new value deletes the ref.
const zeroOID = "0000000000000000000000000000000000000000"

// HasPending reports whether the repo h serves has any pending land
// journal. It only reads, so a read path can call it without the repo lock
// and take the lock for ReconcilePending only when a journal exists (a live
// land, or one a crash interrupted). Close h before taking that lock, and
// open a new one after it.
func HasPending(ctx context.Context, h *store.Handle) (bool, error) {
	ids, err := h.LandJournals(ctx)
	if err != nil {
		return false, err
	}
	return len(ids) > 0, nil
}

// PendingLandReviews lists the reviews the repo's pending land journals
// write (landed, restacked or flagged), in journal order, each once: what
// a caller that finishes them (ReconcilePending) catches up first. An
// unreadable journal is skipped, as ReconcilePending skips it.
func PendingLandReviews(ctx context.Context, h *store.Handle) ([]string, error) {
	ids, err := h.LandJournals(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	seen := map[string]bool{}
	for _, id := range ids {
		j, err := readJournal(ctx, h, id)
		if err != nil {
			continue
		}
		for _, r := range j.Records {
			if !seen[r.ReviewID] {
				seen[r.ReviewID] = true
				out = append(out, r.ReviewID)
			}
		}
	}
	return out, nil
}

func readJournal(ctx context.Context, h *store.Handle, id string) (*Journal, error) {
	body, err := h.LandJournal(ctx, id)
	if err != nil {
		return nil, err
	}
	var j Journal
	if err := json.Unmarshal(body, &j); err != nil {
		return nil, err
	}
	return &j, nil
}
