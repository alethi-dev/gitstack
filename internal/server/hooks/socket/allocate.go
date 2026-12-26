package socket

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/redact"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// PushResult collects what the caller emits back to the client.
type PushResult struct {
	Stdout string
	Stderr string
	// PushID is the allocated push id (P<n>), 0 if no allocation happened.
	PushID int
	// Patchsets describes what was written, for SSE emit by the dispatcher.
	Patchsets []AllocatedPatchset
	// StackChanged is true when mNew.Reviews differs from mOld.Reviews in
	// either the set of review_ids or their ordering. Dispatcher fans this
	// out as a `review.stack_changed` event on the branch topic.
	StackChanged bool
	// Fixes are the issues the recorded manifest names, for the push's
	// ReviewsChanged event, and Unfixed the ones the manifest it replaced
	// named that it no longer does.
	Fixes, Unfixed manifest.Refs
	// unrecorded is set by a post-receive on a repo that catches up when
	// no catch-up recorded this push's own row: its manifest was replaced
	// before anyone recorded it.
	unrecorded bool
}

// AllocatedPatchset is one (review_id, num, kind) triple the hook produced.
type AllocatedPatchset struct {
	ReviewID string
	Num      int
	Kind     string
}

// A review push (a manifest update, usually paired with a branch update) is
// processed in two phases that match git's two receive-pack hooks:
//
//   - ValidateReviewPush runs in pre-receive, before git has migrated the
//     pushed objects out of quarantine or committed any ref. It reads the
//     pushed manifest through the quarantine environment and decides
//     accept or reject. It writes NOTHING: no pin, no patchset row, no
//     resolve, no push id. Anything that stops the push after pre-receive
//     returns 0 (a shutdown, a migrate failure, a ref lock) therefore
//     leaves no trace of it.
//   - post-receive, after git has committed the refs, catches the branch
//     up to its manifest (CatchUpBranch): every durable write the push
//     implies, and the gs-patchset / gs-resolved lines the client parses.
//
// Both halves used to run in pre-receive, and a receive-pack
// killed between the hook returning 0 and the ref transaction left pins at
// objects the server never received; receive-pack's connectivity check
// then refused every push to the repo.

// ValidateReviewPush is the pre-receive half: it checks the pushed manifest
// against the pushed refs and the store and returns an error naming the
// reason to reject. env carries receive-pack's quarantine variables so the
// new manifest blob and the pushed commits can be read before migration.
// repoDefault is the repo's default branch, the base of a stack that names
// no other. The review records are read through h, the pre-receive's
// handle on the repo's review data.
func ValidateReviewPush(ctx context.Context, h *store.Handle, bare string, b Batch, repoDefault string, env map[string]string) error {
	if b.Manifest.New == zeroSHA {
		// Manifest deletion (--clear-manifest path). Accept the deletion; the
		// description retire happens in the commit phase.
		if b.Branch != nil && !isDelete(b.Branch) {
			return errors.New("manifest deletion paired with a branch update")
		}
		return nil
	}
	mNew, err := readPushedManifest(ctx, bare, env, b.Manifest.New)
	if err != nil {
		return err
	}
	if env[PusherTokenEnv] != "" {
		if err := checkScopedManifest(ctx, h, mNew); err != nil {
			return err
		}
	}
	if err := checkManifestAgainstBranch(ctx, bare, b, mNew); err != nil {
		return err
	}
	if repoDefault == "" {
		repoDefault = "main"
	}
	base, err := validateStackBase(ctx, h, bare, b.BranchOf, mNew, repoDefault)
	if err != nil {
		return err
	}
	if env[PusherTokenEnv] != "" && base != repoDefault {
		return &tokenScopeError{msg: "this token's stacks land only into " + repoDefault + ", the default branch, not " + base}
	}
	if err := rejectTrunkCommits(ctx, bare, env, mNew, base, repoDefault); err != nil {
		return err
	}
	// Ancestry: each review's tip is reachable from branch_tip and from its
	// predecessor. Reads the pushed commits through the quarantine env.
	if err := validateAncestry(ctx, bare, env, mNew); err != nil {
		return err
	}
	if err := rejectMergeCommits(ctx, bare, env, mNew, base); err != nil {
		return err
	}
	// Content-level validation: every pushed row must reference an OPEN
	// review. The client pushes the manifest refspec with raw force
	// (internal/gs/push/push.go) -- --force-with-lease covers only
	// refs/heads/<branch> -- and receive-pack's old-oid CAS validates against
	// the connection's own advertisement, which any client passes. So after a
	// server-side abandon rewrites only the manifest (branch ref untouched),
	// an unsynced client re-pushing its pre-abandon stack passes the branch
	// lease and would silently reinstate the abandoned review's row while the store
	// still says abandoned -- an inconsistent projection with no error
	// anywhere. A missing meta record stays accepted: the first
	// push of a fresh carve legitimately precedes the meta (see the
	// auto-create path in the catch-up).
	if err := rejectNonOpenReviewRows(ctx, h, b.BranchOf, mNew); err != nil {
		return err
	}
	return rejectDroppedOpenRows(ctx, h, bare, env, b.Manifest.Old, b.BranchOf, mNew)
}

// rejectDroppedOpenRows fails the push when the manifest it replaces lists a
// review that is still open and the pushed manifest leaves it out. Every gs
// verb that takes a review out of the stack (abandon, fold, land) closes it
// on the server first, so an open review missing from a push means the
// client never held its row: a clone that checked the branch out without
// syncing and carved on top, or an old client. Accepting that push left the
// review open with no row, a stray the land plan and gs cleanup still
// counted. This is rejectNonOpenReviewRows's guard in the other direction:
// that one keeps a push from reinstating a closed review.
func rejectDroppedOpenRows(ctx context.Context, h *store.Handle, bare string, env map[string]string, oldBlob, stack string, mNew *manifest.Manifest) error {
	if oldBlob == "" || oldBlob == zeroSHA {
		return nil
	}
	body, err := catBlobEnv(ctx, bare, env, oldBlob)
	if err != nil {
		return fmt.Errorf("read replaced manifest blob: %w", err)
	}
	var mOld manifest.Manifest
	if err := json.Unmarshal(body, &mOld); err != nil {
		return fmt.Errorf("parse replaced manifest: %w", err)
	}
	kept := make(map[string]bool, len(mNew.Reviews))
	for _, row := range mNew.Reviews {
		kept[row.ReviewID] = true
	}
	var dropped []string
	for _, row := range mOld.Reviews {
		if kept[row.ReviewID] {
			continue
		}
		rec, _, err := h.LoadReview(ctx, row.ReviewID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("load review %s: %w", row.ReviewID, err)
		}
		if rec.Status == store.StatusOpen {
			dropped = append(dropped, row.ReviewID)
		}
	}
	if len(dropped) == 0 {
		return nil
	}
	return fmt.Errorf("the push leaves out open review(s) %s, which the server's stack for %s still lists (this checkout's stack does not have them); run 'gs sync' to add them below your reviews, then 'gs push'. If gs sync refuses to reset the branch, update gs to the latest release and run gs sync again", strings.Join(dropped, ", "), stack)
}

// readPushedManifest reads and structurally validates the manifest blob at
// blobSHA. env is the quarantine environment in pre-receive and nil (or
// quarantine-free) in post-receive, where the blob is already in the main
// object store.
func readPushedManifest(ctx context.Context, bare string, env map[string]string, blobSHA string) (*manifest.Manifest, error) {
	body, err := catBlobEnv(ctx, bare, env, blobSHA)
	if err != nil {
		return nil, fmt.Errorf("read new manifest blob: %w", err)
	}
	var m manifest.Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("parse new manifest: %w", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// checkManifestAgainstBranch confirms the pushed manifest describes the
// pushed branch: its branch_tip is the branch tip after this push (the
// pushed update, or the existing ref for a manifest-only reorder) and it
// names the branch it was pushed under. A lane's manifest names the plain
// branch (the manifest grammar has no lanes); the lane is in its ref.
func checkManifestAgainstBranch(ctx context.Context, bare string, b Batch, m *manifest.Manifest) error {
	var branchTip string
	if b.Branch != nil && !isDelete(b.Branch) {
		branchTip = b.Branch.New
	} else {
		branchTip, _ = readRefTip(ctx, bare, b.Stack().TipRef())
	}
	if m.BranchTip == "" || m.BranchTip != branchTip {
		return fmt.Errorf("manifest branch_tip %s != actual branch tip %s", m.BranchTip, branchTip)
	}
	if m.Branch != b.Stack().Branch {
		return fmt.Errorf("manifest branch %q != pushed branch %q", m.Branch, b.Stack().Branch)
	}
	return nil
}

// patchsetLine is the gs-patchset line a client parses for one patchset.
func patchsetLine(reviewID string, num int, kind, pushID string) string {
	return fmt.Sprintf("remote: gs-patchset %s %d %s %s\n", reviewID, num, kind, pushID)
}

// resolveLine resolves comment cid as pusher with resolve, unless the id or
// the pusher rules it out, and returns the line that reports the outcome to
// the client: gs-resolved, or gs-resolve-failed with the reason.
func resolveLine(ctx context.Context, cid, pusher string, resolve func() error) string {
	if !ulid.Valid(cid) {
		// cid is client-controlled and interpolated into the gs-* line
		// protocol; never echo it raw (an embedded newline would forge
		// remote: gs-* lines). redact.OneLine strips control characters.
		return fmt.Sprintf("remote: gs-resolve-failed invalid-id not a valid thread id: %s\n", redact.OneLine(cid, 40))
	}
	if !ulid.Valid(pusher) {
		return fmt.Sprintf("remote: gs-resolve-failed %s cannot attribute the resolve (no authenticated pusher)\n", cid)
	}
	if err := resolve(); err != nil {
		log.WarnContext(ctx, "emit thread_resolved", "comment_id", cid, "err", err)
		return fmt.Sprintf("remote: gs-resolve-failed %s %s\n", cid, redact.OneLine(err.Error(), 200))
	}
	return fmt.Sprintf("remote: gs-resolved %s\n", cid)
}

// plannedPatchset is one manifest row that owes a patchset, as
// classification found it: what git says about the row, and the record as
// it stood, all read before anything is written.
type plannedPatchset struct {
	// index is the row's position in the new manifest.
	index    int
	reviewID string
	newRow   rowInManifest
	oldRow   rowInManifest
	hadOld   bool
	kind     string
	// stored is the review's record when classified (nil when it has
	// none) and storedVersion its version.
	stored        *store.Review
	storedVersion string
	snap          sliceSnapshot
	// num is the patchset's number: set when the patchset is written
	// (git) or, for a catch-up, from stored before its pin is written.
	num int
	// clearNeedsRebase reports that stored is flagged needs_rebase and the
	// new tip sits on the base the failed rebase wanted. Only a catch-up
	// sets it at classification; git checks at record time, as before.
	clearNeedsRebase bool
}

// sliceSnapshot is what a patchset records about its slice from git.
type sliceSnapshot struct {
	tipTree  string
	baseTree string
	commits  []string
}

// classifyRow classifies row i of mNew against mOld: nil when the row owes
// no patchset (its tip and base are unchanged, or the server already
// recorded its tip), else the patchset it owes, with the git reads for it.
// A row mOld lacks is classified against its review's latest patchset when
// it has one; only a review with none gets an initial patchset.
// Records are read through rd and nothing is written. recordedNewRows
// extends the server-recorded check to rows mOld lacks, as a catch-up needs
// (a server write that died before recording its manifest leaves rows whose
// patchsets the server already wrote); a push recorded from git keeps the
// check to rows the old manifest had.
func classifyRow(ctx context.Context, rd store.Reader, bare string, env map[string]string,
	mOld, mNew *manifest.Manifest, i int, baseBranch string, oracle TreeOracle, recordedNewRows bool) (*plannedPatchset, error) {
	rNew := mNew.Reviews[i]
	newRow := rowInManifest{ReviewID: rNew.ReviewID, TipSHA: rNew.TipSHA, BaseSHA: baseSHAFor(mNew, i)}

	var oldRow rowInManifest
	var hadOld bool
	for j, r := range mOld.Reviews {
		if r.ReviewID == rNew.ReviewID {
			oldRow = rowInManifest{ReviewID: r.ReviewID, TipSHA: r.TipSHA, BaseSHA: baseSHAFor(mOld, j)}
			hadOld = true
			break
		}
	}

	if hadOld && oldRow.TipSHA == newRow.TipSHA && oldRow.BaseSHA == newRow.BaseSHA {
		return nil, nil // no patchset
	}
	stored, storedVersion, lerr := rd.LoadReview(ctx, rNew.ReviewID)
	if lerr != nil && !errors.Is(lerr, store.ErrNotFound) {
		return nil, fmt.Errorf("load review %s: %w", rNew.ReviewID, lerr)
	}
	if (hadOld || recordedNewRows) && serverRecordedTip(stored, newRow) {
		// The server moved this review itself (a server-side rebase that
		// stopped at a review above it), and the client is pushing the
		// tip the server already recorded: nothing new to record.
		return nil, nil
	}
	if !hadOld && stored != nil && len(stored.Patchsets) > 0 {
		// A row the old manifest lacks, on a review that already has
		// patchsets (the stack was cleared and pushed again, or a manifest
		// lost its row): the review's latest patchset is what its reviewers
		// saw, so the row is classified against it, and a changed tip
		// resets their LGTMs as any rewrite does. Only a review with no
		// patchset gets an initial one.
		if serverRecordedTip(stored, newRow) {
			return nil, nil
		}
		latest := stored.Patchsets[len(stored.Patchsets)-1]
		oldRow = rowInManifest{ReviewID: rNew.ReviewID, TipSHA: latest.TipSHA, BaseSHA: latest.BaseSHA}
		hadOld = true
	}

	kind := store.PatchsetKindInitial
	if hadOld {
		var err error
		kind, err = Classify(ctx, oldRow, newRow, oracle)
		if err != nil {
			return nil, err
		}
	}
	snap, err := snapshotSlice(ctx, bare, env, baseBranch, newRow)
	if err != nil {
		return nil, err
	}
	return &plannedPatchset{
		index: i, reviewID: rNew.ReviewID, newRow: newRow, oldRow: oldRow, hadOld: hadOld, kind: kind,
		stored: stored, storedVersion: storedVersion, snap: snap,
	}, nil
}

// needsRebaseCleared reports whether a push of tip fixes stored's
// needs_rebase flag: its tip sits on the base the failed rebase wanted (or
// the rebase named none).
func needsRebaseCleared(ctx context.Context, bare string, stored *store.Review, tip string) bool {
	return stored != nil && stored.NeedsRebase && (stored.RebaseOntoSHA == "" || mustIsAncestor(ctx, bare, stored.RebaseOntoSHA, tip))
}

func clearNeedsRebase(rec *store.Review) {
	rec.NeedsRebase = false
	rec.RebaseOntoSHA = ""
	rec.RebaseConflictFiles = nil
}

// autoCreatedReview is the record a push makes for a manifest row whose
// review has none, holding its first patchset p.
func autoCreatedReview(plan *plannedPatchset, branch, baseBranch, pusher string, p store.Patchset) *store.Review {
	return &store.Review{
		ReviewID:         plan.reviewID,
		BranchName:       branch,
		BaseBranch:       baseBranch,
		Status:           store.StatusOpen,
		PositionInStack:  plan.index + 1,
		AuthorULID:       fallbackULID(pusher),
		DefaultMergeKind: store.MergeKindSquash,
		CreatedAt:        time.Now().UTC().Format(time.RFC3339),
		Patchsets:        []store.Patchset{p},
	}
}

// tokenScopeError is a refusal of a push made with a scoped token
// (PusherTokenEnv) for what its manifest asks: pre-receive reports it under
// the gs-token-scope: tag gs reads, not as a plain push error.
type tokenScopeError struct{ msg string }

func (e *tokenScopeError) Error() string { return e.msg }

// checkScopedManifest refuses a scoped token's manifest that asks for more
// than its branches (docs/design/2026-12-24-scoped-tokens.md):
//
//   - resolves: a resolve acts on a review thread as the token's user,
//     which a token cannot do on the API either;
//   - a row whose review record names no branch (written before records
//     carried one): rejectNonOpenReviewRows lets such a row through on any
//     branch, so a token could give another stack's review a patchset.
func checkScopedManifest(ctx context.Context, h *store.Handle, m *manifest.Manifest) error {
	if len(m.Resolves) > 0 {
		return &tokenScopeError{msg: "this token cannot resolve review threads; resolve them with your own sign-in, then push again"}
	}
	for _, row := range m.Reviews {
		rec, _, err := h.LoadReview(ctx, row.ReviewID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("load review %s: %w", row.ReviewID, err)
		}
		if rec.BranchName == "" {
			return &tokenScopeError{msg: fmt.Sprintf("this token cannot push review %s: its record names no branch, so it cannot be held to the token's branches", row.ReviewID)}
		}
	}
	return nil
}

// rejectNonOpenReviewRows fails the push when any manifest row references a
// review whose stored state is not open (abandoned or landed), or an open
// review whose record belongs to another branch. Meta records live on
// regular server-side refs, never in push quarantine, so this reads the main
// store. Rows without a meta record pass when the repo handed their number
// out (rejectUnallocatedRow): ProcessReviewPush auto-creates those as open
// further down.
//
// The branch check: a review belongs to the branch its record names, and
// only that branch's manifest may list it. Before it, a manifest pushed on
// branch a could name an open review of branch b; the push gave b's review
// a patchset at a's commit, and b's approvals stood over code their
// approvers never saw. No gs verb moves a review between branches by a
// push: the server's own moves (a PR eject renaming gh-pr/<n>) rewrite the
// record's branch before they write the new branch's manifest. A record
// that names no branch (written before records carried one) is not
// checked.
func rejectNonOpenReviewRows(ctx context.Context, h *store.Handle, stack string, m *manifest.Manifest) error {
	next := 0
	for _, row := range m.Reviews {
		rec, _, err := h.LoadReview(ctx, row.ReviewID)
		if errors.Is(err, store.ErrNotFound) {
			if err := rejectUnallocatedRow(ctx, h, row.ReviewID, &next); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("load review %s: %w", row.ReviewID, err)
		}
		if rec.Status != store.StatusOpen {
			return fmt.Errorf("review %s is %s; run 'gs sync' to update your local stack, then retry the push",
				row.ReviewID, rec.Status)
		}
		if rec.BranchName != "" && rec.BranchName != stack {
			return fmt.Errorf("review %s belongs to branch %s, so a push to %s cannot list it; run 'gs sync' to update your local stack, then retry the push",
				row.ReviewID, rec.BranchName, stack)
		}
	}
	return nil
}

// rejectUnallocatedRow fails the push when reviewID, a manifest row with no
// record, names a review number the repo never handed out: past its review
// counter (h.NextReviewID), or not a number a review can have (a leading
// zero, past the 32-bit range a record's number is kept in). Before it, a
// manifest row naming R2147483647 auto-created that record, the next
// allocation overflowed, and every review create in the repo failed. next
// caches the counter across one manifest's rows (0: not read yet).
//
// A number the repo handed out with no record is the push that follows a
// carve, or a record a Postgres restore lost; after a restore, `gitstack-
// server reviews raise-counters` raises the counter past every number the
// repo's pins and manifests name, so those rows still pass and the push
// recreates their records.
func rejectUnallocatedRow(ctx context.Context, h *store.Handle, reviewID string, next *int) error {
	n, err := strconv.ParseInt(strings.TrimPrefix(reviewID, "R"), 10, 32)
	if err != nil || n <= 0 || n >= math.MaxInt32 || "R"+strconv.FormatInt(n, 10) != reviewID {
		return fmt.Errorf("review %s is not a review this server can have; a manifest lists only reviews 'gs review create' made. Run 'gs sync' to update your local stack, then retry the push", reviewID)
	}
	if *next == 0 {
		if *next, err = h.NextReviewID(ctx); err != nil {
			return fmt.Errorf("read the review counter: %w", err)
		}
	}
	if int(n) >= *next {
		return fmt.Errorf("review %s was never created on this server; a manifest lists only reviews 'gs review create' made. Run 'gs sync' to update your local stack, then retry the push", reviewID)
	}
	return nil
}

// pickStackBase decides which branch a pushed stack lands into. stored is
// the base its open reviews already carry ("" for a stack with none yet),
// manifestBase the pushed manifest's base field. The manifest names the base
// of a new stack; an existing stack keeps its stored base, and a manifest
// without a base (an old client drops the field when it rewrites the
// manifest) falls back to it instead of silently retargeting the stack to
// the default branch. A manifest naming a different base than the stored
// one is refused: the stack was most likely retargeted from another checkout
// (gs review rebase --stack --onto), and gs sync adopts that.
func pickStackBase(stored, manifestBase, repoDefault string) (string, error) {
	switch {
	case manifestBase == "" && stored != "":
		return stored, nil
	case manifestBase == "":
		return repoDefault, nil
	case stored != "" && manifestBase != stored:
		return "", fmt.Errorf("this stack lands into %s on the server but the push names %s; run gs sync (the stack may have been retargeted), then push again",
			stored, manifestBase)
	default:
		return manifestBase, nil
	}
}

// validateStackBase is pre-receive's base check: it returns the branch the
// stack in m lands into (pickStackBase) after checking it. A base being set
// or changed must pass store.CheckStackBase; a base the stack already carries
// passed that when it was set, so only its existence is re-checked
// (store.CheckStoredBase). A new stack (no open review on the branch yet)
// may not live on another stack's base (store.CheckStackHome).
func validateStackBase(ctx context.Context, h *store.Handle, bare, stack string, m *manifest.Manifest, repoDefault string) (string, error) {
	stored, err := store.StoredStackBase(ctx, h, bare, stack)
	if err != nil {
		return "", fmt.Errorf("read stack base: %w", err)
	}
	base, err := pickStackBase(stored, m.Base, repoDefault)
	if err != nil {
		return "", err
	}
	if stored == "" && len(m.Reviews) > 0 {
		if err := store.CheckStackHome(ctx, h, stack); err != nil {
			return "", err
		}
	}
	switch base {
	case repoDefault:
	case stored:
		err = store.CheckStoredBase(ctx, bare, base)
	default:
		err = store.CheckStackBase(ctx, h, bare, stack, base, reviewpolicy.ManagedChecker(ctx, bare, repoDefault))
	}
	if err != nil {
		return "", err
	}
	return base, nil
}

// recordedStackBase is post-receive's base: the refs are committed, so it
// never refuses. Pre-receive accepted the base; if a retarget changed the
// stored base in between (pickStackBase would now refuse), the stored base
// is the newer truth and wins.
func recordedStackBase(ctx context.Context, h *store.Handle, bare, stack string, m *manifest.Manifest, repoDefault string) string {
	stored, err := store.StoredStackBase(ctx, h, bare, stack)
	if err != nil {
		log.WarnContext(ctx, "post-receive: read stack base", "branch", stack, "err", err)
		stored = ""
	}
	if base, err := pickStackBase(stored, m.Base, repoDefault); err == nil {
		return base
	}
	return stored
}

// rejectTrunkCommits refuses a stack that lands into a branch other than
// the repo default when a review's range carries commits of the default
// branch that the base lacks: landing it would copy them into the base. It
// is what stops a client that ignores the stack's base (an older gs, or a
// restack onto the default branch) from smuggling the default branch into a
// release branch. The counts compare tip ^base with tip ^base ^default;
// each review's range includes the ones below it, so the first review that
// carries any is named. A git failure (no default branch yet) skips the
// check rather than refusing every push.
func rejectTrunkCommits(ctx context.Context, bare string, env map[string]string, m *manifest.Manifest, base, repoDefault string) error {
	if base == repoDefault {
		return nil
	}
	for _, row := range m.Reviews {
		all, err := revListCount(ctx, bare, env, row.TipSHA, "^refs/heads/"+base)
		if err != nil {
			log.WarnContext(ctx, "pre-receive: count commits against stack base", "branch", m.Branch, "err", err)
			return nil
		}
		own, err := revListCount(ctx, bare, env, row.TipSHA, "^refs/heads/"+base, "^refs/heads/"+repoDefault)
		if err != nil {
			log.WarnContext(ctx, "pre-receive: count commits against default branch", "branch", m.Branch, "err", err)
			return nil
		}
		if n := all - own; n > 0 {
			return fmt.Errorf("%s would carry %d commits from %s that are not on %s; upgrade gs and run gs sync",
				row.ReviewID, n, repoDefault, base)
		}
	}
	return nil
}

func revListCount(ctx context.Context, bare string, env map[string]string, args ...string) (int, error) {
	out, err := gitOutput(ctx, bare, env, append([]string{"rev-list", "--count"}, args...)...)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}

// serverRecordedTip reports whether row's tip is already the review's latest
// recorded patchset: the bottom row (whose base the manifest leaves empty)
// by tip alone, an upper row only on the same base, so a reslice that moved
// a boundary under an unchanged tip still records a patchset.
func serverRecordedTip(rev *store.Review, row rowInManifest) bool {
	if rev == nil || len(rev.Patchsets) == 0 {
		return false
	}
	latest := rev.Patchsets[len(rev.Patchsets)-1]
	return latest.TipSHA == row.TipSHA && (row.BaseSHA == "" || latest.BaseSHA == row.BaseSHA)
}

// mustIsAncestor is isAncestor with a git failure read as "no".
func mustIsAncestor(ctx context.Context, bare, ancestor, descendant string) bool {
	ok, err := isAncestor(ctx, bare, nil, ancestor, descendant)
	return err == nil && ok
}

func baseSHAFor(m *manifest.Manifest, idx int) string {
	if idx == 0 {
		// First review's base is the merge-base with the stack's base branch.
		// The manifest stores an empty sentinel; downstream diff helpers
		// resolve that sentinel against the review's BaseBranch.
		return ""
	}
	return m.Reviews[idx-1].TipSHA
}

// snapshotSlice reads what a patchset of newRow records about its slice:
// the tip's and base's trees and the slice's commits, measured from the
// stack's base branch for the bottom row.
func snapshotSlice(ctx context.Context, bare string, env map[string]string, baseBranch string, newRow rowInManifest) (sliceSnapshot, error) {
	tipTree, err := treeOf(ctx, bare, env, newRow.TipSHA)
	if err != nil {
		return sliceSnapshot{}, fmt.Errorf("tree(tip): %w", err)
	}
	baseTree := ""
	if newRow.BaseSHA != "" {
		baseTree, err = treeOf(ctx, bare, env, newRow.BaseSHA)
		if err != nil {
			return sliceSnapshot{}, fmt.Errorf("tree(base): %w", err)
		}
	}
	commitBase, err := patchsetCommitBase(ctx, bare, env, baseBranch, newRow.BaseSHA, newRow.TipSHA)
	if err != nil {
		return sliceSnapshot{}, err
	}
	commits, err := commitSHAsBetween(ctx, bare, env, commitBase, newRow.TipSHA)
	if err != nil {
		return sliceSnapshot{}, fmt.Errorf("rev-list slice: %w", err)
	}
	return sliceSnapshot{tipTree: tipTree, baseTree: baseTree, commits: commits}, nil
}

// newPatchset is plan's patchset on existing, the review's record (nil
// when it has none): numbered past its last patchset, attributed to
// pushingUser (the system user when there is no valid one).
func newPatchset(existing *store.Review, plan *plannedPatchset, pushID, pushingUser string) store.Patchset {
	num, predecessor := nextPatchsetNum(existing)
	pushedBy := pushingUser
	if !ulid.Valid(pushedBy) {
		pushedBy = refs.SystemULID
	}
	p := store.Patchset{
		Num:          num,
		Kind:         plan.kind,
		TipSHA:       plan.newRow.TipSHA,
		TipTreeSHA:   plan.snap.tipTree,
		BaseSHA:      plan.newRow.BaseSHA,
		BaseTreeSHA:  plan.snap.baseTree,
		CommitSHAs:   plan.snap.commits,
		Predecessor:  predecessor,
		BranchPushID: pushID,
		CreatedAt:    time.Now().UTC().Format(time.RFC3339),
		PushedByULID: pushedBy,
	}
	if plan.hadOld {
		p.OldTipSHA = plan.oldRow.TipSHA
	}
	return p
}

// nextPatchsetNum is the number the next patchset of rec takes, past every
// patchset it has (1 when rec is nil or has none), and that patchset's
// predecessor ("" for the first).
func nextPatchsetNum(rec *store.Review) (int, string) {
	num, predecessor := 1, ""
	if rec != nil {
		for _, p := range rec.Patchsets {
			if p.Num >= num {
				num = p.Num + 1
				predecessor = fmt.Sprintf("%s/%d", rec.ReviewID, p.Num)
			}
		}
	}
	return num, predecessor
}

// patchsetCommitBase is the commit a patchset's slice starts after: its
// recorded base, or for the bottom row, which records none, the merge base
// with the base branch (or main, when the base branch gives none). "" means
// there is none, and the slice is the tip's whole history.
func patchsetCommitBase(ctx context.Context, bare string, env map[string]string, baseBranch, baseSHA, tipSHA string) (string, error) {
	if baseSHA != "" || tipSHA == "" {
		return baseSHA, nil
	}
	if baseBranch == "" {
		baseBranch = "main"
	}
	base, err := mergeBaseWithBranch(ctx, bare, env, tipSHA, baseBranch)
	if err != nil || base != "" || baseBranch == "main" {
		return base, err
	}
	return mergeBaseWithBranch(ctx, bare, env, tipSHA, "main")
}

// mergeBaseWithBranch is the merge base of tipSHA and branch, "" when they
// share no history or the branch does not exist (a repo's first push).
func mergeBaseWithBranch(ctx context.Context, bare string, env map[string]string, tipSHA, branch string) (string, error) {
	ref := "refs/heads/" + branch
	out, err := gitOutput(ctx, bare, env, "merge-base", tipSHA, ref)
	if err == nil {
		return strings.TrimSpace(string(out)), nil
	}
	if exitCode(err) == 1 {
		return "", nil
	}
	// git answers a missing ref and an unreadable commit with the same exit
	// code, so ask for the ref on its own.
	if _, refErr := readRefTip(ctx, bare, ref); exitCode(refErr) == 1 {
		return "", nil
	}
	return "", err
}

// exitCode is the exit code git ended with, -1 when err is not one.
func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

func validateAncestry(ctx context.Context, bare string, env map[string]string, m *manifest.Manifest) error {
	// Walk reviews bottom-up. Each tip must be reachable from branch_tip; each
	// tip must descend from the previous tip.
	prev := ""
	for i, r := range m.Reviews {
		// reachable from branch_tip
		if r.TipSHA != m.BranchTip {
			ok, err := isAncestor(ctx, bare, env, r.TipSHA, m.BranchTip)
			if err != nil {
				return fmt.Errorf("ancestry %s: %w", r.ReviewID, err)
			}
			if !ok {
				return fmt.Errorf("review %s tip %s not reachable from branch_tip %s", r.ReviewID, r.TipSHA, m.BranchTip)
			}
		}
		if i > 0 {
			ok, err := isAncestor(ctx, bare, env, prev, r.TipSHA)
			if err != nil {
				return fmt.Errorf("ancestry %s->prev: %w", r.ReviewID, err)
			}
			if !ok {
				return fmt.Errorf("review %s tip %s not descendant of %s tip %s",
					r.ReviewID, r.TipSHA, m.Reviews[i-1].ReviewID, prev)
			}
		}
		prev = r.TipSHA
	}
	return nil
}

// rejectMergeCommits refuses a push whose manifest puts a merge commit in
// a review: the commits between the review below's tip (the stack's base
// branch, base, for the bottom review) and the review's tip. A review is
// judged by the diff from its base to its tip, but a land or restack
// replays its commits one by one, and git leaves a merge out and replays
// every commit it brought in. `git merge -s ours <tip> <x>` keeps the
// reviewed tip's tree (the diff shows nothing new, and the push even keeps
// the review's LGTMs as a rebase), and the land would then carry x in.
// The base branch's own merges (old history, a merge made on GitHub) are
// not the stack's and never count. env is the quarantine environment.
func rejectMergeCommits(ctx context.Context, bare string, env map[string]string, m *manifest.Manifest, base string) error {
	below := ""
	if tip, err := readRefTip(ctx, bare, "refs/heads/"+base); err == nil {
		below = tip
	}
	for _, row := range m.Reviews {
		args := []string{"rev-list", "--min-parents=2", "--max-count=1", row.TipSHA}
		if below != "" {
			args = append(args, "^"+below)
		}
		out, err := gitOutput(ctx, bare, env, append(args, "--")...)
		if err != nil {
			return fmt.Errorf("list merge commits in %s: %w", row.ReviewID, err)
		}
		if merge := strings.TrimSpace(string(out)); merge != "" {
			return fmt.Errorf("review %s contains merge commit %s; a review's commits must be a straight line, because a land replays them one at a time and would carry in commits the merge brought that the review's diff never showed. Rebuild the stack without merges (gs pick the merged commits onto a branch made from %s), then push again",
				row.ReviewID, merge[:min(12, len(merge))], base)
		}
		below = row.TipSHA
	}
	return nil
}

// AppendServerPatchset records ps, a patchset the server writes itself
// (a PR sync, a settings proposal, an abandon's absorbed slice), on
// reviewID and, when its kind resets LGTMs (store.ResetsLGTMs), withdraws
// the review's active LGTMs in the same unit of work, as recording a push
// does: an approval never outlives a content change, whoever wrote it.
func AppendServerPatchset(ctx context.Context, h *store.Handle, reviewID string, ps store.Patchset) error {
	return store.Apply(ctx, h, func(w store.Writer) error {
		if err := store.AppendPatchsetIn(ctx, w, reviewID, ps); err != nil {
			return err
		}
		if !store.ResetsLGTMs(ps.Kind) {
			return nil
		}
		return withdrawLGTMs(ctx, w, reviewID)
	})
}

// withdrawLGTMs folds reviewID's LGTMs through w, inside a unit of work,
// and withdraws the active ones as the system actor.
func withdrawLGTMs(ctx context.Context, w store.Writer, reviewID string) error {
	state, err := projection.LGTMState(ctx, w, reviewID)
	if err != nil {
		return err
	}
	var active []string
	for _, l := range state {
		if l.Status == "active" {
			active = append(active, l.Reviewer)
		}
	}
	if len(active) == 0 {
		return nil
	}
	if err := store.CheckOpAuthor(reviewID, refs.SystemULID); err != nil {
		return err
	}
	at := time.Now().UTC()
	now := at.Format(time.RFC3339)
	var ops []json.RawMessage
	for _, reviewer := range active {
		opID, err := ulid.New()
		if err != nil {
			return err
		}
		body, _ := json.Marshal(map[string]any{
			"op":          "lgtm_withdrawn",
			"op_id":       opID,
			"author":      refs.SystemULID,
			"created_at":  now,
			"client_kind": "system",
			"tool_name":   "lgtm_sticky_reset",
			"reviewer":    reviewer,
		})
		ops = append(ops, body)
	}
	return w.AppendOps(ctx, store.OpBundle{
		ReviewID:   reviewID,
		AuthorULID: refs.SystemULID,
		Ops:        ops,
		At:         at,
		Message:    fmt.Sprintf("lgtm_sticky_reset: %d LGTMs withdrawn", len(active)),
	})
}

// threadOp is emitThreadOp inside a unit of work, reading and writing
// through w. An agent's push (agent) writes it as client_kind "agent", as
// ops.ApplyServerOverrides stamps an agent token's ops. The comment must be
// on one of reviews, the reviews of the pushed stack: a push acts on its
// own stack's threads, never on another review of the repo.
func threadOp(ctx context.Context, w store.Writer, pusherULID string, agent bool, opKind, commentID string, reviews map[string]bool) error {
	reviewID, err := w.CommentReview(ctx, commentID)
	if err == nil {
		_, err = projection.LookupCommentByID(ctx, w, reviewID, commentID)
	}
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, projection.ErrCommentNotFound) {
		return fmt.Errorf("comment %q not found on any review", commentID)
	}
	if err != nil {
		return err
	}
	if !reviews[reviewID] {
		return fmt.Errorf("comment %q is not on a review in this stack; resolve it from its own review", commentID)
	}
	if err := store.CheckOpAuthor(reviewID, pusherULID); err != nil {
		return err
	}
	at := time.Now().UTC()
	opID, err := ulid.New()
	if err != nil {
		return err
	}
	fields := map[string]any{
		"op":         opKind,
		"op_id":      opID,
		"author":     pusherULID,
		"created_at": at.Format(time.RFC3339),
		"thread_id":  commentID,
	}
	if agent {
		fields["client_kind"] = "agent"
	}
	body, _ := json.Marshal(fields)
	return w.AppendOps(ctx, store.OpBundle{
		ReviewID:   reviewID,
		AuthorULID: pusherULID,
		Ops:        []json.RawMessage{body},
		At:         at,
		Message:    opKind + " via push",
	})
}

// manifestStackChanged reports whether oldRows differs from newRows in
// either the set of review_ids or the order they appear.
func manifestStackChanged(oldRows, newRows []manifest.ManifestRow) bool {
	if len(oldRows) != len(newRows) {
		return true
	}
	for i := range oldRows {
		if oldRows[i].ReviewID != newRows[i].ReviewID {
			return true
		}
	}
	return false
}

func fallbackULID(s string) string {
	if ulid.Valid(s) {
		return s
	}
	return refs.SystemULID
}

// --- git plumbing wrappers --------------------------------------------------

type gitTreeOracle struct {
	bare string
	env  map[string]string
}

func newGitTreeOracle(bare string, env map[string]string) *gitTreeOracle {
	return &gitTreeOracle{bare: bare, env: env}
}

// SliceDiff returns the base..tip patch normalized by normalizeSliceDiff so
// the bytes are stable under clean rebases (raw diff output
// embeds base-tree blob SHAs and absolute hunk offsets, which shift when a
// lower review edits the same file above this slice's hunks).
func (o *gitTreeOracle) SliceDiff(ctx context.Context, baseSHA, tipSHA string) ([]byte, error) {
	if baseSHA == "" {
		// Diff against the empty tree.
		baseSHA = emptyTreeSHA
	}
	cmd := gitCmd(ctx, o.bare, o.env, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--no-color", baseSHA, tipSHA)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git diff %s %s: %w\n%s", baseSHA, tipSHA, err, stderr.String())
	}
	return normalizeSliceDiff(stdout.Bytes()), nil
}

func (o *gitTreeOracle) IsAncestor(ctx context.Context, ancestorSHA, descendantSHA string) (bool, error) {
	if ancestorSHA == "" || ancestorSHA == descendantSHA {
		return true, nil
	}
	cmd := gitCmd(ctx, o.bare, o.env, "merge-base", "--is-ancestor", ancestorSHA, descendantSHA)
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("merge-base --is-ancestor: %w", err)
}

// ReplayedTreeMatches implements TreeOracle by replaying the old slice's
// patch (oldBase..oldTip) onto newBase in a temporary index and comparing the
// resulting tree to newTip's tree. The same-base case needs no replay: with
// an identical base, equal slice content is exactly equal tip trees.
//
// This runs inside post-receive, after git has migrated the pushed objects
// into the main store, so o.env carries no quarantine and `apply --cached`
// and `write-tree` write their loose objects into the main object dir. The
// replayed trees are unreachable scratch that the next gc collects.
func (o *gitTreeOracle) ReplayedTreeMatches(ctx context.Context, oldBaseSHA, oldTipSHA, newBaseSHA, newTipSHA string) (bool, error) {
	if oldBaseSHA == "" {
		oldBaseSHA = emptyTreeSHA
	}
	if newBaseSHA == "" {
		newBaseSHA = emptyTreeSHA
	}
	newTipTree, err := treeOf(ctx, o.bare, o.env, newTipSHA)
	if err != nil {
		return false, err
	}
	if oldBaseSHA == newBaseSHA {
		oldTipTree, err := treeOf(ctx, o.bare, o.env, oldTipSHA)
		if err != nil {
			return false, err
		}
		return oldTipTree == newTipTree, nil
	}

	patch, err := gitOutput(ctx, o.bare, o.env, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--full-index", "--binary", oldBaseSHA, oldTipSHA)
	if err != nil {
		return false, err
	}

	idx, err := os.CreateTemp("", "gitstack-replay-index-*")
	if err != nil {
		return false, err
	}
	idxPath := idx.Name()
	_ = idx.Close()
	defer func() { _ = os.Remove(idxPath) }()
	// A conflicting `git apply` spills conflict-marker files into the process
	// cwd even with --cached (git-apply's spill is cwd-relative and ignores
	// GIT_WORK_TREE). Run the replay commands from a scratch dir so nothing
	// can leak into the server's cwd; --git-dir must be absolute for that.
	scratch, err := os.MkdirTemp("", "gitstack-replay-scratch-*")
	if err != nil {
		return false, err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	absBare, err := filepath.Abs(o.bare)
	if err != nil {
		return false, err
	}

	extra := make([]string, 0, len(o.env)+1)
	for k, v := range o.env {
		extra = append(extra, k+"="+v)
	}
	extra = append(extra, "GIT_INDEX_FILE="+idxPath)
	replayCmd := func(stdin []byte, args ...string) (string, string, error) {
		cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: absBare, Dir: scratch, Env: extra}, args...)
		if stdin != nil {
			cmd.Stdin = bytes.NewReader(stdin)
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	}

	if _, stderr, err := replayCmd(nil, "read-tree", newBaseSHA); err != nil {
		return false, fmt.Errorf("read-tree %s: %w\n%s", newBaseSHA, err, stderr)
	}
	if len(bytes.TrimSpace(patch)) > 0 {
		// Plain apply, no --3way: the question is "does the old patch apply
		// onto the new base and reproduce the new tip exactly". A conflict
		// means the replay cannot confirm content identity, not that a merge
		// should be attempted; it falls toward force_push.
		if _, _, err := replayCmd(patch, "apply", "--cached"); err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				return false, nil
			}
			return false, fmt.Errorf("apply --cached: %w", err)
		}
	}
	replayed, stderr, err := replayCmd(nil, "write-tree")
	if err != nil {
		return false, fmt.Errorf("write-tree: %w\n%s", err, stderr)
	}
	return strings.TrimSpace(replayed) == newTipTree, nil
}

const emptyTreeSHA = "4b825dc642cb6eb9a060e54bf8d69288fbee4904" // git's well-known empty tree

func gitCmd(ctx context.Context, bare string, env map[string]string, args ...string) *exec.Cmd {
	extra := make([]string, 0, len(env))
	for k, v := range env {
		extra = append(extra, k+"="+v)
	}
	return gitcmd.Command(ctx, gitcmd.Options{GitDir: bare, Env: extra}, args...)
}

func catBlobEnv(ctx context.Context, bare string, env map[string]string, sha string) ([]byte, error) {
	cmd := gitCmd(ctx, bare, env, "cat-file", "-p", sha)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("cat-file %s: %w\n%s", sha, err, stderr.String())
	}
	return stdout.Bytes(), nil
}

func readRefTip(ctx context.Context, bare, ref string) (string, error) {
	cmd := gitCmd(ctx, bare, nil, "rev-parse", "--verify", "--quiet", ref)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return strings.TrimSpace(stdout.String()), nil
}

func treeOf(ctx context.Context, bare string, env map[string]string, sha string) (string, error) {
	cmd := gitCmd(ctx, bare, env, "rev-parse", sha+"^{tree}")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("rev-parse %s^{tree}: %w\n%s", sha, err, stderr.String())
	}
	return strings.TrimSpace(stdout.String()), nil
}

func commitSHAsBetween(ctx context.Context, bare string, env map[string]string, baseSHA, tipSHA string) ([]string, error) {
	if tipSHA == "" {
		return nil, nil
	}
	args := []string{"rev-list", "--reverse"}
	args = append(args, tipSHA)
	if baseSHA != "" {
		args = append(args, "^"+baseSHA)
	}
	cmd := gitCmd(ctx, bare, env, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("rev-list %s..%s: %w\n%s", baseSHA, tipSHA, err, stderr.String())
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		if line == "" {
			continue
		}
		out = append(out, line)
	}
	if len(out) == 0 {
		out = []string{tipSHA}
	}
	return out, nil
}

func gitOutput(ctx context.Context, bare string, env map[string]string, args ...string) ([]byte, error) {
	cmd := gitCmd(ctx, bare, env, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return stdout.Bytes(), nil
}

func isAncestor(ctx context.Context, bare string, env map[string]string, ancestorSHA, descendantSHA string) (bool, error) {
	cmd := gitCmd(ctx, bare, env, "merge-base", "--is-ancestor", ancestorSHA, descendantSHA)
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("merge-base --is-ancestor: %w", err)
}
