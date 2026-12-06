package store

import (
	"context"
	"time"
)

// The push log (docs/design/2026-10-20-review-data-in-postgres.md, A
// push): for each stacked branch, the manifest its review records reflect
// (the recorded manifest), and for each manifest push, who pushed it and
// the lines its client parses. A catch-up compares a branch's recorded
// manifest with its manifest ref and records what the difference owes, so
// a push whose recording failed is recorded later, once, by whoever gets
// there first.

// RecordedBranch is one stacked branch's row of the push log: the manifest
// its review records reflect, and the catch-up failures counted against it.
type RecordedBranch struct {
	Branch string
	// Manifest is the blob id of the manifest the records reflect; "" when
	// nothing is recorded (no row, a row from before the branch's first
	// push, or a manifest the server deleted).
	Manifest string
	// Body is that manifest's JSON, so a catch-up never needs the old blob,
	// which gc may have pruned. nil when Manifest is "".
	Body []byte
	// Failures counts the non-transient catch-up failures in a row since
	// the last success; it drives the review_catchup_failing alarm and
	// nothing else. Error is the last one's text, FailingSince when the run
	// of failures began (zero with none).
	Failures     int
	Error        string
	FailingSince time.Time
}

// Push is one manifest push's row of the push log, written in pre-receive
// before git commits anything.
type Push struct {
	// ID is the push's own id: the receive-pack's token
	// (GITSTACK_PUSH_TOKEN), or a ulid a server push mints.
	ID     string
	Branch string
	// ManifestBlob is the blob id of the manifest the push carries.
	ManifestBlob string
	// PusherULID is who pushed it; "" for a push with no authenticated
	// pusher.
	PusherULID string
	// PusherAgent is set when they pushed with an agent's token.
	PusherAgent bool
	// Output is the gs-patchset, gs-resolved and gs-resolve-failed lines the
	// catch-up that recorded the push wrote for its client; "" until then
	// (and for a recording that owed the client nothing). Recorded says
	// whether a catch-up recorded it.
	Output   string
	Recorded bool
	Pushed   time.Time
}

// PushLogReader is the push log's read half; Reader embeds it.
type PushLogReader interface {
	// RecordedBranch returns branch's row; a row with no Manifest when the
	// branch has none.
	RecordedBranch(ctx context.Context, branch string) (RecordedBranch, error)
	// RecordedBranches returns every branch row of the repo, by branch.
	RecordedBranches(ctx context.Context) (map[string]RecordedBranch, error)
	// Push returns the push with id; ErrNotFound (wrapped) when there is
	// none.
	Push(ctx context.Context, id string) (*Push, error)
	// NewestPush returns the newest push of blob to branch (the same blob
	// can come back: a stack moved A, B, then A again, or a retry after git
	// refused a push that passed pre-receive); ErrNotFound (wrapped) when
	// there is none.
	NewestPush(ctx context.Context, branch, blob string) (*Push, error)
}

// PushLogWriter is the push log's write half; Writer embeds it.
type PushLogWriter interface {
	// RecordPush writes p's row. A push id is used once: a second row with
	// the same id is refused.
	RecordPush(ctx context.Context, p Push) error
	// RecordManifest sets branch's recorded manifest to blob (body its
	// JSON), comparing the recorded manifest with oldBlob ("" when nothing
	// is recorded): ErrContention (wrapped) when it is not oldBlob, which
	// is the double-record guard: whoever records first wins, and anyone
	// after finds nothing to do. A blob of "" clears it (the server deleted
	// the manifest). It clears the branch's failure count.
	RecordManifest(ctx context.Context, branch, oldBlob, blob string, body []byte) error
	// SetPushOutput stores output on the newest push of blob to branch and
	// marks it recorded. A blob with no push row (a manifest the server
	// wrote, or rows lost to a restore) stores nothing. It returns nothing
	// but its error, so it can go out with the unit's commit.
	SetPushOutput(ctx context.Context, branch, blob, output string) error
	// NoteCatchupFailure counts one non-transient catch-up failure against
	// branch, with its text, and returns the count in a row.
	NoteCatchupFailure(ctx context.Context, branch, msg string) (int, error)
	// ClearCatchupFailures zeroes branch's failure count: the branch is
	// gone, so nothing is owed any more.
	ClearCatchupFailures(ctx context.Context, branch string) error
	// PrunePushes deletes the push rows that outlived their use, as of now:
	// a recorded row a day after it was recorded, and an unrecorded one a
	// day after it was written unless its blob is still its branch's
	// manifest (current, branch to blob, as git has them). An unrecorded
	// row of a current manifest is the push a catch-up still owes and
	// attributes, so it stays however old it is; any other unrecorded row
	// is a push git never committed (refused after pre-receive) or one a
	// later push replaced before it was recorded, and nothing reads it. It
	// returns how many it deleted.
	PrunePushes(ctx context.Context, now time.Time, current map[string]string) (int, error)
}

// Push rows are kept this long (PrunePushes): long enough for a push's own
// post-receive, or a retry of it, to read its output back.
const (
	RecordedPushKeep = 24 * time.Hour
	OrphanPushKeep   = 24 * time.Hour
)

// CatchupStrikes is how many non-transient catch-up failures in a row
// raise the review_catchup_failing alarm on a branch.
const CatchupStrikes = 3

// RecordedBranch implements PushLogReader.
func (h *Handle) RecordedBranch(ctx context.Context, branch string) (RecordedBranch, error) {
	r, err := h.reader()
	if err != nil {
		return RecordedBranch{}, err
	}
	return r.RecordedBranch(ctx, branch)
}

// RecordedBranches implements PushLogReader.
func (h *Handle) RecordedBranches(ctx context.Context) (map[string]RecordedBranch, error) {
	r, err := h.reader()
	if err != nil {
		return nil, err
	}
	return r.RecordedBranches(ctx)
}

// Push implements PushLogReader.
func (h *Handle) Push(ctx context.Context, id string) (*Push, error) {
	r, err := h.reader()
	if err != nil {
		return nil, err
	}
	return r.Push(ctx, id)
}

// NewestPush implements PushLogReader.
func (h *Handle) NewestPush(ctx context.Context, branch, blob string) (*Push, error) {
	r, err := h.reader()
	if err != nil {
		return nil, err
	}
	return r.NewestPush(ctx, branch, blob)
}
