// Package cirequests is the durable queue of builds GitStack asks its CI
// integrations for (docs/design/2026-10-03-connectors.md, CI without
// GitHub Actions, item 1). A request is written when a ref moves, before
// anything is sent, and a cluster job delivers it: Claim takes due
// requests under a lease, so one server sends each and a server that dies
// mid-delivery leaves them due again; Finish and Retry record the outcome.
package cirequests

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Events a request is for.
const (
	// EventMain is the base branch's new tip after a land.
	EventMain = "main"
	// EventPush is a push to a branch the policy's [ci] branches match.
	EventPush = "push"
	// EventTag is a new tag the policy's [ci] tags match.
	EventTag = "tag"
)

// States.
const (
	StatePending = "pending"
	StateDone    = "done"
	StateFailed  = "failed"
)

// Lifetime is how long a request is tried before it fails for good.
const Lifetime = 24 * time.Hour

// Lease is how long a claimed request is held by the server delivering it.
const Lease = 2 * time.Minute

// Request is one queued build.
type Request struct {
	// ID is the delivery id the builder sees, the same on every attempt.
	ID            string
	RepoID        string
	IntegrationID string
	Event         string
	// Ref is the full ref the event moved ("refs/heads/main",
	// "refs/tags/v1.2").
	Ref      string
	SHA      string
	ReviewID string
	Stack    string
	State    string
	// Attempt counts the claims so far.
	Attempt    int
	NextAt     time.Time
	ExpiresAt  time.Time
	LastError  string
	ExternalID string
	URL        string
	CreatedAt  time.Time
}

// Store is the queue on the app database.
type Store struct {
	q, qw *db.Queries
	wdb   *sql.DB
	now   func() time.Time
}

// NewStore binds the queue to the app database's read and write pools.
func NewStore(readDB, writeDB *sql.DB) *Store {
	return &Store{q: db.New(readDB), qw: db.New(writeDB), wdb: writeDB, now: time.Now}
}

// LockStack takes the check planner's lock on repoID's stack, waiting
// while another holder, on this server or another, has it: the planner
// reads a stack, decides and sends under it, so no plan made from a stack
// read before another's sends can cancel what that plan asked for, and
// no two plans ask for the same checks. unlock lets it go; it is a
// Postgres advisory lock held by an open transaction, so a server that
// dies lets it go with its connection.
func (s *Store) LockStack(ctx context.Context, repoID, stack string) (unlock func(), err error) {
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if err := s.qw.WithTx(tx).LockCheckStack(ctx, "check-plan:"+repoID+":"+stack); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return func() { _ = tx.Rollback() }, nil
}

// WithClock sets the store's clock, for tests.
func (s *Store) WithClock(now func() time.Time) *Store { s.now = now; return s }

func fromRow(r db.CiBuildRequest) Request {
	return Request{ID: r.ID, RepoID: r.RepoID, IntegrationID: r.IntegrationID, Event: r.Event, Ref: r.Ref, SHA: r.SHA,
		ReviewID: r.ReviewID, Stack: r.Stack, State: r.State, Attempt: int(r.Attempt), NextAt: r.NextAt, ExpiresAt: r.ExpiresAt,
		LastError: r.LastError, ExternalID: r.ExternalID, URL: r.URL, CreatedAt: r.CreatedAt}
}

// Enqueue queues r, due at r.NextAt (now when zero), or returns the
// request already queued for the same integration, event, ref and commit
// (inserted false): an event is asked for once. A caller that delivers
// the request itself right away (ClaimOne, which ignores when it is due)
// sets NextAt a lease ahead, so the delivery job cannot send it at the
// same time.
func (s *Store) Enqueue(ctx context.Context, r Request) (Request, bool, error) {
	if r.RepoID == "" || r.IntegrationID == "" || r.Event == "" || r.Ref == "" || r.SHA == "" {
		return Request{}, false, fmt.Errorf("cirequests: enqueue needs a repo, integration, event, ref and commit")
	}
	id, err := ulid.New()
	if err != nil {
		return Request{}, false, err
	}
	now := s.now().UTC()
	due := now
	if !r.NextAt.IsZero() {
		due = r.NextAt.UTC()
	}
	row, err := s.qw.InsertCIRequest(ctx, db.InsertCIRequestParams{
		ID: id, RepoID: r.RepoID, IntegrationID: r.IntegrationID, Event: r.Event, Ref: r.Ref, SHA: r.SHA,
		ReviewID: r.ReviewID, Stack: r.Stack, NextAt: due, ExpiresAt: now.Add(Lifetime), Now: now,
	})
	if err != nil {
		return Request{}, false, err
	}
	got := fromRow(db.CiBuildRequest{ID: row.ID, RepoID: row.RepoID, IntegrationID: row.IntegrationID, Event: row.Event, Ref: row.Ref,
		SHA: row.SHA, ReviewID: row.ReviewID, Stack: row.Stack, State: row.State, Attempt: row.Attempt, NextAt: row.NextAt,
		ExpiresAt: row.ExpiresAt, LastError: row.LastError, ExternalID: row.ExternalID, URL: row.URL, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt})
	return got, row.Inserted, nil
}

// Claim takes up to max due requests for this server under Lease.
func (s *Store) Claim(ctx context.Context, max int) ([]Request, error) {
	now := s.now().UTC()
	rows, err := s.qw.ClaimCIRequests(ctx, db.ClaimCIRequestsParams{LeaseUntil: now.Add(Lease), Now: now, MaxRows: int32(max)})
	if err != nil {
		return nil, err
	}
	out := make([]Request, 0, len(rows))
	for _, r := range rows {
		out = append(out, fromRow(r))
	}
	return out, nil
}

// ClaimOne takes request id under Lease when it is still pending; false
// when it is done, failed, or another server holds it.
func (s *Store) ClaimOne(ctx context.Context, id string) (Request, bool, error) {
	now := s.now().UTC()
	r, err := s.qw.ClaimCIRequest(ctx, db.ClaimCIRequestParams{ID: id, LeaseUntil: now.Add(Lease), Now: now})
	if errors.Is(err, sql.ErrNoRows) {
		return Request{}, false, nil
	}
	if err != nil {
		return Request{}, false, err
	}
	return fromRow(r), true, nil
}

// Finish records a delivered request and the run the builder answered
// with.
func (s *Store) Finish(ctx context.Context, id, externalID, url string) error {
	return s.qw.FinishCIRequest(ctx, db.FinishCIRequestParams{ID: id, ExternalID: externalID, URL: url, Now: s.now().UTC()})
}

// Backoff is the wait before attempt n+1 after n failed: 30s doubling, at
// most an hour.
func Backoff(attempt int) time.Duration {
	d := 30 * time.Second
	for i := 1; i < attempt && d < time.Hour; i++ {
		d *= 2
	}
	return min(d, time.Hour)
}

// Retry records a failed delivery of r: due again after Backoff, or failed
// for good when final or past its lifetime.
func (s *Store) Retry(ctx context.Context, r Request, cause error, final bool) error {
	msg := ""
	if cause != nil {
		msg = cause.Error()
	}
	return s.qw.RetryCIRequest(ctx, db.RetryCIRequestParams{ID: r.ID, Final: final,
		NextAt: s.now().UTC().Add(Backoff(r.Attempt)), LastError: msg, Now: s.now().UTC()})
}

// Sent reports whether integrationID was sent a build request for sha: one
// delivered, or tried at least once.
func (s *Store) Sent(ctx context.Context, integrationID, sha string) (bool, error) {
	return s.q.CIRequestSentForCommit(ctx, db.CIRequestSentForCommitParams{IntegrationID: integrationID, SHA: sha})
}

// Get reads one request.
func (s *Store) Get(ctx context.Context, id string) (Request, bool, error) {
	r, err := s.q.GetCIRequest(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Request{}, false, nil
	}
	if err != nil {
		return Request{}, false, err
	}
	return fromRow(r), true, nil
}

// ForRepo is the repo's newest requests, at most n.
func (s *Store) ForRepo(ctx context.Context, repoID string, n int) ([]Request, error) {
	rows, err := s.q.ListCIRequestsForRepo(ctx, db.ListCIRequestsForRepoParams{RepoID: repoID, Limit: int32(n)})
	if err != nil {
		return nil, err
	}
	out := make([]Request, 0, len(rows))
	for _, r := range rows {
		out = append(out, fromRow(r))
	}
	return out, nil
}

// ForCommit is integrationID's requests for sha, newest first, at most 100.
func (s *Store) ForCommit(ctx context.Context, integrationID, sha string) ([]Request, error) {
	rows, err := s.q.ListCIRequestsForCommit(ctx, db.ListCIRequestsForCommitParams{IntegrationID: integrationID, SHA: sha})
	if err != nil {
		return nil, err
	}
	out := make([]Request, 0, len(rows))
	for _, r := range rows {
		out = append(out, fromRow(r))
	}
	return out, nil
}

// Drop ends request r, still pending, without sending it: a cancel got to
// it first. One a delivery holds right now may still be sent.
func (s *Store) Drop(ctx context.Context, r Request, why string) error {
	return s.Retry(ctx, r, errors.New(why), true)
}
