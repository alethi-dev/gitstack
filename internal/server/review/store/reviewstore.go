// Package store owns Review and Patchset records and the rest of the review
// data: op logs, stack descriptions, counters, land journals and CI
// requests. The records are Postgres rows, read and written through a
// Handle (backend.go).
//
// The record functions here (SaveReview, Mutate, AppendPatchset,
// DeleteReview, ListReviews and the stack readers) take the operation's
// handle, or a Reader; a bare path beside the handle is for what stays in
// git (patchset pins, manifests, branches).
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"time"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// Status enumerates Review.Status values.
const (
	StatusOpen      = "open"
	StatusLanded    = "landed"
	StatusAbandoned = "abandoned"
)

// MergeKind enumerates Review.DefaultMergeKind / LandedMergeKind values.
// MergeKindMerge is retired (see mergekind.go): it is only read, on reviews
// that landed with a merge commit before history went linear.
const (
	MergeKindSquash = "squash"
	MergeKindMerge  = "merge"
	MergeKindRebase = "rebase"
)

// Patchset kinds (design §2).
const (
	PatchsetKindInitial     = "initial"
	PatchsetKindFastForward = "fast_forward"
	PatchsetKindForcePush   = "force_push"
	PatchsetKindRebase      = "rebase"
)

// Review is the persistent row described in design §4. Field names track the
// JSON wire format.
//
// LandedByULID and LandID are recorded at land time. LandedByULID is the
// user who landed the review. An automerge land records the review's author;
// reviews automerge landed before that record refs.AutomergeULID.
// LandID is the land journal's ULID, shared by every review landed in the
// same operation (a single land, land_stack, or a partial land through a
// target). Both are empty on reviews landed before they were recorded and
// on PR-synced reviews merged on GitHub.
type Review struct {
	ReviewID        string `json:"review_id"`
	Repo            string `json:"repo"`
	BranchName      string `json:"branch_name"`
	BaseBranch      string `json:"base_branch"`
	PositionInStack int    `json:"position_in_stack"`
	AuthorULID      string `json:"author_ulid"`
	Title           string `json:"title"`
	Status          string `json:"status"`
	CreatedAt       string `json:"created_at"`
	LandedAt        string `json:"landed_at,omitempty"`
	LandedMergeKind string `json:"landed_merge_kind,omitempty"`
	LandedCommitSHA string `json:"landed_commit_sha,omitempty"`
	// LandedBaseSHA is the base branch tip the land put this review's
	// commits on: the commit before its first landed commit. A rebase
	// land lands several commits and LandedCommitSHA names only the top
	// one, so reverting it needs both. Empty on reviews landed before it
	// was recorded (landing.RebaseBase derives it for a rebase land).
	LandedBaseSHA       string     `json:"landed_base_sha,omitempty"`
	LandedByULID        string     `json:"landed_by_ulid,omitempty"` // user ULID; refs.AutomergeULID on older automerge lands
	LandID              string     `json:"land_id,omitempty"`        // shared by every review landed in one land operation
	UppersAtLand        []string   `json:"uppers_at_land,omitempty"` // open reviews stacked above this one when it landed
	AbandonedAt         string     `json:"abandoned_at,omitempty"`
	AbandonedReason     string     `json:"abandoned_reason,omitempty"`
	DefaultMergeKind    string     `json:"default_merge_kind"`
	ReviewerULIDs       []string   `json:"reviewer_ulids,omitempty"`
	EditedAt            string     `json:"edited_at,omitempty"` // last title, merge kind or reviewer edit (MarkEdited); only ActivityAt reads it
	NeedsRebase         bool       `json:"needs_rebase,omitempty"`
	RebaseConflictFiles []string   `json:"rebase_conflict_files,omitempty"`
	RebaseOntoSHA       string     `json:"rebase_onto_sha,omitempty"`
	Origin              string     `json:"origin,omitempty"`     // "" native, "github-pr" PR-synced
	OriginRef           string     `json:"origin_ref,omitempty"` // e.g. "12" (the PR number)
	Patchsets           []Patchset `json:"patchsets"`

	// OriginAuthor is the GitHub login of the PR author of a review
	// mirrored from a GitHub PR (kept after eject); AuthorULID is the
	// server's bot.
	OriginAuthor string `json:"origin_author,omitempty"`
	// OriginAuthorID is that PR author's GitHub user id (kept after
	// eject), 0 when none was recorded. Unlike the login it survives a
	// GitHub rename.
	OriginAuthorID int64 `json:"origin_author_id,omitempty"`
	// GitHubReviewerULIDs are the ReviewerULIDs entries a PR-synced review
	// took from the PR's requested reviewers on GitHub. The PR sync may
	// remove only these; every other entry was added in GitStack.
	GitHubReviewerULIDs []string `json:"github_reviewer_ulids,omitempty"`
	// ReviewerGroups are the groups requested to review it, by group key
	// (GroupKeyOwners, or PolicyGroupKey of a named group() in the
	// repo's policy.star). An LGTM from any one member who can approve
	// meets a group's request. Like ReviewerULIDs, it is the stack's list
	// with this review's overrides applied (reviewers.go).
	ReviewerGroups []string `json:"reviewer_groups,omitempty"`
	// ReviewerOverrides are this review's departures from its stack's
	// reviewer list, by reviewer key (a user's ULID or a group key):
	// OverrideAdd for a reviewer requested on this review only,
	// OverrideRemove for one the stack's list names that this review
	// leaves out.
	ReviewerOverrides map[string]string `json:"reviewer_overrides,omitempty"`
	// ReviewerRequestedAt is when each requested reviewer key was asked to
	// review this review (RFC 3339, UTC); keys requested before it was
	// kept have none.
	ReviewerRequestedAt map[string]string `json:"reviewer_requested_at,omitempty"`
	// LandedChecks are the required checks the land gate held the review's
	// land to when the base had a policy.star: the union of check(...) over
	// the landing reviews, the same on each of them. Nil for a land under
	// policy.toml's [checks] (whose list is the policy's) and for one that
	// required none. The auto-revert watcher judges the land by them.
	LandedChecks []string `json:"landed_checks,omitempty"`
}

// Patchset is the per-(review,push) snapshot row from design §4.
type Patchset struct {
	Num          int      `json:"num"`
	Kind         string   `json:"kind"`
	TipSHA       string   `json:"tip_sha"`
	TipTreeSHA   string   `json:"tip_tree_sha"`
	BaseSHA      string   `json:"base_sha"`
	BaseTreeSHA  string   `json:"base_tree_sha"`
	CommitSHAs   []string `json:"commit_shas"`
	OldTipSHA    string   `json:"old_tip_sha,omitempty"`
	Predecessor  string   `json:"predecessor,omitempty"` // shorthand "R<n>/<num>"
	BranchPushID string   `json:"branch_push_id"`
	CreatedAt    string   `json:"created_at"`
	PushedByULID string   `json:"pushed_by_ulid"`
	// PushedByGitHubID is the GitHub user id of whoever pushed a patchset
	// synced from a pull request, when GitStack could tell (the webhook
	// that reported the push named it); 0 otherwise, and on every native
	// patchset. PushedByULID is then their GitStack account, or the
	// server's when they have none.
	PushedByGitHubID int64 `json:"pushed_by_github_id,omitempty"`
	// PushedByAgent is set when PushedByULID pushed the patchset with an
	// agent's token (gs login --agent).
	PushedByAgent bool `json:"pushed_by_agent,omitempty"`
	// RewriteID is the history rewrite that changed this patchset's own
	// diff (Rewrite.ID): what it shows now is not what was reviewed. ""
	// for every other patchset. Only a rewrite sets it; a save ignores it.
	RewriteID string `json:"rewrite_id,omitempty"`
}

// ErrNotFound is returned by LoadReview when the meta ref is absent or the
// review id is malformed (no stored review can have that id).
var ErrNotFound = errors.New("reviewstore: not found")

// shaRe is the only shape a stored object id may take: a full lowercase
// SHA-1 (40 hex) or SHA-256 (64 hex) object name. Abbreviated ids, mixed
// case, and anything option-shaped are rejected.
var shaRe = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// ValidSHA reports whether s is a full lowercase hex object id (40 or 64
// digits). It is the rule every SHA field in a Review record must satisfy
// before the record is persisted or handed to a caller.
func ValidSHA(s string) bool {
	return shaRe.MatchString(s)
}

// validateReview checks every object-id field of r against ValidSHA so that
// no caller downstream of the store can receive a value that is not a
// commit or tree id. The check runs on both load and save: a record that
// arrived on disk through some path other than SaveReview (a meta ref
// copied in from another repository, say) is rejected the moment it is
// read, before its SHAs can reach a git subcommand as positional arguments.
//
// Patchset.BaseSHA may be empty (the bottom-of-stack sentinel), as may the
// tree ids, OldTipSHA, and the review-level LandedCommitSHA,
// LandedBaseSHA and RebaseOntoSHA. TipSHA and every CommitSHAs entry are required.
func validateReview(r *Review) error {
	bad := func(field, val string) error {
		return fmt.Errorf("reviewstore: review %s: %s %q is not a full hex object id", r.ReviewID, field, val)
	}
	optional := func(field, val string) error {
		if val != "" && !ValidSHA(val) {
			return bad(field, val)
		}
		return nil
	}
	if err := optional("landed_commit_sha", r.LandedCommitSHA); err != nil {
		return err
	}
	if err := optional("landed_base_sha", r.LandedBaseSHA); err != nil {
		return err
	}
	if err := optional("rebase_onto_sha", r.RebaseOntoSHA); err != nil {
		return err
	}
	for _, ps := range r.Patchsets {
		prefix := fmt.Sprintf("patchset %d ", ps.Num)
		if !ValidSHA(ps.TipSHA) {
			return bad(prefix+"tip_sha", ps.TipSHA)
		}
		for _, f := range []struct{ name, val string }{
			{"tip_tree_sha", ps.TipTreeSHA},
			{"base_sha", ps.BaseSHA},
			{"base_tree_sha", ps.BaseTreeSHA},
			{"old_tip_sha", ps.OldTipSHA},
		} {
			if err := optional(prefix+f.name, f.val); err != nil {
				return err
			}
		}
		for i, sha := range ps.CommitSHAs {
			if !ValidSHA(sha) {
				return bad(fmt.Sprintf("%scommit_shas[%d]", prefix, i), sha)
			}
		}
	}
	return nil
}

// ErrInvalidRecord marks a stored record that cannot be loaded: its body
// does not decode or fails validation. The error's text is the underlying
// failure's.
var ErrInvalidRecord = errors.New("reviewstore: invalid record")

// InvalidRecord wraps err, a failure to load a stored record, so it
// matches ErrInvalidRecord while keeping err's text.
func InvalidRecord(err error) error {
	return invalidRecordError{err}
}

type invalidRecordError struct{ err error }

func (e invalidRecordError) Error() string   { return e.err.Error() }
func (e invalidRecordError) Unwrap() []error { return []error{ErrInvalidRecord, e.err} }

// ErrContention is returned when CAS retries are exhausted.
var ErrContention = errors.New("reviewstore: ref contention")

const maxRetries = 5

// SaveReview writes r through h as a unit of work of its own, comparing
// the stored version with oldVersion ("" to create). ErrContention when the
// record moved; it returns the new version.
func SaveReview(ctx context.Context, h *Handle, r *Review, oldVersion string) (string, error) {
	var version string
	err := Apply(ctx, h, func(w Writer) error {
		var err error
		version, err = w.SaveReview(ctx, r, oldVersion)
		return err
	})
	return version, err
}

// CheckReview validates r as every save must, whichever implementation
// stores it: a review id, a known status, and full object ids in every SHA
// field.
func CheckReview(r *Review) error {
	if r == nil {
		return errors.New("reviewstore: nil review")
	}
	if !reviewid.Valid(r.ReviewID) {
		return fmt.Errorf("reviewstore: invalid review_id %q", r.ReviewID)
	}
	if r.Status != StatusOpen && r.Status != StatusLanded && r.Status != StatusAbandoned {
		return fmt.Errorf("reviewstore: invalid status %q", r.Status)
	}
	if err := checkRecordText(r); err != nil {
		return err
	}
	return validateReview(r)
}

// checkRecordText refuses a record whose people-written text Postgres
// cannot store (ops.ErrInvalidText): the title, the abandon reason and the
// reviewer entries.
func checkRecordText(r *Review) error {
	if err := ops.CheckString("title", r.Title); err != nil {
		return err
	}
	if err := ops.CheckString("abandon reason", r.AbandonedReason); err != nil {
		return err
	}
	for _, rv := range r.ReviewerULIDs {
		if err := ops.CheckString("reviewer", rv); err != nil {
			return err
		}
	}
	for _, g := range r.ReviewerGroups {
		if !ValidGroupKey(g) {
			return fmt.Errorf("reviewstore: invalid reviewer group %q", g)
		}
	}
	for k, op := range r.ReviewerOverrides {
		if !ValidReviewerKey(k) || (op != OverrideAdd && op != OverrideRemove) {
			return fmt.Errorf("reviewstore: invalid reviewer override %q: %q", k, op)
		}
	}
	for k := range r.ReviewerRequestedAt {
		if err := ops.CheckString("reviewer", k); err != nil {
			return err
		}
	}
	return nil
}

// Mutate is the load/edit/CAS-save loop, through h as a unit of work of its
// own. mutate is called with the current Review; modifications are
// persisted on return. If the CAS races, mutate is re-invoked with a fresh
// load (up to maxRetries times).
func Mutate(ctx context.Context, h *Handle, reviewID string, mutate func(*Review) error) error {
	_, _, err := MutateRecord(ctx, h, reviewID, mutate)
	return err
}

// MutateRecord is Mutate that also returns the record as saved and the
// version it was saved at.
func MutateRecord(ctx context.Context, h *Handle, reviewID string, mutate func(*Review) error) (*Review, string, error) {
	var (
		rec     *Review
		version string
	)
	err := Apply(ctx, h, func(w Writer) error {
		var err error
		rec, version, err = mutateRecord(ctx, w, reviewID, mutate)
		return err
	})
	if err != nil {
		return nil, "", err
	}
	return rec, version, nil
}

// MutateIn is MutateRecord inside a unit of work that writes more than
// the one record: the load/edit/CAS-save loop on w.
func MutateIn(ctx context.Context, w Writer, reviewID string, mutate func(*Review) error) (*Review, string, error) {
	return mutateRecord(ctx, w, reviewID, mutate)
}

// mutateRecord is the load/edit/CAS-save loop on w.
func mutateRecord(ctx context.Context, w Writer, reviewID string, mutate func(*Review) error) (*Review, string, error) {
	backoff := 2 * time.Millisecond
	for attempt := 0; attempt < maxRetries; attempt++ {
		r, oldVersion, err := w.LoadReview(ctx, reviewID)
		if err != nil {
			return nil, "", err
		}
		was := r.Status
		if err := mutate(r); err != nil {
			return nil, "", err
		}
		version, err := w.SaveReview(ctx, r, oldVersion)
		if err != nil {
			if errors.Is(err, ErrContention) {
				time.Sleep(backoff)
				backoff *= 2
				continue
			}
			return nil, "", err
		}
		// Every verb that takes a review out of a stack (abandon, fold,
		// a closed PR, a dropped lane) closes its record here, so this is
		// the one place the ready line learns its review left.
		if was == StatusOpen && r.Status != StatusOpen {
			if err := readyLineLeaves(ctx, w, r); err != nil {
				return nil, "", err
			}
		}
		return r, version, nil
	}
	return nil, "", ErrContention
}

// AppendPatchset appends p to reviewID's Patchsets list in its own unit of
// work (Apply + AppendPatchsetIn). It only records p and never withdraws
// LGTMs: a patchset the server writes for new content goes through
// socket.AppendServerPatchset (internal/server/hooks/socket), which does.
func AppendPatchset(ctx context.Context, h *Handle, reviewID string, p Patchset) error {
	return Apply(ctx, h, func(w Writer) error {
		return AppendPatchsetIn(ctx, w, reviewID, p)
	})
}

// AppendPatchsetIn is AppendPatchset inside a unit of work. Like it, it
// leaves LGTMs alone; socket.AppendServerPatchset is the one that
// withdraws them.
func AppendPatchsetIn(ctx context.Context, w Writer, reviewID string, p Patchset) error {
	_, _, err := mutateRecord(ctx, w, reviewID, func(r *Review) error {
		for _, existing := range r.Patchsets {
			if existing.Num == p.Num {
				return fmt.Errorf("reviewstore: patchset %d already exists on %s", p.Num, reviewID)
			}
		}
		r.Patchsets = append(r.Patchsets, p)
		sort.Slice(r.Patchsets, func(i, j int) bool { return r.Patchsets[i].Num < r.Patchsets[j].Num })
		return nil
	})
	return err
}

// DeleteReview removes the review's record, through h, and its
// per-patchset GC pins, which stay in the git repo at bare whichever
// implementation serves h. Returns nil if any of them were already absent.
func DeleteReview(ctx context.Context, h *Handle, bare, reviewID string) error {
	if err := Apply(ctx, h, func(w Writer) error {
		return w.DeleteReview(ctx, reviewID)
	}); err != nil {
		return err
	}
	// Best-effort GC-pin cleanup. The pins live at
	// refs/gitstack/reviews/<R>/patchsets/<N>; we don't know N without loading
	// the record we just deleted, so enumerate.
	prefix := fmt.Sprintf("refs/gitstack/reviews/%s/patchsets/", reviewID)
	refs, err := listRefs(ctx, bare, prefix)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		if err := deleteRef(ctx, bare, ref); err != nil {
			return err
		}
	}
	return nil
}

// WritePatchsetPin writes the GC-pin ref refs/gitstack/reviews/<R>/patchsets/<num>
// pointing at tipSHA, so a server-authored (restacked) patchset's tip is not
// garbage-collected. Mirrors the pin the pre-receive hook writes for pushed
// patchsets (hooks/socket) — but this path runs outside receive-pack's
// quarantine, so it goes through `git update-ref` like every other server-side
// ref write (ref locking, packed-refs/reftable awareness).
//
// The update is forced (no compare-and-swap) deliberately, preserving the
// overwrite semantics of the loose-file write it replaces. Pin refs are
// derived state owned outright by the patchset writers, and two paths
// legitimately re-write an existing pin: ApplyJournal re-runs idempotently
// after a partial land (same num, same tip), and a retried server rebase
// re-pins a patchset num whose earlier aborted attempt may have left a pin at
// a different, now-orphaned tip. Every caller derives tipSHA from the
// authoritative patchset record it writes alongside the pin, so
// last-writer-wins is correct; a CAS "must not exist" create would wedge
// exactly those recovery paths.
func WritePatchsetPin(ctx context.Context, bare, reviewID string, num int, tipSHA string) error {
	return WritePatchsetPins(ctx, bare, []PatchsetPin{{ReviewID: reviewID, Num: num, TipSHA: tipSHA}})
}

// PatchsetPin is the pin of one patchset: patchset Num of ReviewID keeps
// TipSHA reachable.
type PatchsetPin struct {
	ReviewID string
	Num      int
	TipSHA   string
}

// WritePatchsetPins is WritePatchsetPin for the patchsets of several
// reviews, in one ref transaction: every pin is written or none is.
func WritePatchsetPins(ctx context.Context, bare string, pins []PatchsetPin) error {
	targets := make([]refs.RefTarget, len(pins))
	for i, p := range pins {
		ref, err := refs.PatchsetRef(p.ReviewID, p.Num)
		if err != nil {
			return err
		}
		targets[i] = refs.RefTarget{Ref: ref, SHA: p.TipSHA}
	}
	return refs.ForceUpdateRefs(ctx, bare, targets)
}

// marshalReview renders r exactly as SaveReview persists it (pretty-printed
// JSON with a trailing newline).
func marshalReview(r *Review) ([]byte, error) {
	body, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal: %w", err)
	}
	return append(body, '\n'), nil
}

// Filter narrows ListReviews.
type Filter struct {
	Repo       string
	Branch     string
	AuthorULID string
	Status     string // open | landed | abandoned ; "" means all
	// BaseBranch keeps the reviews that land into this branch.
	BaseBranch string
	// NewestLanded, above 0, keeps only landed reviews, and of those the
	// NewestLanded that landed last plus every one that landed at or
	// after LandedSince (when set): a page that shows the latest few lands
	// and counts today's reads those, not the whole history. Land times
	// compare as the RFC 3339 text records hold (lands write UTC), so a
	// review that landed in the same second as the last one kept is kept
	// too, and a landed review with no land time is left out.
	NewestLanded int
	LandedSince  time.Time
	// Branches keeps reviews on any of these branches; empty means no
	// branch-set filter.
	Branches []string
	// LandedCommitSHA keeps the reviews whose landed commit it is (an
	// index lookup).
	LandedCommitSHA string
	// ReviewerULID keeps the reviews whose reviewer list names this user
	// by ULID. An entry still spelled as a handle (written before entries
	// became ULIDs on write) is not matched.
	ReviewerULID string
	// NoPatchsets leaves the records' patchsets out (Patchsets is nil),
	// for a list that reads none of them, such as search's review index.
	NoPatchsets bool
	// Lanes keeps only the reviews in contributors' lanes (a branch key
	// that starts with "@", refs.Stack.Key).
	Lanes bool
	// ReviewIDs keeps only these reviews, read in one query in place of a
	// LoadReview each. Nil means no id filter; an empty list keeps nothing.
	// An id that names no review is left out.
	ReviewIDs []string
}

// ListReviews returns the records r holds that match f, without their
// versions, in ListReviewRecords order: by review number (R2 sorts before
// R10). r is a Handle, or the Writer of a unit of work.
func ListReviews(ctx context.Context, r Reader, f Filter) ([]*Review, error) {
	recs, err := r.ListReviewRecords(ctx, f)
	if err != nil || recs == nil {
		return nil, err
	}
	out := make([]*Review, len(recs))
	for i, r := range recs {
		out[i] = r.Review
	}
	return out, nil
}

// Record is a review and the version it was read at: the token LoadReview
// reports and SaveReview compares against. Postgres spells it v<n>; callers
// treat it as opaque and compare it only with versions the same handle
// handed out.
type Record struct {
	Review  *Review
	Version string
}
