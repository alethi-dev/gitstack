package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"
)

// The review data store (docs/design/2026-10-20-review-data-in-postgres.md,
// Code shape). Everything the review data in git refs held before the
// cutover goes through one interface: review records, op logs, stack
// descriptions, the review and push counters, land journals and CI
// requests. An operation opens one Handle for its repo with Open, reads
// through it, writes through Apply, and closes it after its last write.
// Inner functions take the handle as a parameter; nothing inside an
// operation opens a second one.
//
// The one implementation is Postgres (package reviewdb), which runs each
// unit of work as one transaction. reviewdb imports this package, so Open
// cannot build a backend itself: the server installs a Chooser at start
// (UseChooser), and Open asks it. With none installed, Open refuses with
// ErrUnavailable. The contract suite in storetest pins the interface's
// behavior.

// Repo names the repository a handle serves: its ULID, the key of its review
// rows, and its bare path, where its git refs (patchset pins, manifests)
// live.
type Repo struct {
	ID   string
	Bare string
}

// Reader is the read half of the review data store. Every method reads
// committed data; inside Apply, the Writer's reads also see the unit's own
// writes.
type Reader interface {
	// LoadReview reads reviewID's record and its version, the token
	// SaveReview compares against. ErrNotFound (wrapped) when no review has
	// that id, a malformed id included.
	LoadReview(ctx context.Context, reviewID string) (*Review, string, error)
	// ListReviewRecords returns the records matching f with their versions,
	// ordered by review number (R2 sorts before R10).
	ListReviewRecords(ctx context.Context, f Filter) ([]Record, error)
	// ListReviewIDs returns the id of every review that has a record, in
	// ListReviewRecords order, without reading the records.
	ListReviewIDs(ctx context.Context) ([]string, error)
	// PatchsetTips returns the tip of every patchset of the repo's
	// records whose tip is a full object id, by review number, then
	// patchset: the dangling patchset scan's read, with nothing else of
	// the records.
	PatchsetTips(ctx context.Context) ([]PatchsetTip, error)
	// ReviewVersions returns the record version of each of reviewIDs that has
	// a record; the others are left out.
	ReviewVersions(ctx context.Context, reviewIDs []string) (map[string]string, error)
	// RecordsVersion returns a token that changes whenever a review record
	// or a stack description of the repo is written, for the fingerprints
	// of what a repo's records say (the review index, the repo facts). An op
	// append leaves it as it is. It is the repo's records_version, spelled
	// v<n>.
	RecordsVersion(ctx context.Context) (string, error)
	// ScanReviewRecords reads every review record of the repo, the ones
	// the store would refuse to load included: fn gets each record that
	// loads, with its version, and the scan reports how many it read and
	// each record that does not load. It is ListReviewRecords without the
	// fail-closed rule, for the repo-wide reads that must get past a bad
	// record and report it: the dangling-patchset scan and the review
	// audit. fn only collects; it must not read through the store.
	ScanReviewRecords(ctx context.Context, fn func(Record)) (RecordScan, error)
	// NextReviewID returns the review number AllocateReviewID would hand
	// out next, without handing it out.
	NextReviewID(ctx context.Context) (int, error)

	// ReviewOps returns every op written on reviewID, one list per author in
	// author order, each in the order its ops were appended.
	ReviewOps(ctx context.Context, reviewID string) ([]AuthorOps, error)
	// UserOps returns the ops authorULID wrote on reviewID, in append order;
	// nil when there are none, or when the ids name no op log anyone can
	// write.
	UserOps(ctx context.Context, reviewID, authorULID string) ([]json.RawMessage, error)
	// ReviewsOps is ReviewOps for many reviews in one call, keeping only
	// the ops f asks for, as f shapes them. Authors and reviews with no such
	// ops are left out.
	ReviewsOps(ctx context.Context, reviewIDs []string, f OpFilter) (map[string][]AuthorOps, error)
	// OpVersions returns, for each of reviewIDs that has ops, a token that
	// changes whenever an op is appended to that review. Reviews with no ops
	// are left out.
	OpVersions(ctx context.Context, reviewIDs []string) (map[string]string, error)
	// ReviewSummaries returns, for each of reviewIDs that has ops, its
	// summary (Summary): the fold of its op log that every op append keeps
	// beside it, in one read for them all. Reviews with no ops are left
	// out.
	ReviewSummaries(ctx context.Context, reviewIDs []string) (map[string]Summary, error)
	// CommentOps returns the ops on reviewID that name commentID (its
	// create, edits and delete, and the resolves of the thread it roots),
	// one list per author in author order, each in append order.
	CommentOps(ctx context.Context, reviewID, commentID string) ([]AuthorOps, error)
	// ReviewsActivity returns, for each of reviewIDs that has ops, what its
	// op log says about when it last moved and who took part (OpActivity),
	// in one read for them all. Reviews with no ops are left out.
	ReviewsActivity(ctx context.Context, reviewIDs []string) (map[string]OpActivity, error)
	// CommentReview returns the id of the review whose op log holds the
	// comment_created op of commentID; ErrNotFound when none does. It says
	// nothing about the comment's state: a deleted comment still names its
	// review, and the caller folds that review's ops to judge it. Comment ids
	// are minted per comment, so one names one review.
	CommentReview(ctx context.Context, commentID string) (string, error)

	// LoadBranchDescription reads branch's stack description and its version.
	// ErrNotFound when the branch has none.
	LoadBranchDescription(ctx context.Context, branch string) (*BranchDescription, string, error)
	// BranchDescriptions returns every stack description of the repo, by
	// branch, in one call.
	BranchDescriptions(ctx context.Context) (map[string]*BranchDescription, error)

	// ReadyLine returns the review id of branch's ready line, the top
	// review of the stack that is ready (readyline.go); "" when the
	// branch has none.
	ReadyLine(ctx context.Context, branch string) (string, error)
	// ReadyLines returns every ready line of the repo, branch to review
	// id, in one call.
	ReadyLines(ctx context.Context) (map[string]string, error)
	// ReadyLineLowered returns where branch's line was before the last
	// move down (NoteReadyLineLowered) and when it moved; "" when no move
	// down is on record since the line last moved up.
	ReadyLineLowered(ctx context.Context, branch string) (from string, at time.Time, err error)

	// StackReviewers returns branch's stack reviewer list (reviewers.go),
	// in the order its entries were added; empty when it has none.
	StackReviewers(ctx context.Context, branch string) ([]StackReviewer, error)
	// FrequentReviewers reads who approved authorULID's most recent n
	// reviews in the repo, by review number: how many reviews it read,
	// and per reviewer (the author left out) on how many of them they
	// hold an LGTM, withdrawn ones included.
	FrequentReviewers(ctx context.Context, authorULID string, n int) (FrequentReviewers, error)

	// LandJournals returns the id of every pending land journal.
	LandJournals(ctx context.Context) ([]string, error)
	// LandJournal returns the body of the land journal id; ErrNotFound
	// (wrapped) when there is none.
	LandJournal(ctx context.Context, id string) ([]byte, error)

	// The push log (pushlog.go).
	PushLogReader
}

// Writer is the write half, handed to the function Apply runs. It reads too,
// so a unit of work can read what it is about to change.
type Writer interface {
	Reader

	// SaveReview writes r, comparing the stored version with oldVersion
	// ("" to create). ErrContention when the record moved; it returns the
	// new version.
	SaveReview(ctx context.Context, r *Review, oldVersion string) (string, error)
	// DeleteReview removes reviewID's record. Deleting an absent record is
	// not an error. Patchset pins are git's and are not touched.
	DeleteReview(ctx context.Context, reviewID string) error

	// AppendOps appends one bundle of ops to its author's op log on its
	// review. It refuses an op holding text Postgres cannot store
	// (ops.ErrInvalidText), and an lgtm_given on a patchset that a later
	// patchset of a kind that resets LGTMs replaced (ErrLGTMOutdated).
	AppendOps(ctx context.Context, b OpBundle) error
	// DeleteReviewOps removes every op written on reviewID, by every
	// author. It is for the repair that deletes a record the store refuses
	// to load (PruneInvalidReviews), so a review later given that number
	// does not inherit the deleted one's comments and approvals. Deleting
	// none is not an error.
	DeleteReviewOps(ctx context.Context, reviewID string) error

	// SaveBranchDescription writes d, comparing the stored version with
	// oldVersion ("" to create). ErrContention when it moved;
	// ops.ErrInvalidText for a description Postgres cannot store.
	SaveBranchDescription(ctx context.Context, d *BranchDescription, oldVersion string) (string, error)
	// DeleteBranchDescription removes branch's description; deleting an
	// absent one is not an error.
	DeleteBranchDescription(ctx context.Context, branch string) error

	// SetReadyLine puts branch's ready line at reviewID, recording who
	// moved it (byULID, "" for a move the server made); reviewID ""
	// removes it, so nothing on the branch is ready.
	SetReadyLine(ctx context.Context, branch, reviewID, byULID string) error
	// NoteReadyLineLowered records that branch's line just moved down from
	// from, the line before the move, so a move back up moments later can
	// tell it is an undo (ReadyUndoWindow). Call it after SetReadyLine,
	// which clears the note whenever it moves the line.
	NoteReadyLineLowered(ctx context.Context, branch, from string) error

	// AddStackReviewer adds key to branch's stack reviewer list, noting
	// who added it (byULID, "" for the server); a key already there
	// stays as it was.
	AddStackReviewer(ctx context.Context, branch, key, byULID string) error
	// RemoveStackReviewer takes key off branch's stack reviewer list;
	// removing an absent key is not an error.
	RemoveStackReviewer(ctx context.Context, branch, key string) error
	// DeleteStackReviewers removes branch's whole stack reviewer list,
	// with the stack; deleting none is not an error.
	DeleteStackReviewers(ctx context.Context, branch string) error

	// AllocateReviewID hands out the repo's next review number (the n of
	// R<n>), starting at 1.
	AllocateReviewID(ctx context.Context) (int, error)
	// AllocatePushID hands out the repo's next push number (the n of P<n>),
	// starting at 1.
	AllocatePushID(ctx context.Context) (int, error)

	// WriteLandJournal records a new land journal; one with that id must
	// not exist.
	WriteLandJournal(ctx context.Context, id string, body []byte) error
	// DeleteLandJournal removes land journal id.
	DeleteLandJournal(ctx context.Context, id string) error

	// Flush sends the writes still waiting to go out with the unit's next
	// statement (a backend may hold back a write whose answer the unit
	// does not read), and reports their failure here. A unit calls it
	// before a step whose errors it reports and goes on past, so a failed
	// earlier write is not taken for that step's. Nothing waiting is a
	// no-op.
	Flush(ctx context.Context) error

	// The push log (pushlog.go).
	PushLogWriter
}

// Backend is the review data store, bound to one repo: its reads, and a
// unit of work for its writes.
type Backend interface {
	Reader
	// Apply runs fn with the implementation's Writer, and commits fn's
	// writes together when fn returns nil and drops them when it fails.
	Apply(ctx context.Context, fn func(w Writer) error) error
}

// RecordScan is what a ScanReviewRecords read reports besides the records
// that load.
type RecordScan struct {
	// Walked counts the records read, those that load and those that do
	// not.
	Walked int
	// Unloadable lists each record the store would refuse to load, as a
	// finding of kind AuditKindDecode or AuditKindValidation, in no
	// particular order.
	Unloadable []AuditFinding
}

// AuthorOps is one author's ops on a review, in the order they were
// appended. Each op is the JSON document the writer appended.
type AuthorOps struct {
	AuthorULID string
	Ops        []json.RawMessage
}

// OpActivity is what one review's op log says for the review list's
// activity_at and involves filter (docs/api/reviews.md).
type OpActivity struct {
	// LastAt is the newest op's time: the latest created_at among the
	// review's ops, of any kind, that OpTime reads. Zero when none does.
	LastAt time.Time
	// Participants are the users who commented (replies included) or
	// gave an LGTM: the authors of the review's comment_created and
	// lgtm_given ops, each once, sorted. A comment later deleted or an
	// LGTM later withdrawn still counts.
	Participants []string
}

// ParticipantOpKinds are the op kinds whose authors OpActivity counts as
// participants.
var ParticipantOpKinds = []string{"comment_created", "lgtm_given"}

// OpTime reads an op's created_at in the one form the server stamps it,
// RFC 3339 in UTC to the second ("2026-10-20T10:00:00Z", as
// ops.ApplyServerOverrides writes it). Any other spelling is no time:
// ReviewsActivity compares these as text and as times, which agree only on
// this form.
func OpTime(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil || t.UTC().Format(time.RFC3339) != s {
		return time.Time{}, false
	}
	return t, true
}

// OpFilter narrows a ReviewsOps read to what a batch fold over many reviews
// needs, so a list page reads neither ops nor text it does not use.
type OpFilter struct {
	// Kinds keeps only the ops whose kind ("op") is listed; every kind when
	// empty.
	Kinds []string
	// NoBodies leaves each op's "body" out: a comment's text, which a fold
	// that counts threads never reads.
	NoBodies bool
}

// OpBundle is one AppendOps call: ops one author writes on one review
// together.
type OpBundle struct {
	ReviewID   string
	AuthorULID string
	Ops        []json.RawMessage
	// At is the bundle's time.
	At time.Time
	// Message says what the bundle is for, as the git op commit's message
	// did before the cutover. Nothing reads it back.
	Message string
	// Unique refuses the bundle (ops.ErrOpIDCollision) when an op id in it
	// repeats, or is already on the author's recent ops. /submit leaves it
	// off, so a retried bundle is appended again.
	Unique bool
}

// ErrHandleClosed is what every read and Apply return on a handle its
// operation already closed.
var ErrHandleClosed = errors.New("reviewstore: handle is closed")

// ErrInsideApply is what every read and Apply through a handle return while
// an Apply on that handle is running: inside a unit of work, read through
// the Writer the unit was handed.
var ErrInsideApply = errors.New("reviewstore: the handle is inside its own Apply; read through the unit's Writer")

// Handle is one operation's access to one repo's review data, bound to the
// implementation Open chose. Read through its Reader methods; write through
// Apply. Close it after the operation's last write: from then on every read
// and write through it fails with ErrHandleClosed.
//
// While an Apply runs, the handle itself refuses: its reads and a second
// Apply fail with ErrInsideApply, and the unit reads through its Writer.
// The handle's reads run on the pool, outside the unit's transaction, so a
// read through the handle would not see the unit's own writes and would
// take a second connection while the transaction holds the repo's
// review_repos row; a nested Apply would wait on that row lock for its own
// outer transaction. A handle belongs to one goroutine at a time; nothing
// reads through it from another goroutine while an Apply runs.
//
// An operation that calls out while it holds its handle (a stack
// operation publishing the branches it moved, whose callbacks read the
// repo's CI requests back through the git side) lends the handle with
// Lend; an Open under the lent context returns a borrowed view of it
// instead of a second handle (see Lend).
type Handle struct {
	b        Backend
	repo     Repo
	closed   atomic.Bool
	applying atomic.Bool
	// owner and loan are set on a borrowed view (Lend): the operation's
	// handle and the loan the view came from. The owner's flags govern the
	// view.
	owner *Handle
	loan  *loan
	// onClose is what the installed HandleWatch returned for this handle,
	// run when it is first closed; nil when none was installed.
	onClose func()
}

var _ Reader = (*Handle)(nil)

// ErrUnavailable is what Open, the reads and Apply return when Postgres
// cannot serve a repo's review data: the database is unreachable, a query
// ran past its deadline, or the server's review data settings are wrong.
// It is transient from the caller's side; its text is the message users
// see.
var ErrUnavailable = errors.New("review storage is unavailable, try again")

// Chooser returns the backend that serves repo. An error refuses the
// operation (ErrUnavailable, wrapped, when Postgres cannot answer).
type Chooser func(ctx context.Context, repo Repo) (Backend, error)

// chooser is the installed Chooser; with none, Open refuses.
var chooser atomic.Pointer[installedChooser]

// installedChooser is one UseChooser: its Chooser, the one it replaced,
// and whether it was released.
type installedChooser struct {
	c        Chooser
	prev     *installedChooser
	released atomic.Bool
}

// UseChooser installs c as the Chooser every Open asks, and returns a
// release that puts back the Chooser c replaced (none, when none was
// installed). Releases may come in any order: a Chooser released while
// another installed after it is still in place is skipped when that one is
// released. The server installs one at start, before anything opens a
// handle; tests install one around a package's run.
func UseChooser(c Chooser) (release func()) {
	in := &installedChooser{c: c}
	in.prev = chooser.Swap(in)
	return func() {
		in.released.Store(true)
		for {
			cur := chooser.Load()
			if cur == nil || !cur.released.Load() {
				return
			}
			next := cur.prev
			for next != nil && next.released.Load() {
				next = next.prev
			}
			if chooser.CompareAndSwap(cur, next) {
				return
			}
		}
	}
}

// Open returns the handle for repo, served by the backend the installed
// Chooser returns. It is the only way an operation gets a handle. With no
// Chooser installed, or one that returns no backend, it refuses with
// ErrUnavailable.
//
// Under a context that lends an open handle on the same repo (Lend), Open
// returns a borrowed view of that handle rather than a second one.
func Open(ctx context.Context, repo Repo) (*Handle, error) {
	if repo.Bare == "" {
		return nil, errors.New("reviewstore: open: repo has no bare path")
	}
	if l, ok := ctx.Value(loanKey{}).(*loan); ok && l.lends(repo) {
		return &Handle{b: l.h.b, repo: repo, owner: l.h, loan: l}, nil
	}
	in := chooser.Load()
	if in == nil {
		return nil, fmt.Errorf("%w: no review database is wired", ErrUnavailable)
	}
	b, err := in.c(ctx, repo)
	if err != nil {
		return nil, err
	}
	if b == nil {
		return nil, fmt.Errorf("%w: no backend serves the repo", ErrUnavailable)
	}
	h := &Handle{b: b, repo: repo}
	if w := handleWatch.Load(); w != nil {
		h.onClose = (*w)()
	}
	return h, nil
}

// HandleWatch is told of every handle Open returns, on the goroutine that
// opened it; the function it returns runs when that handle is first
// closed. A borrowed view (Lend) is not a handle of its own and is not
// told of.
type HandleWatch func() (closed func())

// handleWatch is the installed HandleWatch; nil watches nothing.
var handleWatch atomic.Pointer[HandleWatch]

// WatchHandles installs w for every Open from now on and returns a release
// that removes it. It is for tests: reviewdbtest uses it to fail a package
// whose operations open a second handle while they hold one (Code shape,
// The handle).
func WatchHandles(w HandleWatch) (release func()) {
	handleWatch.Store(&w)
	return func() { handleWatch.CompareAndSwap(&w, nil) }
}

// loan is one Lend: the lent handle, and whether the lender took it back.
type loan struct {
	h     *Handle
	ended atomic.Bool
}

type loanKey struct{}

// lends reports whether an Open of repo under the loan borrows its handle:
// the loan is still out, the handle is still open, and it serves the same
// repo (by ID and bare path; a repo with no ID never borrows).
func (l *loan) lends(repo Repo) bool {
	return !l.ended.Load() && !l.h.closed.Load() &&
		repo.ID != "" && l.h.repo.ID == repo.ID && l.h.repo.Bare == repo.Bare
}

// Lend returns a context under which Open, for h's repo, returns a
// borrowed view of h instead of opening a second handle, and the function
// that ends the loan. An operation lends its handle around a call out of
// the git side (the callbacks a published event runs) that may come back
// in through it on the same repo, so the operation still holds one handle
// (Code shape, The handle).
//
// A borrowed view reads and writes through h, under h's rules: it refuses
// with ErrInsideApply while a unit of work on h runs, and its own Apply
// holds h's. Closing the view does not close h. Once the loan ends or h is
// closed, the view refuses with ErrHandleClosed, and an Open under the
// context (one derived from it with context.WithoutCancel that outlives
// the operation, say) opens a handle of its own: nothing uses h after its
// operation is done with it.
//
// A view may be used from a goroutine the callee starts while the loan is
// out. That is safe: reads through a handle may run concurrently (they
// run on the pool), and the Apply flag is shared, so a unit of work through the view
// and one through h never run at once (the second refuses with
// ErrInsideApply). The lender ends the loan before it goes on with the
// operation, so such a goroutine meets ErrHandleClosed rather than racing
// the operation's own writes.
func Lend(ctx context.Context, h *Handle) (context.Context, func()) {
	if h.owner != nil {
		h = h.owner
	}
	l := &loan{h: h}
	return context.WithValue(ctx, loanKey{}, l), func() { l.ended.Store(true) }
}

// base is the handle whose flags govern h: its owner for a borrowed view,
// h itself otherwise.
func (h *Handle) base() *Handle {
	if h.owner != nil {
		return h.owner
	}
	return h
}

// done reports whether h refuses as closed: h is closed, or it is a view
// whose loan ended or whose owner is closed.
func (h *Handle) done() bool {
	if h.closed.Load() {
		return true
	}
	return h.owner != nil && (h.loan.ended.Load() || h.owner.closed.Load())
}

// NewHandle returns a handle served by b, for tests that serve a handle
// from a backend they built (the contract suite in storetest). Operations
// get their handles from Open; a forbidigo rule keeps non-test code outside
// this package from calling NewHandle.
func NewHandle(b Backend) *Handle {
	return &Handle{b: b}
}

// Close ends the handle's operation. It is safe to call more than once.
// Closing a borrowed view (Lend) ends only the view; the lent handle stays
// open.
func (h *Handle) Close() {
	if !h.closed.CompareAndSwap(false, true) {
		return
	}
	if h.onClose != nil {
		h.onClose()
	}
}

// reader is h's backend: ErrHandleClosed once h is closed, ErrInsideApply
// while an Apply on h runs.
func (h *Handle) reader() (Reader, error) {
	if h.done() {
		return nil, ErrHandleClosed
	}
	if h.base().applying.Load() {
		return nil, ErrInsideApply
	}
	return h.b, nil
}

// Apply runs fn as one unit of work on h's backend (see Backend.Apply).
// Inside fn, read through
// w, never through h: h refuses until fn returns (ErrInsideApply), and so
// does an Apply on h nested inside fn.
func Apply(ctx context.Context, h *Handle, fn func(w Writer) error) error {
	if h.done() {
		return ErrHandleClosed
	}
	b := h.base()
	if !b.applying.CompareAndSwap(false, true) {
		return ErrInsideApply
	}
	defer b.applying.Store(false)
	return h.b.Apply(ctx, fn)
}
