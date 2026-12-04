// Package automerge stores and reads the per-stack (per-branch) automerge flag.
// When enabled, the server lands the whole stack as soon as it is eligible: all
// reviews approved, CI green, and no uncovered commits. The flag is
// server-authoritative per-branch state (the branch manifest is client-side and
// per-user, so unsuitable), stored in the app database.
//
// The flag can be pinned to the review tips its user saw (expected tips):
// the automerge land then merges only those tips, and a change that moves a
// named tip or adds a review turns the flag off and records why (Disarm).
package automerge

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// Store is the per-branch automerge flag in the app database.
type Store struct {
	q  *db.Queries // reads (read pool)
	qw *db.Queries // writes (write pool)
}

// NewStore wraps one app database handle for both reads and writes. Callers
// guard on a nil *Store to mean "automerge not configured" (e.g. tests that
// don't wire a DB).
func NewStore(sqlDB *sql.DB) *Store {
	return NewStoreRW(sqlDB, sqlDB)
}

// NewStoreRW splits reads onto readDB and writes onto writeDB.
func NewStoreRW(readDB, writeDB *sql.DB) *Store {
	return &Store{q: db.New(readDB), qw: db.New(writeDB)}
}

// Enabled reports whether automerge is on for ns/name/branch. A missing row is
// not an error — it means disabled.
func (s *Store) Enabled(ctx context.Context, ns, name, branch string) (bool, error) {
	v, err := s.q.GetStackAutomerge(ctx, db.GetStackAutomergeParams{Namespace: ns, Name: name, Branch: branch})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return v != 0, nil
}

// SetEnabled turns automerge on or off for ns/name/branch with no pinned
// tips (Set).
func (s *Store) SetEnabled(ctx context.Context, ns, name, branch string, enabled bool, now time.Time) error {
	return s.Set(ctx, ns, name, branch, enabled, nil, now)
}

// Set turns automerge on or off for ns/name/branch, stamping now on the
// row. created_at is preserved across updates (only updated_at moves).
// tips pins an enabled flag to those review tips (nil lands whatever the
// tips are); turning it off drops the pin. Either way it clears a
// recorded disarm: the user has acted since.
func (s *Store) Set(ctx context.Context, ns, name, branch string, enabled bool, tips map[string]string, now time.Time) error {
	v := int64(0)
	pin := ""
	if enabled {
		v = 1
		var err error
		if pin, err = encodeTips(tips); err != nil {
			return err
		}
	}
	ts := now.UTC().Format(time.RFC3339)
	return s.qw.UpsertStackAutomerge(ctx, db.UpsertStackAutomergeParams{
		Namespace: ns, Name: name, Branch: branch, Enabled: v, CreatedAt: ts, UpdatedAt: ts, ExpectedTips: pin,
	})
}

// State is a branch's automerge flag as clients see it.
type State struct {
	Enabled bool `json:"enabled"`
	// ExpectedTips are the review tips an enabled flag is pinned to: review
	// id to full commit id. Nil when it lands whatever the tips are.
	ExpectedTips map[string]string `json:"expected_tips,omitempty"`
	// Disarm is why the server turned a pinned flag off, nil when it did
	// not (or the user has set the flag since).
	Disarm *Disarm `json:"disarmed,omitempty"`
}

// Disarm codes.
const (
	// DisarmTipMoved: a named review is at another tip.
	DisarmTipMoved = "tip_moved"
	// DisarmReviewAdded: an open review the pin does not name joined the
	// stack.
	DisarmReviewAdded = "review_added"
)

// Disarm records why the server turned a pinned automerge off.
type Disarm struct {
	// Code is DisarmTipMoved or DisarmReviewAdded.
	Code     string `json:"code"`
	ReviewID string `json:"review_id"`
	// ExpectedTip is the pinned tip, "" for an added review.
	ExpectedTip string `json:"expected_tip,omitempty"`
	// Tip is the review's tip that disarmed it.
	Tip string `json:"tip"`
	// Cause is what moved it: "push", "land" (a land restacked it) and the
	// git side's other operation causes, or "land_refused" when the
	// automerge land itself found the pin stale.
	Cause   string `json:"cause,omitempty"`
	Message string `json:"message"`
	At      string `json:"at"`
}

// ReviewTip is an open review's latest tip, as a stale-pin check reads it.
type ReviewTip struct {
	ReviewID string
	Tip      string
}

// Stale compares open reviews against a pin and returns the disarm for the
// first one, in the order given, that moved or that the pin does not name;
// nil when every one matches (or pin is nil). Cause and At are left for
// the caller.
func Stale(pin map[string]string, open []ReviewTip) *Disarm {
	if pin == nil {
		return nil
	}
	for _, r := range open {
		want, named := pin[r.ReviewID]
		switch {
		case !named:
			return &Disarm{Code: DisarmReviewAdded, ReviewID: r.ReviewID, Tip: r.Tip,
				Message: fmt.Sprintf("%s joined the stack after auto-merge was turned on", r.ReviewID)}
		case want != r.Tip:
			return &Disarm{Code: DisarmTipMoved, ReviewID: r.ReviewID, ExpectedTip: want, Tip: r.Tip,
				Message: fmt.Sprintf("%s moved from %s to %s after auto-merge was turned on", r.ReviewID, short(want), short(r.Tip))}
		}
	}
	return nil
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// State reads ns/name/branch's flag. A missing row is a disabled flag.
func (s *Store) State(ctx context.Context, ns, name, branch string) (State, error) {
	row, err := s.q.GetStackAutomergeState(ctx, db.GetStackAutomergeStateParams{Namespace: ns, Name: name, Branch: branch})
	if errors.Is(err, sql.ErrNoRows) {
		return State{}, nil
	}
	if err != nil {
		return State{}, err
	}
	st := State{Enabled: row.Enabled != 0}
	if row.ExpectedTips != "" && st.Enabled {
		if err := json.Unmarshal([]byte(row.ExpectedTips), &st.ExpectedTips); err != nil {
			return State{}, fmt.Errorf("automerge: decode expected tips: %w", err)
		}
	}
	if row.Disarm != "" && !st.Enabled {
		st.Disarm = &Disarm{}
		if err := json.Unmarshal([]byte(row.Disarm), st.Disarm); err != nil {
			return State{}, fmt.Errorf("automerge: decode disarm: %w", err)
		}
	}
	return st, nil
}

// Disarm turns ns/name/branch's automerge off and records d, but only while
// it is still on and pinned to pin: a flag the user set again since keeps
// their setting. It reports whether it turned the flag off. An empty d.At
// is set from now.
func (s *Store) Disarm(ctx context.Context, ns, name, branch string, pin map[string]string, d Disarm, now time.Time) (bool, error) {
	if pin == nil {
		return false, nil
	}
	enc, err := encodeTips(pin)
	if err != nil {
		return false, err
	}
	ts := now.UTC().Format(time.RFC3339)
	if d.At == "" {
		d.At = ts
	}
	body, err := json.Marshal(d)
	if err != nil {
		return false, err
	}
	n, err := s.qw.DisarmStackAutomerge(ctx, db.DisarmStackAutomergeParams{
		Disarm: string(body), UpdatedAt: ts, Namespace: ns, Name: name, Branch: branch, ExpectedTips: enc,
	})
	return n > 0, err
}

// encodeTips is a pin as the row stores it: "" for none, else JSON, whose
// keys encoding/json sorts, so equal pins encode equal (Disarm compares
// them as text).
func encodeTips(tips map[string]string) (string, error) {
	if tips == nil {
		return "", nil
	}
	b, err := json.Marshal(tips)
	return string(b), err
}

// ListEnabledBranches returns the branches with automerge enabled in ns/name,
// used by the CI-update trigger (which knows the repo but not necessarily the
// affected branch).
func (s *Store) ListEnabledBranches(ctx context.Context, ns, name string) ([]string, error) {
	return s.q.ListEnabledStackAutomergeBranches(ctx, db.ListEnabledStackAutomergeBranchesParams{Namespace: ns, Name: name})
}

// EnabledStack identifies one automerge-enabled branch.
type EnabledStack struct {
	Namespace string
	Name      string
	Branch    string
}

// ListAllEnabled returns every automerge-enabled (repo, branch) across all repos,
// for the periodic backstop sweep.
func (s *Store) ListAllEnabled(ctx context.Context) ([]EnabledStack, error) {
	rows, err := s.q.ListAllEnabledStackAutomerge(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]EnabledStack, 0, len(rows))
	for _, r := range rows {
		out = append(out, EnabledStack{Namespace: r.Namespace, Name: r.Name, Branch: r.Branch})
	}
	return out, nil
}
