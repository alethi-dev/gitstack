// Package laneci keeps maintainers' approvals to run CI on a contributor's
// lane (docs/design/2026-11-24-lane-ci-approval.md). A lane's code reaches
// the GitHub mirror, and a connected CI service, only when a writer lets it:
// a land, or an approval recorded here. An approval names one tip of one
// review, so a new patchset needs a new one, and a cancel withdraws it. It
// lives in the app database (lane_ci_approvals) and goes with the repo.
//
// The row is the record of the decision. What starts and retires the run
// is the CI request on the review store (gitserver.GitHub.RequestLandCI)
// and the CI integrations' build requests, as for a land.
package laneci

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// Approval is one approval of a review's tip.
type Approval struct {
	RepoID   string
	ReviewID string
	TipSHA   string
	// ApprovedBy is the approving writer's ULID.
	ApprovedBy string
	ApprovedAt time.Time
	// CancelledBy is the ULID of who withdrew it ("" while it stands), at
	// CancelledAt.
	CancelledBy string
	CancelledAt time.Time
}

// Live reports whether the approval stands: it was not cancelled.
func (a Approval) Live() bool { return a.CancelledAt.IsZero() }

// Store reads and writes approvals. A nil Store holds none and refuses
// writes.
type Store struct {
	q   *db.Queries
	now func() time.Time
}

// New returns a Store over the app database.
func New(sqlDB *sql.DB) *Store { return &Store{q: db.New(sqlDB), now: time.Now} }

// WithClock sets the store's clock, for tests.
func (s *Store) WithClock(now func() time.Time) *Store { s.now = now; return s }

var errNoStore = errors.New("laneci: no approval store")

func fromRow(r db.LaneCiApproval) Approval {
	a := Approval{RepoID: r.RepoID, ReviewID: r.ReviewID, TipSHA: r.TipSha, ApprovedBy: r.ApprovedBy,
		ApprovedAt: r.ApprovedAt.UTC(), CancelledBy: r.CancelledBy}
	if r.CancelledAt.Valid {
		a.CancelledAt = r.CancelledAt.Time.UTC()
	}
	return a
}

// Approve records by approving reviewID's tip. A tip already approved and
// not cancelled keeps its approval, returned with fresh false; a cancelled
// one is approved again, by by.
func (s *Store) Approve(ctx context.Context, repoID, reviewID, tip, by string) (_ Approval, fresh bool, _ error) {
	if s == nil {
		return Approval{}, false, errNoStore
	}
	row, err := s.q.ApproveLaneCI(ctx, db.ApproveLaneCIParams{RepoID: repoID, ReviewID: reviewID, TipSha: tip,
		ApprovedBy: by, ApprovedAt: s.now().UTC()})
	if errors.Is(err, sql.ErrNoRows) {
		a, ok, err := s.Get(ctx, repoID, reviewID, tip)
		if err == nil && !ok {
			err = errors.New("laneci: approval vanished while it was recorded")
		}
		return a, false, err
	}
	if err != nil {
		return Approval{}, false, err
	}
	return fromRow(row), true, nil
}

// Get is the approval of reviewID's tip, cancelled or not; ok false when
// there is none.
func (s *Store) Get(ctx context.Context, repoID, reviewID, tip string) (Approval, bool, error) {
	if s == nil {
		return Approval{}, false, nil
	}
	row, err := s.q.GetLaneCIApproval(ctx, db.GetLaneCIApprovalParams{RepoID: repoID, ReviewID: reviewID, TipSha: tip})
	if errors.Is(err, sql.ErrNoRows) {
		return Approval{}, false, nil
	}
	if err != nil {
		return Approval{}, false, err
	}
	return fromRow(row), true, nil
}

// Live reports whether reviewID's tip has an approval that stands.
func (s *Store) Live(ctx context.Context, repoID, reviewID, tip string) (bool, error) {
	a, ok, err := s.Get(ctx, repoID, reviewID, tip)
	return ok && a.Live(), err
}

// Latest is reviewID's newest approval, on any tip; ok false when it has
// none.
func (s *Store) Latest(ctx context.Context, repoID, reviewID string) (Approval, bool, error) {
	if s == nil {
		return Approval{}, false, nil
	}
	row, err := s.q.LatestLaneCIApproval(ctx, db.LatestLaneCIApprovalParams{RepoID: repoID, ReviewID: reviewID})
	if errors.Is(err, sql.ErrNoRows) {
		return Approval{}, false, nil
	}
	if err != nil {
		return Approval{}, false, err
	}
	return fromRow(row), true, nil
}

// Cancel withdraws the approval of reviewID's tip, by by. It reports
// whether one stood: a tip with none, or already cancelled, changes
// nothing.
func (s *Store) Cancel(ctx context.Context, repoID, reviewID, tip, by string) (bool, error) {
	if s == nil {
		return false, nil
	}
	n, err := s.q.CancelLaneCIApproval(ctx, db.CancelLaneCIApprovalParams{CancelledBy: by,
		CancelledAt: sql.NullTime{Time: s.now().UTC(), Valid: true}, RepoID: repoID, ReviewID: reviewID, TipSha: tip})
	return n > 0, err
}
