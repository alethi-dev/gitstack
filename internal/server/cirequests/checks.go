package cirequests

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Check requests (docs/design/2026-12-05-policy-star-checks.md, decisions
// 7 and 11): one request per builder per target, listing the checks
// wanted. A request is written before anything is sent and the ci-deliver
// job sends it, as it sends build requests: ClaimCheckRequests takes due
// sends under Lease, FinishCheckRequest and RetryCheckRequest record the
// outcome. CancelCheckRequest drops a request not yet sent, or queues its
// cancel, which the same job delivers (ClaimCheckCancels). Once a
// request's deadline passes, the deadline job marks its unreported checks
// as errors and the request expired (CheckRequestsPastDeadline,
// MarkCheckRequestExpired).

// Check request states, beside StatePending and StateFailed.
const (
	// StateSent: the builder took the request.
	StateSent = "sent"
	// StateCancelled: cancelled before it was ever sent.
	StateCancelled = "cancelled"
)

// maxCancelAttempts bounds the tries of one cancel: 30 seconds doubling
// is about an hour.
const maxCancelAttempts = 8

// CheckRequest is one request for checks to one builder.
type CheckRequest struct {
	// ID is the request's id, which every result answering it names.
	ID            string
	RepoID        string
	IntegrationID string
	// Target is connect.TargetBatch, TargetReview or TargetPush.
	Target string
	// Ref is the target's ref: the stack branch for batch and review
	// targets, the pushed ref for a push.
	Ref string
	// Before is a push target's old commit.
	Before string
	SHA    string
	// Base is a review target's range start (Base..SHA).
	Base     string
	ReviewID string
	Stack    string
	Checks   []connect.CheckSpec
	Deadline time.Time
	// Delivery is the send's id, the same on every attempt.
	Delivery string
	// State is StatePending, StateSent, StateFailed or StateCancelled.
	State      string
	Attempt    int
	NextAt     time.Time
	ExpiresAt  time.Time
	LastError  string
	ExternalID string
	URL        string
	// CancelState is "" (not cancelled), StatePending, StateSent or
	// StateFailed for the cancel of a sent request; CancelDelivery is the
	// cancel's id.
	CancelState    string
	CancelDelivery string
	CancelAttempt  int
	CancelError    string
	// ExpiredAt is when the deadline job marked it; zero before.
	ExpiredAt time.Time
	CreatedAt time.Time
}

// Cancelled reports whether the request was cancelled, before or after it
// was sent.
func (r CheckRequest) Cancelled() bool { return r.State == StateCancelled || r.CancelState != "" }

// Check is the check named name the request lists; false when it lists
// none.
func (r CheckRequest) Check(name string) (connect.CheckSpec, bool) {
	for _, c := range r.Checks {
		if c.Name == name {
			return c, true
		}
	}
	return connect.CheckSpec{}, false
}

// Connect is the request as a connector sends it, with the send's
// delivery id; the caller adds Branch, Title and AuthorName.
func (r CheckRequest) Connect() connect.CheckRequest {
	return connect.CheckRequest{ID: r.ID, Delivery: r.Delivery, Checks: r.Checks, Deadline: r.Deadline,
		Target: connect.Target{Kind: r.Target, Review: r.ReviewID, Base: r.Base, SHA: r.SHA, Stack: r.Stack, Ref: r.Ref, Before: r.Before}}
}

func checkFromRow(r db.CheckRequest) CheckRequest {
	out := CheckRequest{ID: r.ID, RepoID: r.RepoID, IntegrationID: r.IntegrationID, Target: r.Target, Ref: r.Ref, Before: r.BeforeSHA,
		SHA: r.SHA, Base: r.BaseSHA, ReviewID: r.ReviewID, Stack: r.Stack, Deadline: r.Deadline, Delivery: r.Delivery, State: r.State,
		Attempt: int(r.Attempt), NextAt: r.NextAt, ExpiresAt: r.ExpiresAt, LastError: r.LastError, ExternalID: r.ExternalID, URL: r.URL,
		CancelState: r.CancelState, CancelDelivery: r.CancelDelivery, CancelAttempt: int(r.CancelAttempt), CancelError: r.CancelError,
		CreatedAt: r.CreatedAt}
	if r.ExpiredAt.Valid {
		out.ExpiredAt = r.ExpiredAt.Time
	}
	// A list this server wrote; one it cannot read lists nothing.
	_ = json.Unmarshal([]byte(r.ChecksJSON), &out.Checks)
	return out
}

func checksFromRows(rows []db.CheckRequest) []CheckRequest {
	out := make([]CheckRequest, 0, len(rows))
	for _, r := range rows {
		out = append(out, checkFromRow(r))
	}
	return out
}

// ErrBadCheckRequest is a request EnqueueCheckRequest refuses: no repo,
// builder, commit or checks, an unknown target, or over the limits.
var ErrBadCheckRequest = errors.New("cirequests: bad check request")

// EnqueueCheckRequest queues r, due at r.NextAt (now when zero), with a
// new id and delivery id, and returns it as stored. It needs a repo, a
// builder, a commit, a target kind and 1 to connect.MaxRequestChecks
// checks with distinct names; r.Deadline zero is an hour from now.
func (s *Store) EnqueueCheckRequest(ctx context.Context, r CheckRequest) (CheckRequest, error) {
	if r.RepoID == "" || r.IntegrationID == "" || r.SHA == "" || !connect.ValidTarget(r.Target) {
		return CheckRequest{}, fmt.Errorf("%w: it needs a repo, builder, commit and target", ErrBadCheckRequest)
	}
	if len(r.Checks) == 0 || len(r.Checks) > connect.MaxRequestChecks {
		return CheckRequest{}, fmt.Errorf("%w: it lists %d checks; 1 to %d", ErrBadCheckRequest, len(r.Checks), connect.MaxRequestChecks)
	}
	seen := map[string]bool{}
	for i, c := range r.Checks {
		if c.Name == "" || seen[c.Name] || len(c.Labels) > connect.MaxCheckLabels {
			return CheckRequest{}, fmt.Errorf("%w: check %q", ErrBadCheckRequest, c.Name)
		}
		seen[c.Name] = true
		if c.Labels == nil {
			r.Checks[i].Labels = []string{}
		}
	}
	body, err := json.Marshal(r.Checks)
	if err != nil {
		return CheckRequest{}, err
	}
	id, err := ulid.New()
	if err != nil {
		return CheckRequest{}, err
	}
	delivery, err := ulid.New()
	if err != nil {
		return CheckRequest{}, err
	}
	now := s.now().UTC()
	due := now
	if !r.NextAt.IsZero() {
		due = r.NextAt.UTC()
	}
	deadline := r.Deadline
	if deadline.IsZero() {
		deadline = now.Add(time.Hour)
	}
	row, err := s.qw.InsertCheckRequest(ctx, db.InsertCheckRequestParams{
		ID: id, RepoID: r.RepoID, IntegrationID: r.IntegrationID, Target: r.Target, Ref: r.Ref, BeforeSHA: r.Before, SHA: r.SHA,
		BaseSHA: r.Base, ReviewID: r.ReviewID, Stack: r.Stack, ChecksJSON: string(body), Deadline: deadline.UTC(), Delivery: delivery,
		NextAt: due, ExpiresAt: now.Add(Lifetime), Now: now,
	})
	if err != nil {
		return CheckRequest{}, err
	}
	return checkFromRow(row), nil
}

// ClaimCheckRequests takes up to max due sends for this server under
// Lease.
func (s *Store) ClaimCheckRequests(ctx context.Context, max int) ([]CheckRequest, error) {
	now := s.now().UTC()
	rows, err := s.qw.ClaimCheckRequests(ctx, db.ClaimCheckRequestsParams{LeaseUntil: now.Add(Lease), Now: now, MaxRows: int32(max)})
	if err != nil {
		return nil, err
	}
	return checksFromRows(rows), nil
}

// ClaimCheckRequest takes request id's send under Lease when it is still
// pending; false when it was sent, failed, cancelled, or another server
// holds it.
func (s *Store) ClaimCheckRequest(ctx context.Context, id string) (CheckRequest, bool, error) {
	now := s.now().UTC()
	r, err := s.qw.ClaimCheckRequest(ctx, db.ClaimCheckRequestParams{ID: id, LeaseUntil: now.Add(Lease), Now: now})
	if errors.Is(err, sql.ErrNoRows) {
		return CheckRequest{}, false, nil
	}
	if err != nil {
		return CheckRequest{}, false, err
	}
	return checkFromRow(r), true, nil
}

// FinishCheckRequest records a delivered send and the run the builder
// answered with. A request cancelled while it was being sent gets its
// cancel queued.
func (s *Store) FinishCheckRequest(ctx context.Context, id, externalID, url string) error {
	cancel, err := ulid.New()
	if err != nil {
		return err
	}
	return s.qw.FinishCheckRequest(ctx, db.FinishCheckRequestParams{ID: id, ExternalID: externalID, URL: url,
		CancelDelivery: cancel, Now: s.now().UTC()})
}

// RetryCheckRequest records a failed send of r: due again after Backoff,
// or failed for good when final or past its lifetime.
func (s *Store) RetryCheckRequest(ctx context.Context, r CheckRequest, cause error, final bool) error {
	return s.qw.RetryCheckRequest(ctx, db.RetryCheckRequestParams{ID: r.ID, Final: final,
		NextAt: s.now().UTC().Add(Backoff(r.Attempt)), LastError: errText(cause), Now: s.now().UTC()})
}

func validTime(t time.Time) sql.NullTime { return sql.NullTime{Time: t, Valid: true} }

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ErrNotFound is an id that names no check request.
var ErrNotFound = errors.New("cirequests: no such check request")

// CancelCheckRequest cancels request id: one not yet sent is never sent,
// and one sent gets a cancel queued for the builder. It returns the
// request as it stands after; a request already cancelled or failed is
// left as it was.
func (s *Store) CancelCheckRequest(ctx context.Context, id string) (CheckRequest, error) {
	cancel, err := ulid.New()
	if err != nil {
		return CheckRequest{}, err
	}
	r, err := s.qw.CancelCheckRequest(ctx, db.CancelCheckRequestParams{ID: id, CancelDelivery: cancel, Now: s.now().UTC()})
	if errors.Is(err, sql.ErrNoRows) {
		return CheckRequest{}, ErrNotFound
	}
	if err != nil {
		return CheckRequest{}, err
	}
	return checkFromRow(r), nil
}

// ClaimCheckCancels takes up to max due cancels for this server under
// Lease.
func (s *Store) ClaimCheckCancels(ctx context.Context, max int) ([]CheckRequest, error) {
	now := s.now().UTC()
	rows, err := s.qw.ClaimCheckCancels(ctx, db.ClaimCheckCancelsParams{LeaseUntil: validTime(now.Add(Lease)), Now: now, MaxRows: int32(max)})
	if err != nil {
		return nil, err
	}
	return checksFromRows(rows), nil
}

// FinishCheckCancel records a delivered cancel.
func (s *Store) FinishCheckCancel(ctx context.Context, id string) error {
	return s.qw.FinishCheckCancel(ctx, db.FinishCheckCancelParams{ID: id, Now: s.now().UTC()})
}

// RetryCheckCancel records a failed cancel of r: due again after Backoff,
// or failed for good when final or after maxCancelAttempts tries.
func (s *Store) RetryCheckCancel(ctx context.Context, r CheckRequest, cause error, final bool) error {
	return s.qw.RetryCheckCancel(ctx, db.RetryCheckCancelParams{ID: r.ID, Final: final || r.CancelAttempt >= maxCancelAttempts,
		NextAt: validTime(s.now().UTC().Add(Backoff(r.CancelAttempt))), LastError: errText(cause), Now: s.now().UTC()})
}

// GetCheckRequest reads one check request.
func (s *Store) GetCheckRequest(ctx context.Context, id string) (CheckRequest, bool, error) {
	r, err := s.q.GetCheckRequest(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return CheckRequest{}, false, nil
	}
	if err != nil {
		return CheckRequest{}, false, err
	}
	return checkFromRow(r), true, nil
}

// CheckRequestsForCommit is integrationID's check requests for sha, newest
// first, at most 100.
func (s *Store) CheckRequestsForCommit(ctx context.Context, integrationID, sha string) ([]CheckRequest, error) {
	rows, err := s.q.ListCheckRequestsForCommit(ctx, db.ListCheckRequestsForCommitParams{IntegrationID: integrationID, SHA: sha})
	if err != nil {
		return nil, err
	}
	return checksFromRows(rows), nil
}

// CheckRequestsForReview is the per-review check requests of review
// reviewID in repoID, every builder's, newest first, at most max.
func (s *Store) CheckRequestsForReview(ctx context.Context, repoID, reviewID string, max int) ([]CheckRequest, error) {
	rows, err := s.q.ListCheckRequestsForReview(ctx, db.ListCheckRequestsForReviewParams{RepoID: repoID, ReviewID: reviewID, MaxRows: int32(max)})
	if err != nil {
		return nil, err
	}
	return checksFromRows(rows), nil
}

// TargetRequestsMax is the most requests CheckRequestsForTarget lists.
const TargetRequestsMax = 20

// CheckRequestsForTarget is integrationID's requests for one target,
// newest first, at most TargetRequestsMax: target kind, commit and review
// ("" for batch and push targets), and ref ("" for any).
func (s *Store) CheckRequestsForTarget(ctx context.Context, integrationID, target, reviewID, sha, ref string) ([]CheckRequest, error) {
	rows, err := s.q.ListCheckRequestsForTarget(ctx, db.ListCheckRequestsForTargetParams{IntegrationID: integrationID, Target: target,
		ReviewID: reviewID, SHA: sha, Ref: ref})
	if err != nil {
		return nil, err
	}
	return checksFromRows(rows), nil
}

// CheckRequestsForStack is the batch and per-review check requests of
// stack in repoID that were not cancelled, every builder's, newest first,
// at most max: what the check planner compares with what policy.star
// wants.
func (s *Store) CheckRequestsForStack(ctx context.Context, repoID, stack string, max int) ([]CheckRequest, error) {
	rows, err := s.q.ListCheckRequestsForStack(ctx, db.ListCheckRequestsForStackParams{RepoID: repoID, Stack: stack, MaxRows: int32(max)})
	if err != nil {
		return nil, err
	}
	return checksFromRows(rows), nil
}

// CheckRequestsPastDeadline is up to max requests whose deadline has
// passed that are not yet marked expired, oldest deadline first.
func (s *Store) CheckRequestsPastDeadline(ctx context.Context, max int) ([]CheckRequest, error) {
	rows, err := s.q.ListCheckRequestsPastDeadline(ctx, db.ListCheckRequestsPastDeadlineParams{Now: s.now().UTC(), MaxRows: int32(max)})
	if err != nil {
		return nil, err
	}
	return checksFromRows(rows), nil
}

// MarkCheckRequestExpired records that the deadline job handled request
// id.
func (s *Store) MarkCheckRequestExpired(ctx context.Context, id string) error {
	return s.qw.MarkCheckRequestExpired(ctx, db.MarkCheckRequestExpiredParams{ID: id, Now: validTime(s.now().UTC())})
}

// Delivery is a CI integration's newest tried delivery (a build request or
// a check request).
type Delivery struct {
	// Failed: it was not sent, and its last try answered Error.
	Failed bool
	Error  string
	At     time.Time
}

// LastDelivery is integrationID's newest tried delivery; false when it was
// never sent one.
func (s *Store) LastDelivery(ctx context.Context, integrationID string) (Delivery, bool, error) {
	rows, err := s.q.LastCIDelivery(ctx, integrationID)
	if err != nil || len(rows) == 0 {
		return Delivery{}, false, err
	}
	r := rows[0]
	return Delivery{Failed: r.State != StateSent && r.LastError != "", Error: r.LastError, At: r.UpdatedAt}, true, nil
}

// CheckRequestsForRepoCommit is every builder's check requests for sha in
// repoID, any target, newest first, at most 100.
func (s *Store) CheckRequestsForRepoCommit(ctx context.Context, repoID, sha string) ([]CheckRequest, error) {
	rows, err := s.q.ListCheckRequestsForRepoCommit(ctx, db.ListCheckRequestsForRepoCommitParams{RepoID: repoID, SHA: sha})
	if err != nil {
		return nil, err
	}
	return checksFromRows(rows), nil
}

// OpenPushCheckRequests is ref's push requests in repoID that are neither
// cancelled, failed nor past their deadline, newest first, at most 100.
func (s *Store) OpenPushCheckRequests(ctx context.Context, repoID, ref string) ([]CheckRequest, error) {
	rows, err := s.qw.ListOpenPushCheckRequests(ctx, db.ListOpenPushCheckRequestsParams{RepoID: repoID, Ref: ref})
	if err != nil {
		return nil, err
	}
	return checksFromRows(rows), nil
}
