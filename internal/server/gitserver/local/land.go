package local

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// Land implements gitserver.Stacks: the atomic-land pipeline (review/landing)
// under the repo lock, from journal recovery to the CAS commit, with the
// app's gates asked through Callbacks.ApproveLand. The lock is held from
// resolving the stack to the last ref write and released before Land
// returns, so the app's wait on the mirror push it triggered never extends
// it.
//
// The order of checks is the order the app handler kept before the
// boundary, so a land that fails two gates reports the same one: an empty
// stack, the namespace and volume and skip-checks rights (LandStarting),
// stack and plan refusals, who may land, approvals and checks
// (LandPlanned), the build (conflicts), and the commit (base_moved).
//
// A repo that mirrors to GitHub has its base branch brought level with
// GitHub before each plan (checkMirror) and the new base pushed there before
// it moves here, leased on the tip just fetched. GitHub moving in between
// refuses that lease, and the land starts over from the fetch, up to
// landMirrorAttempts times. The first plan skips the fetch when the base is
// at the tip GitStack last confirmed on GitHub, which is nearly always; if
// GitHub moved since, the lease refuses the push and the land fetches.
func (st *Stacks) Land(ctx context.Context, req gitserver.LandRequest) (out gitserver.LandResult, err error) {
	// A land request marks what it lands ready, whether or not it lands
	// now (a missing approval, checks still running): the result, or the
	// refusal's details, say when it moved the line.
	readyRaised := ""
	defer func() {
		if readyRaised == "" {
			return
		}
		out.ReadyRaised = readyRaised
		var serr *gitserver.StackError
		if errors.As(err, &serr) {
			serr.Details = mergeDetails(serr.Details, map[string]any{"ready_raised": readyRaised})
		}
	}()
	bare, err := st.srv.path(req.Repo)
	if err != nil {
		return gitserver.LandResult{}, err
	}
	defer st.srv.settleSizeAfter(req.Repo, bare, &err)
	repoQual := req.Repo.String()
	// One span per step below, so a slow land's trace shows the step.
	ctx, endSpan := tracing.Start(ctx, "gitserver.Land", attribute.String("repo", repoQual))
	defer endSpan()

	// What the catch-up below records is published once the lock is
	// released (this defer runs after the unlock's).
	var owed []gitserver.Event
	defer func() { st.srv.publishOwed(ctx, owed) }()
	_, endWait := tracing.Start(ctx, "land.lock_wait")
	wl, err := lockRepo(ctx, req.Repo, bare)
	endWait()
	if err != nil {
		return gitserver.LandResult{}, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
	if err != nil {
		serr := internalErr("review_store", err)
		serr.Details = map[string]any{"phase": "stack"}
		return gitserver.LandResult{}, serr
	}
	defer h.Close()
	// Record what the branch (and the base it lands into) still owes before
	// anything reads the stack: a land planned from records behind the
	// manifest would land stale tips, or refuse records_behind.
	sctx, end := tracing.Start(ctx, "land.catch_up")
	owed, err = catchUpStack(sctx, h, req.Repo, bare, req.DefaultBranch, req.Branch)
	end()
	if err != nil {
		serr := catchUpStackErr(err)
		serr.Details = mergeDetails(serr.Details, map[string]any{"phase": "stack"})
		return gitserver.LandResult{}, serr
	}

	targetID := req.TargetReviewID
	if targetID == "" {
		// The top of the stack the manifest lists, never a stray above it.
		reviews, _, err := store.OpenStack(ctx, h, bare, repoQual, req.Branch)
		if err != nil {
			serr := internalErr("list", err)
			// Marks the failure as reading the stack, before the land began:
			// automerge retries those silently.
			serr.Details = map[string]any{"phase": "stack"}
			return gitserver.LandResult{}, serr
		}
		if len(reviews) == 0 {
			return gitserver.LandResult{}, nil
		}
		top := reviews[len(reviews)-1]
		// No uncovered commits: the branch tip must be the top review's
		// tip, or there are commits above the reviewed stack that must not
		// be merged.
		if req.RequireCovered && !stackFullyCovered(ctx, bare, req.Branch, top) {
			return gitserver.LandResult{}, stackErr(409, "uncovered", "the branch has commits no review covers", nil)
		}
		targetID = top.ReviewID
	}

	// The app's checks that need no plan, under the lock and before any
	// repair below writes: a read-only namespace or volume, the
	// skip-checks override.
	starting := gitserver.LandPlan{
		Stage:          gitserver.LandStarting,
		Repo:           req.Repo,
		Branch:         req.Branch,
		TargetReviewID: targetID,
		LanderULID:     req.LanderULID,
		LanderAgent:    req.LanderAgent,
		AutoRevert:     req.AutoRevert,
		SkipChecks:     req.SkipChecks,
	}
	sctx, end = tracing.Start(ctx, "land.approve_start")
	_, serr := st.approve(sctx, starting)
	end()
	if serr != nil {
		return gitserver.LandResult{}, serr
	}

	// Finish or discard any pending land journal before planning, so a land
	// interrupted by a crash is recovered rather than planned on top of
	// half-applied state.
	sctx, end = tracing.Start(ctx, "land.reconcile_pending")
	err = landing.ReconcilePending(sctx, h, bare)
	end()
	if err != nil {
		return gitserver.LandResult{}, internalErr("reconcile_pending", err)
	}
	// Heal position gaps left by older writers (an abandon after a partial
	// land numbered the survivors 6, 7, 8), which the plan's contiguity check
	// would otherwise refuse as dependency_not_landed.
	if err := store.CompactOpenPositions(ctx, h, bare, repoQual, req.Branch); err != nil {
		return gitserver.LandResult{}, internalErr("compact_positions", err)
	}
	// Heal a branch an older land left on its pre-land commits, so CI can run
	// on the rebased top this land is about to be gated on. The open stack
	// is read once for the heal and the first plan: the heal moves only git
	// refs, never a record, and the plan's versions are this read's, so its
	// commit refuses if a record changed since. A failed read is the plan's
	// to report, below.
	open, hasManifest, openErr := store.OpenStackRecords(ctx, h, bare, repoQual, req.Branch)
	if openErr == nil {
		readyRaised = raiseReadyLine(ctx, h, req.Branch, store.Reviews(open), targetID, req.LanderULID)
	}
	var moveEvents []string
	if mv := advanceLandedBranchOf(ctx, bare, req.Branch, store.Reviews(open)); openErr == nil && mv != nil {
		if id := st.publishMoves(ctx, h, req.Repo, gitserver.CauseRepair, req.LanderULID, []gitserver.BranchMove{*mv}); id != "" {
			moveEvents = append(moveEvents, id)
		}
	}
	// Validate merge_kind before planning, so a bad value is a 400 and not a
	// refusal from deeper in the land. A merge land is refused outright
	// (history is linear); it is never quietly landed as a squash.
	if code, msg, ok := store.CheckMergeKind(req.MergeKind); !ok {
		return gitserver.LandResult{}, stackErr(400, code, msg, nil)
	}
	// The base branch's catch-up with GitHub, over every attempt below: the
	// app learns of it with the land's own move, or here when the land stops
	// short of committing.
	var caughtUp *gitserver.BranchMove
	committed := false
	defer func() {
		if caughtUp != nil && !committed {
			st.publishMoves(ctx, h, req.Repo, gitserver.CausePull, req.LanderULID, []gitserver.BranchMove{*caughtUp})
		}
	}()
	assumeMirror := true
	misses := 0 // pushes refused because GitHub left the tip just fetched
	for attempt := 1; ; attempt++ {
		sctx, end := tracing.Start(ctx, "land.plan")
		var plan *landing.Plan
		var lerr *landing.LandErr
		switch {
		case attempt == 1 && openErr != nil:
			lerr = &landing.LandErr{Status: 500, Code: "list", Msg: openErr.Error()}
		case attempt == 1:
			plan, lerr = landing.BuildPlanFrom(sctx, h, bare, req.Branch, targetID, open, hasManifest)
		default:
			// The attempt before stopped at GitHub; plan from a fresh read.
			plan, lerr = landing.BuildPlan(sctx, h, bare, repoQual, req.Branch, targetID)
		}
		end()
		if lerr != nil {
			return gitserver.LandResult{}, fromLandErr(lerr)
		}
		// The landing policy is read once, from the default branch: the
		// policy already landed, never the one in the reviews being landed.
		// A catch-up with GitHub below never changes it: the default branch
		// never takes GitHub commits that change it.
		bodies, err := reviewpolicy.ReadConfigAt(ctx, bare, "refs/heads/"+req.DefaultBranch)
		if err != nil {
			return gitserver.LandResult{}, internalErr("landing_policy", err)
		}
		baseBranch := plan.Landing[0].BaseBranch
		// A GitHub-managed branch follows GitHub; landing into it here would
		// be overwritten by the next pull (and never mirrored out).
		if baseBranch != "" {
			if f := reviewpolicy.FileFromBodies(bodies[0], bodies[1], &registry.Repo{DefaultBranch: req.DefaultBranch}); f.GitHubManaged(baseBranch) {
				return gitserver.LandResult{}, stackErr(409, store.BaseGitHubManaged,
					store.ManagedBaseMsg(req.Branch, baseBranch),
					map[string]any{"base_branch": baseBranch})
			}
		}
		if serr := st.landHeld(ctx, req); serr != nil {
			return gitserver.LandResult{}, serr
		}
		sctx, end = tracing.Start(ctx, "land.check_mirror")
		mirror, moved, serr := st.checkMirror(sctx, req, bare, baseBranch, assumeMirror)
		end()
		if serr != nil {
			return gitserver.LandResult{}, serr
		}
		if moved != nil {
			if caughtUp == nil {
				caughtUp = moved
			} else {
				caughtUp.New, caughtUp.Lease = moved.New, moved.Lease
			}
			if plan, lerr = landing.BuildPlan(ctx, h, bare, repoQual, req.Branch, targetID); lerr != nil {
				return gitserver.LandResult{}, fromLandErr(lerr)
			}
		}
		// Only the reviews holding a manifest row count as completing the
		// stack for the fixes autoclose. Read them before CommitLand and the
		// manifest sync rewrite the manifest.
		landingIDs := make([]string, 0, len(plan.Landing))
		for _, rev := range plan.Landing {
			landingIDs = append(landingIDs, rev.ReviewID)
		}
		completed := manifestRows(ctx, bare, req.Branch, landingIDs...)
		plan.LandedBy = req.LanderULID
		if plan.LandedBy == "" {
			plan.LandedBy = refs.AutomergeULID
			if req.AutoRevert {
				plan.LandedBy = refs.AutorevertULID
			}
		}
		plan.ReviewURLPrefix = req.ReviewURLPrefix
		// A lane's commits are the contributor's: its squash keeps them as
		// author, not the maintainer who lands it.
		plan.KeepAuthors = refs.IsLaneKey(req.Branch)

		sctx, end = tracing.Start(ctx, "land.facts")
		planned, err := st.landFacts(sctx, req, h, bare, plan, landingIDs, bodies)
		end()
		if err != nil {
			return gitserver.LandResult{}, internalErr("land_facts", err)
		}
		sctx, end = tracing.Start(ctx, "land.approve")
		verdict, serr := st.approve(sctx, planned)
		end()
		if serr != nil {
			return gitserver.LandResult{}, serr
		}
		plan.Checks = verdict.Checks

		commitOpts, landerAs, err := st.commitAuthor(ctx, req.LanderULID)
		if err != nil {
			return gitserver.LandResult{}, internalErr("identity", err)
		}
		// An owner branch's squash lands are the review authors' work,
		// whoever lands them (an automerge included).
		if !plan.KeepAuthors {
			plan.Authors = st.reviewAuthors(ctx, plan.Landing)
		}
		sctx, end = tracing.Start(ctx, "land.build")
		newMain, landed, berr := landing.BuildLandedHistoryWithOptions(sctx, bare, plan, req.MergeKind, req.Message, commitOpts)
		end()
		if berr != nil {
			var lc *landing.LandConflictErr
			if errors.As(berr, &lc) {
				if lc.Code == "behind_base" && mirror != nil && mirror.assumed {
					// Name the conflict against GitHub's real tip, so the
					// rebase it asks for is onto a base that is current.
					assumeMirror = false
					continue
				}
				details := map[string]any{"review_id": lc.ReviewID}
				if lc.Code == "behind_base" {
					details["required_action"] = "rebase locally and gs push"
					if len(lc.ConflictFiles) > 0 {
						details["conflicting_files"] = lc.ConflictFiles
					}
					// Flag it, so the review says it needs a rebase
					// before anyone tries to land it again, and an
					// automerge stops retrying. A push rebased onto
					// this base clears it.
					if err := flagLandConflict(ctx, h, lc, plan.BaseSnapshot); err != nil {
						log.WarnContext(ctx, "land: flag needs_rebase", "review", lc.ReviewID, "err", err)
					} else {
						details["needs_rebase"] = true
					}
				}
				return gitserver.LandResult{}, stackErr(409, lc.Code, lc.Msg, details)
			}
			return gitserver.LandResult{}, internalErr("build", berr)
		}

		sctx, end = tracing.Start(ctx, "land.restack")
		restacked, flagged, rerr := landing.RestackUppersWithOptions(sctx, bare, plan, newMain, len(plan.Landing), commitOpts)
		end()
		if rerr != nil {
			return gitserver.LandResult{}, internalErr("restack", rerr)
		}
		baseMove := gitserver.BranchMove{Branch: baseBranch, Old: plan.BaseSnapshot, New: newMain}
		var push func(context.Context) error
		var pushErr string
		if mirror != nil {
			p := mirror.push(bare, newMain, &baseMove, &pushErr)
			push = func(ctx context.Context) error {
				ctx, end := tracing.Start(ctx, "land.mirror_push")
				defer end()
				return p(ctx)
			}
		}
		// From here the land runs to its end even if the caller goes away: a
		// journal abandoned half way would be finished by recovery once it
		// may have reached GitHub.
		sctx, end = tracing.Start(context.WithoutCancel(ctx), "land.commit")
		cerr := landing.CommitLandPushing(sctx, h, bare, plan, newMain, landed, restacked, flagged, push)
		end()
		if cerr != nil {
			if errors.Is(cerr, errMirrorMoved) {
				if mirror.assumed {
					log.InfoContext(ctx, "land: GitHub is not at the tip last confirmed there; fetching it", "repo", repoQual, "branch", baseBranch)
					assumeMirror = false
					continue
				}
				if misses++; misses < landMirrorAttempts {
					log.InfoContext(ctx, "land: GitHub moved during the push; trying again", "repo", repoQual, "branch", baseBranch, "attempt", attempt)
					continue
				}
				return gitserver.LandResult{}, mirrorMovedErr(baseBranch, misses)
			}
			if le, ok := landing.AsLandErr(cerr); ok {
				return gitserver.LandResult{}, fromLandErr(le)
			}
			return gitserver.LandResult{}, internalErr("commit", cerr)
		}
		committed = true
		sctx, end = tracing.Start(ctx, "land.after")
		moves := []gitserver.BranchMove{baseMove}
		// Move the branch onto the rebased reviews above the landed prefix,
		// then make the manifest match: drop the landed rows and carry the
		// restacked tips, as the author's next gs sync would.
		if mv := advanceLandedBranch(sctx, h, bare, repoQual, req.Branch); mv != nil {
			moves = append(moves, *mv)
		}
		syncManifestAfterServerMove(sctx, h, bare, req.Branch)
		var branchDeleted bool
		var branchKept string
		if refs.IsLaneKey(req.Branch) {
			// A lane is the contributor's, never a branch a land deletes
			// on request; it retires once nothing is left on it.
			branchDeleted = retireLandedLane(sctx, h, bare, repoQual, req.Branch, plan.Landing[len(plan.Landing)-1])
		} else if req.DeleteBranch {
			top := plan.Landing[len(plan.Landing)-1]
			mv, kept := deleteLandedBranch(sctx, h, bare, repoQual, req.Branch, baseBranch, req.DefaultBranch, top)
			if mv != nil {
				moves = append(moves, *mv)
				branchDeleted = true
			}
			branchKept = kept
		}
		// The squash commits the server authored as a person, before the
		// moves that put them on the base.
		st.publishServerCommits(sctx, req.Repo, squashAuthors(plan, landed, landerAs))
		// The app mirrors the moves, in order, and retires the CI requests
		// of the landed reviews and of the restacked ones (their tips moved).
		if id := st.publishMoves(sctx, h, req.Repo, gitserver.CauseLand, req.LanderULID, moves); id != "" {
			moveEvents = append(moveEvents, id)
		}
		end()

		res := gitserver.LandResult{BaseBranch: baseBranch, NewBaseSHA: newMain, Moves: moves, Completed: completed, MoveEvents: moveEvents, MirrorPushErr: pushErr,
			BranchDeleted: branchDeleted, BranchKept: branchKept}
		authors := make(map[string]string, len(plan.Landing))
		for _, rev := range plan.Landing {
			authors[rev.ReviewID] = rev.AuthorULID
		}
		for _, l := range landed {
			res.Landed = append(res.Landed, gitserver.LandedReview{ReviewID: l.ReviewID, SHA: l.CommitSHA, AuthorULID: authors[l.ReviewID]})
		}
		for _, rr := range restacked {
			res.Restacked = append(res.Restacked, gitserver.RestackedReview{
				ReviewID: rr.ReviewID, Patchset: rr.NewPatchsetNum, TipSHA: rr.NewTip, Position: rr.NewPosition})
		}
		for _, f := range flagged {
			res.NeedsRebase = append(res.NeedsRebase, gitserver.NeedsRebase{
				ReviewID: f.ReviewID, OntoSHA: f.Onto, Files: f.ConflictFiles, Position: f.NewPosition})
		}
		return res, nil
	}
}

// approve asks the app whether the land may go on, and returns its
// verdict when it may. The callback fails closed: an error refuses the
// land.
func (st *Stacks) approve(ctx context.Context, plan gitserver.LandPlan) (gitserver.Verdict, *gitserver.StackError) {
	if st.cb == nil {
		return gitserver.Verdict{}, internalErr("approve_land", errors.New("no app callbacks"))
	}
	v, err := st.cb.ApproveLand(ctx, plan)
	if err != nil {
		return gitserver.Verdict{}, internalErr("approve_land", err)
	}
	if v.Allow {
		return v, nil
	}
	return gitserver.Verdict{}, &gitserver.StackError{Status: v.Status, Code: v.Code, Message: v.Message, Details: v.Details}
}

// landFacts is the LandPlanned view of plan: the landing reviews with what
// their approval depends on, and the facts the checks gate decorates a
// refusal with. LGTMs come from one batched read and the CI request from
// the review store; the rest is read in process, so asking for an answer
// the app ends up not needing (an owner bypasses approvals) costs no more
// git processes. The exceptions run git per review, and only when the
// default branch's policy asks for them: the change facts for a
// policy.star or a review that may change it.
func (st *Stacks) landFacts(ctx context.Context, req gitserver.LandRequest, h *store.Handle, bare string, plan *landing.Plan, ids []string, bodies [][]byte) (gitserver.LandPlan, error) {
	out := gitserver.LandPlan{
		Stage:          gitserver.LandPlanned,
		Repo:           req.Repo,
		Branch:         req.Branch,
		TargetReviewID: plan.TargetID,
		BaseBranch:     plan.Landing[0].BaseBranch,
		BaseSHA:        plan.BaseSnapshot,
		MergeKind:      req.MergeKind,
		LanderULID:     req.LanderULID,
		LanderAgent:    req.LanderAgent,
		AutoRevert:     req.AutoRevert,
		SkipChecks:     req.SkipChecks,
		Config:         gitserver.ConfigFiles{},
		ExpectedTips:   req.ExpectedTips,
	}
	for i, p := range reviewpolicy.ConfigPaths {
		if bodies[i] != nil {
			out.Config[p] = bodies[i]
		}
	}
	for _, u := range plan.Uppers {
		out.Uppers = append(out.Uppers, *u)
	}
	r, err := gogit.PlainOpen(bare)
	if err != nil {
		return out, fmt.Errorf("open repo: %w", err)
	}
	lgtms, lgtmErr := projection.LGTMStates(ctx, h, ids)
	script := out.Config[policyscript.Path] != nil
	// The CLA gate reads a lane's land, and on an owner branch the
	// reviews imported from a GitHub pull request (their author is a
	// contributor too): those reviews' commit authors.
	lane := refs.IsLaneKey(req.Branch)
	// In a lane, the trust list is owner-controlled too: the root one, and
	// the one the base's [vouch] file names.
	laneFiles := reviewpolicy.LaneOwnerControlledFiles(out.Config[reviewpolicy.PolicyPath])
	for _, rev := range plan.Landing {
		lr := gitserver.LandingReview{Review: *rev, SignalsErr: lgtmErr}
		if lgtmErr == nil {
			lr.Signals = gitserver.ReviewSignals{LGTMs: lgtms[rev.ReviewID]}
		}
		lr.TouchesConfig, lr.TouchesConfigErr = touchesOwnerControlled(ctx, r, bare, rev, laneFiles)
		// A review that changes policy.star runs its own version on
		// itself, whether or not the base has one. Without a script in
		// force only such a review needs its change facts, and only one
		// that changes an owner-controlled file can be one: its
		// policy.star entry is compared first, so the rest (policy.toml,
		// .github or .buildkite in a lane) cost no diff.
		needChange := script
		if !script && (lr.TouchesConfig || lr.TouchesConfigErr != nil) {
			touched, err := touchesScript(ctx, r, bare, rev)
			needChange = touched || err != nil
		}
		if needChange {
			lr.PolicyChange, lr.PolicyChangeErr = policyChange(ctx, bare, rev, refTip(r, "refs/heads/"+rev.BaseBranch))
		}
		// The CLA a land needs comes from policy.star's signed(), which
		// only the app can run, so a lane's commit authors are read
		// whenever there is a script.
		if script && (lane || fromPullRequest(rev)) {
			lr.AuthorEmails, lr.AuthorEmailsErr = authorEmails(r, rev)
		}
		out.Reviews = append(out.Reviews, lr)
	}
	out.BranchSHA = refTip(r, refs.StackTipRef(req.Branch))
	return out, nil
}

// fromPullRequest reports whether rev was imported from a GitHub pull
// request, ejected since or not: it keeps the pull request's author.
func fromPullRequest(rev *store.Review) bool {
	return rev.OriginAuthorID != 0 || rev.OriginAuthor != ""
}

// deleteLandedBranch deletes branch after a land that asked for it
// (LandRequest.DeleteBranch), the server side of gs cleanup's remote
// delete. It runs under the land's repo lock, after the commit, and deletes
// only a branch the land finished: no open review left on it, and the ref
// still at the landed top's tip, so commits above the reviewed stack are
// never dropped. The stack description retires with it, as a branch-delete
// push does; the manifest and review records stay, for gs cleanup and the
// review pages. It returns the move to publish (the mirror deletes the
// branch on GitHub), or nil and why the branch was kept. A failure keeps
// the branch and is logged: the land itself has committed.
func deleteLandedBranch(ctx context.Context, h *store.Handle, bare, repoQual, branch, baseBranch, defaultBranch string, top *store.Review) (*gitserver.BranchMove, string) {
	if branch == baseBranch || branch == defaultBranch {
		return nil, "it is a base branch"
	}
	open, _, err := store.OpenStack(ctx, h, bare, repoQual, branch)
	if err != nil {
		log.WarnContext(ctx, "land: delete branch: list open reviews", "branch", branch, "err", err)
		return nil, "its reviews could not be read"
	}
	if len(open) > 0 {
		return nil, "it still has open reviews"
	}
	ref := refs.StackTipRef(branch)
	cur, err := refs.ReadTip(ctx, bare, ref)
	if errors.Is(err, refs.ErrNoSuchRef) {
		return nil, ""
	}
	if err != nil {
		log.WarnContext(ctx, "land: delete branch: read ref", "branch", branch, "err", err)
		return nil, "its tip could not be read"
	}
	if len(top.Patchsets) == 0 || cur != top.Patchsets[len(top.Patchsets)-1].TipSHA {
		return nil, "it has commits no review covers"
	}
	if err := landing.UpdateRefCAS(ctx, bare, ref, zeroSHA, cur); err != nil {
		log.WarnContext(ctx, "land: delete branch", "branch", branch, "err", err)
		return nil, "deleting it failed"
	}
	if err := store.DeleteBranchDescription(ctx, h, branch); err != nil {
		log.WarnContext(ctx, "land: delete branch: clear stack description", "branch", branch, "err", err)
	}
	return &gitserver.BranchMove{Branch: branch, Old: cur, New: zeroSHA}, ""
}

// retireLandedLane deletes a lane's tip, manifest and stack description
// after a land that left no open review on it, under the land's repo lock.
// A lane whose tip carries commits no review covers is kept, as
// deleteLandedBranch keeps such a branch. Nothing is mirrored: a lane
// never is. A failure keeps the lane and is logged; the land has
// committed, and DropLanes or the next land retires it.
func retireLandedLane(ctx context.Context, h *store.Handle, bare, repoQual, key string, top *store.Review) bool {
	open, _, err := store.OpenStack(ctx, h, bare, repoQual, key)
	if err != nil {
		log.WarnContext(ctx, "land: retire lane: list open reviews", "lane", key, "err", err)
		return false
	}
	if len(open) > 0 {
		return false
	}
	tipRef := refs.StackTipRef(key)
	cur, err := refs.ReadTip(ctx, bare, tipRef)
	switch {
	case errors.Is(err, refs.ErrNoSuchRef):
		cur = ""
	case err != nil:
		log.WarnContext(ctx, "land: retire lane: read tip", "lane", key, "err", err)
		return false
	case len(top.Patchsets) == 0 || cur != top.Patchsets[len(top.Patchsets)-1].TipSHA:
		return false
	}
	// The tip first, by compare-and-swap: when it moved, the lane keeps
	// its manifest too.
	if cur != "" {
		if err := landing.UpdateRefCAS(ctx, bare, tipRef, zeroSHA, cur); err != nil {
			log.WarnContext(ctx, "land: retire lane: delete tip", "lane", key, "err", err)
			return false
		}
	}
	if err := socket.DeleteManifestRef(ctx, h, bare, key); err != nil && !errors.Is(err, refs.ErrNoSuchRef) {
		log.WarnContext(ctx, "land: retire lane: delete manifest", "lane", key, "err", err)
		return false
	}
	if err := store.DeleteBranchDescription(ctx, h, key); err != nil {
		log.WarnContext(ctx, "land: retire lane: clear stack description", "lane", key, "err", err)
	}
	return true
}

// stackFullyCovered reports whether the branch tip equals the top review's
// latest patchset tip: no commits on the branch above the reviewed stack. A
// missing branch ref or top patchset is not covered.
func stackFullyCovered(ctx context.Context, bare, branch string, top *store.Review) bool {
	if len(top.Patchsets) == 0 {
		return false
	}
	topTip := top.Patchsets[len(top.Patchsets)-1].TipSHA
	if topTip == "" {
		return false
	}
	branchTip, found, err := revParseVerify(ctx, bare, refs.StackTipRef(branch))
	if err != nil || !found || branchTip == "" {
		return false
	}
	return branchTip == topTip
}

// authorEmails are the author emails of the commits in rev's latest
// patchset, lowercased. A commit with no author email refuses them
// (gitserver.ErrEmptyAuthorEmail).
func authorEmails(r *gogit.Repository, rev *store.Review) ([]string, error) {
	if len(rev.Patchsets) == 0 {
		return nil, nil
	}
	ps := rev.Patchsets[len(rev.Patchsets)-1]
	shas := ps.CommitSHAs
	if len(shas) == 0 && ps.TipSHA != "" {
		shas = []string{ps.TipSHA}
	}
	var out []string
	for _, sha := range shas {
		if !plumbing.IsHash(sha) {
			return nil, fmt.Errorf("not a commit id: %q", sha)
		}
		c, err := r.CommitObject(plumbing.NewHash(sha))
		if err != nil {
			return nil, fmt.Errorf("read commit %s: %w", sha, err)
		}
		email := strings.ToLower(strings.TrimSpace(c.Author.Email))
		if email == "" {
			return nil, fmt.Errorf("commit %s: %w", sha, gitserver.ErrEmptyAuthorEmail)
		}
		out = append(out, email)
	}
	return out, nil
}

// refTip is the commit ref names, "" when it is absent or unreadable.
func refTip(r *gogit.Repository, ref string) string {
	got, err := r.Reference(plumbing.ReferenceName(ref), true)
	if err != nil {
		return ""
	}
	return got.Hash().String()
}

// entryAt finds the non-directory entry at path in commit sha's tree.
func entryAt(r *gogit.Repository, sha, path string) (*object.TreeEntry, bool, error) {
	entry, err := treeEntryAt(r, sha, path)
	if err != nil || entry == nil || entry.Mode == filemode.Dir {
		return nil, false, err
	}
	return entry, true, nil
}

// touchesOwnerControlled answers reviewpolicy.ReviewTouchesOwnersFile in
// process: whether the review's latest patchset changes a file only an
// owner may change. `git diff --name-status base tip -- <paths>` lists a
// path exactly when its entry (blob and mode) differs between the two
// trees, so comparing the entries gives the same answer. When the patchset
// records no base, the base is the merge base with the review's base
// branch; a history with more than one merge base asks git, as the
// policy package does. laneFiles are the files owner-controlled in a lane
// besides the reviewpolicy.LaneOwnerControlledDirs directories
// (reviewpolicy.LaneOwnerControlledFiles of the base's policy).
func touchesOwnerControlled(ctx context.Context, r *gogit.Repository, bare string, rev *store.Review, laneFiles []string) (bool, error) {
	base, tip, ok, err := sliceRange(r, rev)
	if err != nil || tip == "" {
		return false, err
	}
	if !ok {
		return reviewpolicy.ReviewTouchesOwnersFile(ctx, bare, rev)
	}
	paths := reviewpolicy.OwnerControlledPaths
	lane := refs.IsLaneKey(rev.BranchName)
	if lane {
		// In a lane the trust list is owner-controlled too.
		paths = append(slices.Clone(paths), laneFiles...)
	}
	if changed, err := pathsChanged(r, rev, base, tip, paths); err != nil || changed {
		return changed, err
	}
	if !lane {
		return false, nil
	}
	// In a lane, anything under .github or .buildkite is owner-controlled
	// too: a directory's tree entry changes exactly when the diff lists a
	// path under it.
	for _, dir := range reviewpolicy.LaneOwnerControlledDirs {
		before, err := treeEntryAt(r, base, dir)
		if err != nil {
			return false, fmt.Errorf("diff %s for %s: %w", dir, rev.ReviewID, err)
		}
		after, err := treeEntryAt(r, tip, dir)
		if err != nil {
			return false, fmt.Errorf("diff %s for %s: %w", dir, rev.ReviewID, err)
		}
		if (before == nil) != (after == nil) || (before != nil && (before.Hash != after.Hash || before.Mode != after.Mode)) {
			return true, nil
		}
	}
	return false, nil
}

// sliceRange is rev's latest patchset as a base..tip range, read in
// process: its recorded base, else the merge base of its tip with the
// review's base branch. tip is "" (and err nil) when there is nothing to
// diff; ok is false when the history has more than one merge base, where
// the caller asks git, as the policy package does.
func sliceRange(r *gogit.Repository, rev *store.Review) (base, tip string, ok bool, err error) {
	if rev == nil || len(rev.Patchsets) == 0 {
		return "", "", true, nil
	}
	ps := rev.Patchsets[len(rev.Patchsets)-1]
	if ps.TipSHA == "" {
		return "", "", true, nil
	}
	if ps.BaseSHA != "" {
		return ps.BaseSHA, ps.TipSHA, true, nil
	}
	if rev.BaseBranch == "" {
		return "", "", true, nil
	}
	mb, ok, err := soleMergeBase(r, ps.TipSHA, "refs/heads/"+rev.BaseBranch)
	if err != nil {
		return "", "", false, fmt.Errorf("resolve review base for %s: %w", rev.ReviewID, err)
	}
	return mb, ps.TipSHA, ok, nil
}

// pathsChanged reports whether any of paths differs between base's and
// tip's trees: added, deleted, or a new blob or mode. `git diff
// --name-status base tip -- <paths>` lists a path exactly then.
func pathsChanged(r *gogit.Repository, rev *store.Review, base, tip string, paths []string) (bool, error) {
	for _, path := range paths {
		before, hadBefore, err := entryAt(r, base, path)
		if err != nil {
			return false, fmt.Errorf("diff %s for %s: %w", path, rev.ReviewID, err)
		}
		after, hasAfter, err := entryAt(r, tip, path)
		if err != nil {
			return false, fmt.Errorf("diff %s for %s: %w", path, rev.ReviewID, err)
		}
		if hadBefore != hasAfter || (hadBefore && (before.Hash != after.Hash || before.Mode != after.Mode)) {
			return true, nil
		}
	}
	return false, nil
}

// touchesScript answers in process whether rev's latest patchset changes
// policyscript.Path, as touchesOwnerControlled does for its paths: one
// tree entry compared at each end, where reading the change facts
// (policyChange) would cost a diff and more.
func touchesScript(ctx context.Context, r *gogit.Repository, bare string, rev *store.Review) (bool, error) {
	base, tip, ok, err := sliceRange(r, rev)
	if err != nil || tip == "" {
		return false, err
	}
	if !ok {
		return reviewpolicy.ReviewTouchesPath(ctx, bare, rev, policyscript.Path)
	}
	return pathsChanged(r, rev, base, tip, []string{policyscript.Path})
}

// treeEntryAt is the entry at path in commit sha's tree, a directory as
// well as a file; nil when there is none.
func treeEntryAt(r *gogit.Repository, sha, path string) (*object.TreeEntry, error) {
	if !plumbing.IsHash(sha) {
		return nil, fmt.Errorf("not a commit id: %q", sha)
	}
	commit, err := r.CommitObject(plumbing.NewHash(sha))
	if err != nil {
		return nil, fmt.Errorf("read commit %s: %w", sha, err)
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, fmt.Errorf("read tree of %s: %w", sha, err)
	}
	entry, err := tree.FindEntry(path)
	if errors.Is(err, object.ErrEntryNotFound) || errors.Is(err, object.ErrDirectoryNotFound) {
		return nil, nil
	}
	return entry, err
}

// soleMergeBase returns the merge base of tip and the commit ref names
// when there is exactly one; ok is false when there are several, where
// git's choice among them is its own.
func soleMergeBase(r *gogit.Repository, tip, ref string) (string, bool, error) {
	if !plumbing.IsHash(tip) {
		return "", false, fmt.Errorf("not a commit id: %q", tip)
	}
	a, err := r.CommitObject(plumbing.NewHash(tip))
	if err != nil {
		return "", false, err
	}
	other, err := r.Reference(plumbing.ReferenceName(ref), true)
	if err != nil {
		return "", false, err
	}
	b, err := r.CommitObject(other.Hash())
	if err != nil {
		return "", false, err
	}
	bases, err := a.MergeBase(b)
	if err != nil {
		return "", false, err
	}
	switch len(bases) {
	case 0:
		return "", false, fmt.Errorf("no merge base between %s and %s", tip, ref)
	case 1:
		return bases[0].Hash.String(), true, nil
	}
	return "", false, nil
}

// squashAuthors are the land commits the server authored as a person: each
// squash land of an owner branch's review, as its author (plan.Authors) or,
// for a review whose author could not be named, as the lander (landerAs,
// "" when the land carries the server's own identity). A rebase land and a
// lane's squash keep their commits' authors, so neither is named.
func squashAuthors(plan *landing.Plan, landed []landing.LandedRec, landerAs string) []gitserver.ServerCommit {
	if plan.KeepAuthors {
		return nil
	}
	authorOf := make(map[string]string, len(plan.Landing))
	for _, rev := range plan.Landing {
		authorOf[rev.ReviewID] = rev.AuthorULID
	}
	var out []gitserver.ServerCommit
	for _, l := range landed {
		if l.MergeKind == store.MergeKindRebase {
			continue
		}
		user := landerAs
		if a := plan.Authors[l.ReviewID]; a.Name != "" && a.Email != "" {
			user = authorOf[l.ReviewID]
		}
		if user != "" {
			out = append(out, gitserver.ServerCommit{SHA: l.CommitSHA, UserULID: user})
		}
	}
	return out
}

// raiseReadyLine raises branch's ready line to target, the top of a land
// request, when it sits below it in stack (the open stack, bottom first):
// asking to land a review asks for it to be reviewed. It returns target
// when the line moved, "" otherwise. The line is read outside a unit of
// work, which the repo lock the land holds makes safe (every move of a
// line takes it), so a land that leaves the line alone costs one round
// trip. Best effort: a land never fails on the line, which a failed
// write leaves where it was (logged).
func raiseReadyLine(ctx context.Context, h *store.Handle, branch string, stack []*store.Review, target, landerULID string) string {
	line, err := h.ReadyLine(ctx, branch)
	if err == nil && !store.RaisesReadyLine(store.ReviewIDs(stack), line, target) {
		return ""
	}
	if err == nil {
		err = store.Apply(ctx, h, func(w store.Writer) error {
			return w.SetReadyLine(ctx, branch, target, landerULID)
		})
	}
	if err != nil {
		log.WarnContext(ctx, "land: raise the ready line", "branch", branch, "target", target, "err", err)
		return ""
	}
	return target
}

// flagLandConflict flags lc's review needs_rebase onto base, the base
// branch's tip the land read: the land's own commits below it are never
// published, so a push could never descend from them. The files are the
// ones the land could not replay.
func flagLandConflict(ctx context.Context, h *store.Handle, lc *landing.LandConflictErr, base string) error {
	return store.Mutate(ctx, h, lc.ReviewID, func(rec *store.Review) error {
		rec.NeedsRebase = true
		rec.RebaseOntoSHA = base
		rec.RebaseConflictFiles = append([]string(nil), lc.ConflictFiles...)
		return nil
	})
}
