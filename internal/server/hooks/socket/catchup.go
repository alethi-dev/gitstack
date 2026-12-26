package socket

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Catch-up (docs/design/2026-10-20-review-data-in-postgres.md, A push) is
// how a repo whose review data is in Postgres records its manifest pushes.
// Postgres keeps, for each stacked branch, the manifest its review records
// reflect (the recorded manifest); the branch's manifest ref is what git
// has. When the two differ, the branch owes bookkeeping, and a catch-up
// records it:
//
//  1. Read the manifest ref and the recorded manifest. Equal, or the branch
//     or its manifest ref gone: nothing to do.
//  2. Classify each row of the current manifest against the recorded one,
//     as a push from git is classified against its old manifest (git reads
//     and the record reads, nothing written), then write the new patchsets'
//     GC pins: git first, so no git runs inside the transaction.
//  3. One unit of work (one transaction, under reviewdb's 5-second
//     deadline), taking rows in the lock order (the repo's review_repos
//     row, then the branch's review_branches row, then reviews): set the
//     recorded manifest to the current blob, compared with the value read
//     in step 1, which is the double-record guard (no match: someone else
//     recorded it; nothing is written); allocate the push number; append
//     the patchsets (creating missing records, clearing needs_rebase,
//     stamping the repo's name); withdraw the LGTMs a resetting patchset
//     resets; apply the manifest's resolves as its pusher; store the lines
//     the client parses on the newest push row of the blob.
//
// A catch-up runs under the repo lock, for the one branch in hand, by: the
// push's own post-receive, the branch's next pre-receive (before it
// validates the new push, so two pushes are never folded into one), the
// minute job, and (step 8) every repo-locked operation that acts on the
// branch. It is idempotent: whoever gets there first records; anyone after
// finds the two equal, or loses the compare, and writes nothing.
//
// A manifest deletion (gs push --clear-manifest) records nothing and is
// never refused for a branch that owes a catch-up: it is the user's own
// way out of a branch whose catch-up keeps failing. Its post-receive
// clears the recorded manifest only when the records reflected the
// deleted manifest. Over an unrecorded push the recorded manifest stays
// at the last one the records reflect, and the unrecorded push's
// patchsets and resolves are dropped with its manifest. That stale value
// is correct in effect: with the manifest ref gone nothing is owed, and
// the next stack pushed on the branch is classified against the manifest
// the records still reflect, so a review it shares with that manifest
// gets its next patchset and a new review its first.

// CatchUp is what one catch-up of a branch did.
type CatchUp struct {
	Branch string
	// Manifest is the branch's manifest blob the catch-up found; "" when
	// the branch or its manifest ref is gone, and it did nothing.
	Manifest string
	// Recorded is true when this catch-up wrote the records; false when
	// nothing was owed or another catch-up recorded it first.
	Recorded bool
	// Result is what it recorded: the push number, the patchsets, the
	// client's lines and whether the stack's shape changed.
	Result PushResult
	// Records are the review records it wrote, at their new versions.
	Records []gitserver.ReviewRecord
	// Base is the base branch the recorded manifest names once the
	// catch-up is done ("" for the repo default), when BaseKnown: the
	// manifest was recorded already, or this catch-up recorded it. A
	// caller that wants the base reads the recorded manifest otherwise.
	Base      string
	BaseKnown bool
}

// ReviewsChanged is the event a catch-up that recorded something
// publishes; ok is false when it recorded nothing.
func (cu *CatchUp) ReviewsChanged(repo gitserver.RepoID) (gitserver.ReviewsChanged, bool) {
	if cu == nil || !cu.Recorded || repo.ID == "" {
		return gitserver.ReviewsChanged{}, false
	}
	return reviewsChangedEvent(repo, cu.Branch, cu.Result, cu.Records), true
}

// reviewsChangedEvent is the ReviewsChanged event for a recorded push of
// branch: the patchsets it allocated and the review records it wrote.
func reviewsChangedEvent(repo gitserver.RepoID, branch string, result PushResult, records []gitserver.ReviewRecord) gitserver.ReviewsChanged {
	patchsets := make([]gitserver.PatchsetAllocated, 0, len(result.Patchsets))
	for _, ps := range result.Patchsets {
		patchsets = append(patchsets, gitserver.PatchsetAllocated{ReviewID: ps.ReviewID, Num: ps.Num, Kind: ps.Kind})
	}
	return gitserver.ReviewsChanged{
		EventHeader:  newEventHeader(repo),
		Cause:        gitserver.CausePush,
		Branch:       branch,
		Reviews:      records,
		Patchsets:    patchsets,
		StackChanged: result.StackChanged,
		Fixes:        result.Fixes,
		Unfixed:      result.Unfixed,
	}
}

// Events are what a catch-up run outside its push's post-receive
// publishes, once the repo lock is released: the ReviewsChanged event, and
// a BranchesMoved event that moves nothing (CauseCatchUp), so the app
// sweeps the repo's CI requests again. The sweep the push itself triggered
// ran before these records existed. None when it recorded nothing.
func (cu *CatchUp) Events(repo gitserver.RepoID) []gitserver.Event {
	ev, ok := cu.ReviewsChanged(repo)
	if !ok {
		return nil
	}
	return []gitserver.Event{ev, gitserver.BranchesMoved{EventHeader: newEventHeader(repo), Cause: gitserver.CauseCatchUp}}
}

// CatchupError is a catch-up that failed for a reason other than review
// storage being unavailable: an unreadable manifest, a record that does
// not load, a bug. It counted a strike against the branch.
type CatchupError struct {
	// Repo is the repo's "ns/name" ("" when the caller did not know it),
	// Branch the branch.
	Repo, Branch string
	// Strikes is the branch's failures in a row, this one included; 0 when
	// counting it failed too.
	Strikes int
	Err     error
}

// Error is the refusal users see: what failed and the operator's way out.
func (e *CatchupError) Error() string {
	return fmt.Sprintf("the last push to this branch could not be recorded: %v; %s", e.Err, e.SkipHint())
}

func (e *CatchupError) Unwrap() error { return e.Err }

// SkipHint names the operator's command that force-records the branch.
func (e *CatchupError) SkipHint() string {
	repo := e.Repo
	if repo == "" {
		repo = "<repo>"
	}
	return fmt.Sprintf("an operator can run `gsadmin reviews skip-push %s %s`", repo, e.Branch)
}

// transientCatchup reports whether err is a catch-up failure that is not
// the branch's fault, and counts no strike: review storage unavailable
// (Postgres unreachable, out of connections), or a caller that gave up.
// A unit of work that began and ran past its deadline is a strike: it is
// this branch's catch-up that is too slow, and it would refuse forever
// unseen otherwise.
func transientCatchup(ctx context.Context, err error) bool {
	if errors.Is(err, store.ErrUnitDeadline) && ctx.Err() == nil {
		return false
	}
	return errors.Is(err, store.ErrUnavailable) || errors.Is(err, context.Canceled) || ctx.Err() != nil
}

// catchUpUnitTimeout is the deadline of a catch-up's unit of work that
// writes rows patchsets and resolves: reviewdb's 5 seconds, plus 100ms a
// row, at most store.MaxUnitTimeout (30s). The unit holds the repo's
// review_repos row, which every comment and every other write on the repo
// waits for, so a small push keeps the deadline every unit has, and only
// a stack that writes many records gets more. A var so tests can shorten
// it.
var catchUpUnitTimeout = func(rows int) time.Duration {
	return min(5*time.Second+time.Duration(rows)*100*time.Millisecond, store.MaxUnitTimeout)
}

// CatchUpBranch catches branch up to its manifest ref (see the package
// notes above) and returns what it did. A failure refuses whatever ran it:
// a transient one (review storage unavailable) comes back as it is, and
// counts no strike; any other counts a strike against the branch and comes
// back as a *CatchupError. Nothing is ever dropped: the branch stays owed
// until a catch-up succeeds or an operator skips the push.
//
// The caller holds the repo's write lock (repolock.Acquire, bare its Dir)
// and h, its handle on the repo, opened after the lock and not inside an
// Apply. repoDefault is the repo's default
// branch, repoQual its "ns/name" (stamped on the records it writes; ""
// leaves them as they are).
func CatchUpBranch(ctx context.Context, h *store.Handle, bare, branch, repoDefault, repoQual string) (*CatchUp, error) {
	cu, err := catchUp(ctx, h, bare, branch, repoDefault, repoQual)
	if err == nil {
		return cu, nil
	}
	if transientCatchup(ctx, err) {
		return nil, err
	}
	ce := &CatchupError{Repo: repoQual, Branch: branch, Err: err}
	nerr := store.Apply(ctx, h, func(w store.Writer) error {
		var nerr error
		ce.Strikes, nerr = w.NoteCatchupFailure(ctx, branch, err.Error())
		return nerr
	})
	if nerr != nil {
		log.WarnContext(ctx, "catch-up: count a failure", "repo", bare, "branch", branch, "err", nerr)
	}
	log.ErrorContext(ctx, "catch-up failed; the branch's pushes are refused until it records",
		"repo", bare, "branch", branch, "strikes", ce.Strikes, "err", err)
	return nil, ce
}

// errRecordedElsewhere ends a catch-up's unit of work when another catch-up
// recorded the branch first: the recorded manifest no longer holds the
// value this one read.
var errRecordedElsewhere = errors.New("another catch-up recorded the branch first")

// errRecordsMoved is a review record that changed between a catch-up's
// classification and its unit of work. Under the repo lock nothing should
// write it, so this is a bug, and counts as one.
var errRecordsMoved = errors.New("a review record changed while its push was being recorded")

// Test hooks. Only tests set them: production code never assigns
// afterCatchUpPins or insideCatchUpUnit, and never calls SetCatchUpFault
// (a forbidigo rule refuses it outside _test.go files). All are nil in a
// running server, where each check is one nil comparison.
//
// afterCatchUpPins runs between a catch-up's pins and its unit of work, to
// race another catch-up there; insideCatchUpUnit runs inside the unit,
// once the recorded manifest's compare has passed, to make the unit slow.
var (
	afterCatchUpPins  func(branch string)
	insideCatchUpUnit func()
)

// catchUpFault, when set, fails every catch-up that has something to
// record with what it returns (nil goes on); tests set it with
// SetCatchUpFault.
var catchUpFault func(branch string) error

// SetCatchUpFault makes every catch-up that has something to record fail
// with f's error (nil lets it go on), and returns what undoes it. For
// tests only: forbidigo refuses a call outside a _test.go file.
func SetCatchUpFault(f func(branch string) error) (restore func()) {
	prev := catchUpFault
	catchUpFault = f
	return func() { catchUpFault = prev }
}

// classifyParallelism caps the rows one catch-up classifies at once. Each
// runs one git process at a time, and a restack of a tall stack must not
// take every core of a server that serves other pushes.
const classifyParallelism = 4

// classifyRows is the patchsets mNew owes against the recorded mOld, in
// manifest order. The rows are independent (each reads git and its own
// review's record, and writes nothing), so they are classified side by
// side.
func classifyRows(ctx context.Context, h *store.Handle, bare string, mOld, mNew *manifest.Manifest, baseBranch string) ([]*plannedPatchset, error) {
	oracle := newGitTreeOracle(bare, nil)
	plans := make([]*plannedPatchset, len(mNew.Reviews))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(classifyParallelism)
	for i := range mNew.Reviews {
		g.Go(func() error {
			plan, err := classifyRow(gctx, h, bare, nil, mOld, mNew, i, baseBranch, oracle, true)
			if err != nil || plan == nil {
				return err
			}
			plan.num, _ = nextPatchsetNum(plan.stored)
			plan.clearNeedsRebase = needsRebaseCleared(gctx, bare, plan.stored, plan.newRow.TipSHA)
			plans[i] = plan
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(plans, func(p *plannedPatchset) bool { return p == nil }), nil
}

// pinsOf is the pin of each patchset in plans.
func pinsOf(plans []*plannedPatchset) []store.PatchsetPin {
	pins := make([]store.PatchsetPin, len(plans))
	for i, p := range plans {
		pins[i] = store.PatchsetPin{ReviewID: p.reviewID, Num: p.num, TipSHA: p.newRow.TipSHA}
	}
	return pins
}

func catchUp(ctx context.Context, h *store.Handle, bare, branch, repoDefault, repoQual string) (*CatchUp, error) {
	out := &CatchUp{Branch: branch}
	// 1. What git has, and what the records reflect.
	manifestRef, err := refs.ManifestRef(branch)
	if err != nil {
		return nil, err
	}
	blob, err := refTipIfAny(ctx, bare, manifestRef)
	if err != nil || blob == "" {
		return out, err
	}
	// ManifestRef validated a lane key above.
	tip, err := refTipIfAny(ctx, bare, refs.StackTipRef(branch))
	if err != nil || tip == "" {
		return out, err
	}
	out.Manifest = blob
	recorded, err := h.RecordedBranch(ctx, branch)
	if err != nil {
		return nil, fmt.Errorf("read the recorded manifest of %s: %w", branch, err)
	}
	if recorded.Manifest == blob {
		var m manifest.Manifest
		if recorded.Body != nil && json.Unmarshal(recorded.Body, &m) == nil {
			out.Base, out.BaseKnown = m.Base, true
		}
		return out, nil
	}
	if catchUpFault != nil {
		if err := catchUpFault(branch); err != nil {
			return nil, err
		}
	}

	// 2. Classify from the recorded manifest to the current one.
	body, err := catBlobEnv(ctx, bare, nil, blob)
	if err != nil {
		return nil, fmt.Errorf("read manifest %s: %w", blob, err)
	}
	mNew, err := parseManifest(body)
	if err != nil {
		return nil, fmt.Errorf("manifest %s: %w", blob, err)
	}
	var mOld manifest.Manifest
	if recorded.Body != nil {
		if err := json.Unmarshal(recorded.Body, &mOld); err != nil {
			return nil, fmt.Errorf("parse the recorded manifest %s: %w", recorded.Manifest, err)
		}
	}
	if repoDefault == "" {
		repoDefault = "main"
	}
	baseBranch := recordedStackBase(ctx, h, bare, branch, mNew, repoDefault)
	plans, err := classifyRows(ctx, h, bare, &mOld, mNew, baseBranch)
	if err != nil {
		return nil, err
	}
	// The pins, before the transaction (no git inside it). A pin whose
	// unit of work then fails points at a commit the repo has, under a
	// number no record holds yet: the next catch-up plans the same number
	// and rewrites it.
	if err := store.WritePatchsetPins(ctx, bare, pinsOf(plans)); err != nil {
		return nil, fmt.Errorf("patchset pins: %w", err)
	}
	if afterCatchUpPins != nil {
		afterCatchUpPins(branch)
	}

	// 3. Record it all in one unit of work.
	var (
		res     PushResult
		records []gitserver.ReviewRecord
	)
	unitCtx := store.WithUnitTimeout(ctx, catchUpUnitTimeout(len(plans)+len(mNew.Resolves)))
	err = store.Apply(unitCtx, h, func(w store.Writer) error {
		res = PushResult{StackChanged: manifestStackChanged(mOld.Reviews, mNew.Reviews), Fixes: slices.Clone(mNew.Fixes),
			Unfixed: droppedFixes(mOld.Fixes, mNew.Fixes)}
		records = nil
		if err := w.RecordManifest(ctx, branch, recorded.Manifest, blob, body); err != nil {
			if errors.Is(err, store.ErrContention) {
				return errRecordedElsewhere
			}
			return err
		}
		if insideCatchUpUnit != nil {
			insideCatchUpUnit()
		}
		pusher, pusherAgent := "", false
		switch p, err := w.NewestPush(ctx, branch, blob); {
		case err == nil:
			pusher, pusherAgent = p.PusherULID, p.PusherAgent
		case !errors.Is(err, store.ErrNotFound):
			return err
		}
		// No push row (a manifest the server wrote, or rows a restore lost):
		// the patchsets are the system user's and the resolves fail, as for
		// any push with no authenticated pusher.
		n, err := w.AllocatePushID(ctx)
		if err != nil {
			return fmt.Errorf("allocate push_id: %w", err)
		}
		res.PushID = n
		pushID := fmt.Sprintf("P%d", n)
		// The records are written in ascending review number (the lock
		// order of the reviews rows); what the client and the events see
		// is in manifest order.
		written := make(map[string]gitserver.ReviewRecord, len(plans))
		for _, plan := range inReviewOrder(plans) {
			rec, version, err := w.LoadReview(ctx, plan.reviewID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("load review %s: %w", plan.reviewID, err)
			}
			if version != plan.storedVersion {
				return fmt.Errorf("%w: %s", errRecordsMoved, plan.reviewID)
			}
			p := newPatchset(rec, plan, pushID, pusher)
			p.PushedByAgent = pusherAgent && p.PushedByULID == pusher
			if rec == nil {
				rec = autoCreatedReview(plan, branch, baseBranch, pusher, p)
			} else {
				rec.Patchsets = append(rec.Patchsets, p)
				if plan.clearNeedsRebase {
					clearNeedsRebase(rec)
				}
			}
			if repoQual != "" {
				rec.Repo = repoQual
			}
			v, err := w.SaveReview(ctx, rec, version)
			if err != nil {
				return fmt.Errorf("record patchset %s/%d: %w", plan.reviewID, p.Num, err)
			}
			written[plan.reviewID] = gitserver.ReviewRecord{Review: *rec, Version: v}
			if store.ResetsLGTMs(plan.kind) {
				if err := withdrawLGTMs(ctx, w, plan.reviewID); err != nil {
					return fmt.Errorf("lgtm reset %s: %w", plan.reviewID, err)
				}
			}
		}
		for _, plan := range plans {
			records = append(records, written[plan.reviewID])
			res.Patchsets = append(res.Patchsets, AllocatedPatchset{ReviewID: plan.reviewID, Num: plan.num, Kind: plan.kind})
			res.Stdout += patchsetLine(plan.reviewID, plan.num, plan.kind, pushID)
		}
		// A resolve that fails is reported on its own line and the
		// catch-up goes on, so the writes before it that wait to go out
		// with the next statement go out first: their failure fails the
		// unit, not a resolve.
		if len(mNew.Resolves) > 0 {
			if err := w.Flush(ctx); err != nil {
				return err
			}
		}
		// A push resolves threads of its own stack only: the reviews its
		// manifest lists. A thread elsewhere in the repo is reported as a
		// failed resolve, and left as it is.
		stack := make(map[string]bool, len(mNew.Reviews))
		for _, row := range mNew.Reviews {
			stack[row.ReviewID] = true
		}
		for _, cid := range mNew.Resolves {
			res.Stdout += resolveLine(ctx, cid, pusher, func() error {
				return threadOp(ctx, w, pusher, pusherAgent, "thread_resolved", cid, stack)
			})
		}
		return w.SetPushOutput(ctx, branch, blob, res.Stdout)
	})
	if errors.Is(err, errRecordedElsewhere) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	out.Recorded = true
	out.Result = res
	out.Records = records
	out.Base, out.BaseKnown = mNew.Base, true
	return out, nil
}

// inReviewOrder is plans sorted by review number, R2 before R10: the order
// a unit of work takes the reviews rows in (the lock order of the review
// data design's rule 4). plans itself keeps manifest order.
func inReviewOrder(plans []*plannedPatchset) []*plannedPatchset {
	out := slices.Clone(plans)
	slices.SortFunc(out, func(a, b *plannedPatchset) int {
		return cmp.Or(cmp.Compare(len(a.reviewID), len(b.reviewID)), cmp.Compare(a.reviewID, b.reviewID))
	})
	return out
}

// parseManifest parses and structurally validates a manifest blob's body.
func parseManifest(body []byte) (*manifest.Manifest, error) {
	var m manifest.Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// refTipIfAny is the object ref points at, "" when the ref does not exist.
func refTipIfAny(ctx context.Context, bare, ref string) (string, error) {
	tip, err := refs.ReadTip(ctx, bare, ref)
	if errors.Is(err, refs.ErrNoSuchRef) {
		return "", nil
	}
	return tip, err
}

// RecordPusher writes the push log row of a manifest push to a repo that
// catches up, before git commits anything: the push's id (the
// receive-pack's token, or the id a server push mints), the manifest blob it
// carries and who pushed it (agent: with an agent's token). A catch-up by
// anyone reads the pusher from it, and the push's post-receive reads its
// output back by the id. The caller holds the repo lock and h.
func RecordPusher(ctx context.Context, h *store.Handle, pushID, branch, blob, pusherULID string, agent bool) error {
	return store.Apply(ctx, h, func(w store.Writer) error {
		return w.RecordPush(ctx, store.Push{ID: pushID, Branch: branch, ManifestBlob: blob, PusherULID: pusherULID, PusherAgent: agent})
	})
}

// RecordServerManifest records a manifest the server wrote itself (rule 7
// of the design: server manifest writes record themselves): when branch's
// records were caught up to before, the manifest the server replaced, they
// are now caught up to after (the server already wrote the matching
// records), so the recorded manifest moves from before to after; "" for
// after when the server deleted the manifest. When they were not (a push
// not yet recorded), it stays: the next catch-up records the push and the
// server's change together, and finds the rows the server wrote already
// recorded (serverRecordedTip).
//
// It is best effort and never fails the write it follows: a recorded
// manifest left behind costs only a catch-up that writes nothing. A no-op
// with no handle. The caller holds the repo lock and h, not inside an
// Apply.
func RecordServerManifest(ctx context.Context, h *store.Handle, bare, branch, before, after string) {
	if h == nil {
		return
	}
	var body []byte
	if after != "" {
		var err error
		if body, err = catBlobEnv(ctx, bare, nil, after); err != nil {
			log.WarnContext(ctx, "record a server manifest write: read the manifest", "repo", bare, "branch", branch, "err", err)
			return
		}
	}
	err := store.Apply(ctx, h, func(w store.Writer) error {
		return w.RecordManifest(ctx, branch, before, after, body)
	})
	switch {
	case errors.Is(err, store.ErrContention):
		log.InfoContext(ctx, "server manifest write left unrecorded: the branch owes an earlier push; the next catch-up records both",
			"repo", bare, "branch", branch)
	case err != nil:
		log.WarnContext(ctx, "record a server manifest write", "repo", bare, "branch", branch, "err", err)
	}
}

// droppedFixes are the references had names that now does not: what a
// push took out of the stack's fixes (gs stack fixes remove), whose links
// the app drops.
func droppedFixes(had, now []string) manifest.Refs {
	var out manifest.Refs
	for _, ref := range had {
		if !slices.Contains(now, ref) && !slices.Contains(out, ref) {
			out = append(out, ref)
		}
	}
	return out
}
