package autorevert

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// State is where the watcher is with one red land.
type State string

const (
	// StateRetrying: the land's top failed; a re-run was asked for.
	StateRetrying State = "retrying"
	// StateSearching: the failure is confirmed; the watcher is looking for
	// the first red land, from the base before this one back.
	StateSearching State = "searching"
	// StateReverting: the land that broke the branch is known and its
	// revert is being built and landed.
	StateReverting State = "reverting"
	// StatePassed: the re-run passed; the failure was a flake.
	StatePassed State = "passed"
	// StateReverted: the watcher reverted the breaking land.
	StateReverted State = "reverted"
	// StateNotified: the watcher only told people; Data.Reason says why.
	StateNotified State = "notified"
	// StateInherited: the base before the land was already red, and the
	// row that owns that red handled it.
	StateInherited State = "inherited"
	// StateHealed: a newer commit on the branch went green before the
	// revert landed; the branch was fixed forward, so nothing was reverted.
	StateHealed State = "healed"
)

// Open reports whether the watcher still has work to do on a red in s.
func (s State) Open() bool {
	return s == StateRetrying || s == StateSearching || s == StateReverting
}

// Red is one row of land_reds: a land whose top commit turned a required
// check red on its base branch.
type Red struct {
	Namespace string
	Name      string
	// TopSHA is the land's newest commit, where the check failed.
	TopSHA string
	State  State
	// Version is the row's write count; Update compares and sets it.
	Version int64
	// RevertBranch is the watcher's revert stack while it exists.
	RevertBranch string
	Data         Data
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Data is the rest of a red's state, kept as JSON.
type Data struct {
	// LandID, BaseBranch and BaseSHA describe the red land: its land
	// operation, the branch it landed into and the commit before it.
	LandID     string `json:"land_id,omitempty"`
	BaseBranch string `json:"base_branch"`
	BaseSHA    string `json:"base_sha,omitempty"`
	// ReviewIDs are the red land's reviews, bottom first.
	ReviewIDs []string `json:"review_ids,omitempty"`
	// Required are the required check names when the red opened: every
	// commit of this red is judged against them, so a later policy change
	// can't make the commits under it read green.
	Required []string `json:"required"`
	// Asked: the re-run of Failing was asked for (AskedAt). Reasks counts
	// the times it was asked again because the re-run itself was cancelled,
	// SetupReruns the times because it failed in setup again.
	// RealFails counts, per check, its runs at TopSHA that failed after
	// setup (retryCounts).
	Asked       bool           `json:"asked,omitempty"`
	Reasks      int            `json:"reasks,omitempty"`
	SetupReruns int            `json:"setup_reruns,omitempty"`
	RealFails   map[string]int `json:"real_fails,omitempty"`
	// WaitUntil: GitHub said a workflow run was still going; nothing is
	// asked again before then.
	WaitUntil time.Time `json:"wait_until,omitzero"`
	// AskedRuns are the workflow runs already re-run for the question being
	// asked, when its checks sit in several runs and some were still going;
	// AskedSnapshot are its checks as they were at the first call. Both
	// clear once the question is fully asked.
	AskedRuns     []int64    `json:"asked_runs,omitempty"`
	AskedSnapshot []CheckRun `json:"asked_snapshot,omitempty"`
	// InFlight are the workflow runs re-run for the question whose answer
	// the red still waits on; a red that ends healed cancels them.
	InFlight []int64 `json:"in_flight,omitempty"`
	// Failing are the required checks that failed at TopSHA, with the
	// GitHub ids of the runs that failed, so a re-run's result (a new id)
	// can be told from the original. Once the re-run is asked for, they are
	// the checks it re-ran. A check whose run failed only in setup has the
	// result SetupFail.
	Failing []CheckRun `json:"failing"`
	// AskedAt is when the watcher last asked for a CI result or started
	// waiting on one (the re-run, the search, each probe); the timeout runs
	// from it.
	AskedAt time.Time `json:"asked_at,omitzero"`
	// Cursor is the commit a search is judging, Above the top of the land
	// just above it (the culprit if Cursor is green), and Path the tops of
	// the lands walked so far, newest first, ending with Above.
	Cursor string   `json:"cursor,omitempty"`
	Above  string   `json:"above,omitempty"`
	Path   []string `json:"path,omitempty"`
	// Probed is the cursor commit whose cancelled runs the watcher re-ran,
	// "" when it has not.
	Probed string `json:"probed,omitempty"`
	// CursorAsked are the cursor's checks as they were when the watcher
	// last asked for a re-run of them: its failed checks to confirm its red
	// (Confirming), or its cancelled ones for a probe. A failure with a new
	// id confirms the red; a cancelled one with a new id is asked again, at
	// most MaxReasks times (CursorReasks).
	CursorAsked  []CheckRun `json:"cursor_asked,omitempty"`
	Confirming   bool       `json:"confirming,omitempty"`
	CursorReasks int        `json:"cursor_reasks,omitempty"`
	// SetupFiles are the files the red land changes that CI setup may read
	// (cisetup.Reads), once read (SetupFilesRead): with any, its setup failures
	// count as real.
	SetupFiles     []string `json:"setup_files,omitempty"`
	SetupFilesRead bool     `json:"setup_files_read,omitempty"`
	// SearchNotified: the red land's authors were told a search started.
	SearchNotified bool `json:"search_notified,omitempty"`
	// Culprits are the tops of the lands being reverted, newest first;
	// RevertAll says the culprit's revert conflicted alone, so every land
	// on Path is reverted together.
	Culprits  []string `json:"culprits,omitempty"`
	RevertAll bool     `json:"revert_all,omitempty"`
	// RevertTip and RevertReviewIDs are the revert stack once it exists;
	// Reverted are the original reviews it reverts.
	RevertTip       string   `json:"revert_tip,omitempty"`
	RevertReviewIDs []string `json:"revert_review_ids,omitempty"`
	// Rebuilt: a revert stack a crash left short was abandoned and built
	// again under a new branch name; it happens at most once.
	Rebuilt  bool     `json:"rebuilt,omitempty"`
	Reverted []string `json:"reverted,omitempty"`
	// Reason says why a red ended without a revert (StateNotified).
	// Confirmed: its failure had been confirmed by a re-run by then.
	Reason    string `json:"reason,omitempty"`
	Confirmed bool   `json:"confirmed,omitempty"`
}

// speaks reports whether the red settles its top commit for a search
// walking past it. One that only notified before its failure was
// confirmed (CI failed in setup, gave no answer, or got stuck) judged
// nothing.
func (r Red) speaks() bool {
	return r.State != StateNotified || r.Data.Confirmed
}

// Reverted is one row of reverted_reviews.
type Reverted struct {
	ReviewID       string
	RevertReviewID string
	BaseBranch     string
	RedSHA         string
	Checks         []CheckRun
	At             time.Time
}

// Store keeps the watcher's state in the app database.
type Store struct {
	q  *db.Queries // reads
	qw *db.Queries // writes
}

// NewStoreRW reads on readDB and writes on writeDB.
func NewStoreRW(readDB, writeDB *sql.DB) *Store {
	return &Store{q: db.New(readDB), qw: db.New(writeDB)}
}

// ErrConflict is an Update whose row moved since it was read.
var ErrConflict = errors.New("autorevert: the red moved since it was read")

const stamp = time.RFC3339Nano

func fromRow(r db.LandRed) (Red, error) {
	out := Red{Namespace: r.Namespace, Name: r.Name, TopSHA: r.TopSha, State: State(r.State), Version: r.Version, RevertBranch: r.RevertBranch}
	if err := json.Unmarshal([]byte(r.Data), &out.Data); err != nil {
		return Red{}, fmt.Errorf("autorevert: decode %s/%s %s: %w", r.Namespace, r.Name, r.TopSha, err)
	}
	out.CreatedAt, _ = time.Parse(stamp, r.CreatedAt)
	out.UpdatedAt, _ = time.Parse(stamp, r.UpdatedAt)
	return out, nil
}

// Get reads the red for one land top; found is false without one.
func (s *Store) Get(ctx context.Context, ns, name, topSHA string) (Red, bool, error) {
	row, err := s.q.GetLandRed(ctx, db.GetLandRedParams{Namespace: ns, Name: name, TopSha: topSHA})
	if errors.Is(err, sql.ErrNoRows) {
		return Red{}, false, nil
	}
	if err != nil {
		return Red{}, false, err
	}
	r, err := fromRow(row)
	return r, err == nil, err
}

// Claim records that red (the land top topSHA) judged sha: its own top,
// and every commit its search looked at. A claimed commit never opens a
// red of its own, so a commit a search walked past or probed can't be
// reverted a second time by a later check event on it.
func (s *Store) Claim(ctx context.Context, ns, name, sha, topSHA string) error {
	if sha == "" {
		return nil
	}
	return s.qw.ClaimLandRedCommit(ctx, db.ClaimLandRedCommitParams{Namespace: ns, Name: name, SHA: sha, TopSha: topSHA})
}

// Claimed reports whether any red, open or finished, judged sha.
func (s *Store) Claimed(ctx context.Context, ns, name, sha string) (bool, error) {
	n, err := s.q.CountLandRedCommit(ctx, db.CountLandRedCommitParams{Namespace: ns, Name: name, SHA: sha})
	return n > 0, err
}

// Create inserts r at version 1. created is false when a row for the same
// land top already exists: another trigger got there first, and it owns
// the red.
func (s *Store) Create(ctx context.Context, r Red, now time.Time) (created bool, err error) {
	body, err := json.Marshal(r.Data)
	if err != nil {
		return false, err
	}
	ts := now.UTC().Format(stamp)
	n, err := s.qw.InsertLandRed(ctx, db.InsertLandRedParams{
		Namespace: r.Namespace, Name: r.Name, TopSha: r.TopSHA, State: string(r.State),
		RevertBranch: r.RevertBranch, Data: string(body), CreatedAt: ts, UpdatedAt: ts,
	})
	return n == 1, err
}

// Update writes r over the row at r.Version and returns it at its new
// version. ErrConflict means another writer moved the row first: the
// caller lost the race and must not act on its decision.
func (s *Store) Update(ctx context.Context, r Red, now time.Time) (Red, error) {
	body, err := json.Marshal(r.Data)
	if err != nil {
		return Red{}, err
	}
	n, err := s.qw.UpdateLandRed(ctx, db.UpdateLandRedParams{
		State: string(r.State), RevertBranch: r.RevertBranch, Data: string(body), UpdatedAt: now.UTC().Format(stamp),
		Namespace: r.Namespace, Name: r.Name, TopSha: r.TopSHA, Version: r.Version,
	})
	if err != nil {
		return Red{}, err
	}
	if n != 1 {
		return Red{}, ErrConflict
	}
	r.Version++
	r.UpdatedAt = now
	return r, nil
}

func fromRows(rows []db.LandRed) ([]Red, error) {
	out := make([]Red, 0, len(rows))
	for _, row := range rows {
		r, err := fromRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// ListOpen is every red the watcher still works on, across repos.
func (s *Store) ListOpen(ctx context.Context) ([]Red, error) {
	rows, err := s.q.ListOpenLandReds(ctx)
	if err != nil {
		return nil, err
	}
	return fromRows(rows)
}

// ListOpenForRepo is ListOpen for one repo.
func (s *Store) ListOpenForRepo(ctx context.Context, ns, name string) ([]Red, error) {
	rows, err := s.q.ListOpenLandRedsForRepo(ctx, db.ListOpenLandRedsForRepoParams{Namespace: ns, Name: name})
	if err != nil {
		return nil, err
	}
	return fromRows(rows)
}

// ByRevertBranch is the red that is reverting through branch right now
// (state reverting), for the land gate; found is false when none is.
func (s *Store) ByRevertBranch(ctx context.Context, ns, name, branch string) (Red, bool, error) {
	if branch == "" {
		return Red{}, false, nil
	}
	row, err := s.q.GetLandRedByRevertBranch(ctx, db.GetLandRedByRevertBranchParams{Namespace: ns, Name: name, RevertBranch: branch})
	if errors.Is(err, sql.ErrNoRows) {
		return Red{}, false, nil
	}
	if err != nil {
		return Red{}, false, err
	}
	r, err := fromRow(row)
	return r, err == nil, err
}

// MarkReverted records that the watcher reverted a landed review.
func (s *Store) MarkReverted(ctx context.Context, ns, name string, r Reverted) error {
	checks, err := json.Marshal(r.Checks)
	if err != nil {
		return err
	}
	return s.qw.UpsertRevertedReview(ctx, db.UpsertRevertedReviewParams{
		Namespace: ns, Name: name, ReviewID: r.ReviewID, RevertReviewID: r.RevertReviewID,
		BaseBranch: r.BaseBranch, RedSha: r.RedSHA, Checks: string(checks), RevertedAt: r.At.UTC().Format(stamp),
	})
}

// RevertedBy lists the reviews the watcher reverted with any of the
// revert reviews revertIDs.
func (s *Store) RevertedBy(ctx context.Context, ns, name string, revertIDs []string) ([]string, error) {
	if len(revertIDs) == 0 {
		return nil, nil
	}
	return s.q.ListRevertedByRevertReviews(ctx, db.ListRevertedByRevertReviewsParams{Namespace: ns, Name: name, RevertReviewIds: revertIDs})
}

// RevertedReview is how the watcher reverted reviewID; found is false when
// it did not.
func (s *Store) RevertedReview(ctx context.Context, ns, name, reviewID string) (Reverted, bool, error) {
	if s == nil {
		return Reverted{}, false, nil
	}
	row, err := s.q.GetRevertedReview(ctx, db.GetRevertedReviewParams{Namespace: ns, Name: name, ReviewID: reviewID})
	if errors.Is(err, sql.ErrNoRows) {
		return Reverted{}, false, nil
	}
	if err != nil {
		return Reverted{}, false, err
	}
	out := Reverted{ReviewID: row.ReviewID, RevertReviewID: row.RevertReviewID, BaseBranch: row.BaseBranch, RedSHA: row.RedSha}
	if err := json.Unmarshal([]byte(row.Checks), &out.Checks); err != nil {
		return Reverted{}, false, err
	}
	out.At, _ = time.Parse(stamp, row.RevertedAt)
	return out, true, nil
}
