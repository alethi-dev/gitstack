// Package pushpolicy keeps the push(p) evaluations of a repo's ref
// updates (docs/design/2026-12-05-policy-star-checks.md, decisions 2, 14
// and 16, and the push(p) section). Every ref update that is not a
// stack's review branch (the base branch after a land or a direct push, a
// tag, another branch) is queued as one row while the operation that
// moved it publishes its BranchesMoved (Queue.RefsMoved), before anything
// runs; httpapi's push-policy job claims the rows, runs the base branch's
// push(p) on each, requests the checks it returns and records the outcome
// here (Store.Finish).
//
// A ref's newest evaluated row is its policy-broken state (Store.Latest):
// a push(p) that failed starts nothing and makes the ref "policy broken"
// until a later update evaluates cleanly. The auto-revert watcher reads a
// land's checks with on_fail = "revert" from the base branch's row for
// the land's commit (Store.RevertChecks).
package pushpolicy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Evaluation states.
const (
	// StatePending: queued, not yet evaluated.
	StatePending = "pending"
	// StateDone: push(p) ran; Checks are what it asked for.
	StateDone = "done"
	// StateBroken: push(p) failed to compile or run; nothing was asked
	// for, and the ref shows "policy broken".
	StateBroken = "broken"
	// StateSuperseded: a newer update of the same ref was evaluated
	// first, so this one asked for nothing.
	StateSuperseded = "superseded"
	// StateSkipped: there was nothing to run it for (the repo is gone
	// or archived, or its update could not be read for good).
	StateSkipped = "skipped"
)

// Causes of an update (Evaluation.Cause).
const (
	CausePush = "push"
	CauseLand = "land"
)

// Check is one check a push(p) evaluation asked for.
type Check struct {
	Name string `json:"name"`
	// Builder is the check's by=, "" for the repo's only builder.
	Builder string `json:"builder,omitempty"`
	// BuilderID is the integration the request went to; "" when no
	// builder could take it (Problem says why).
	BuilderID string `json:"builder_id,omitempty"`
	// OnFail is the check's on_fail= (policyscript.OnFailRevert).
	OnFail string `json:"on_fail,omitempty"`
	// Request is the check request that asked for it, "" when none was
	// sent.
	Request string `json:"request,omitempty"`
	// Problem is why no request was sent: no builder of that name, or
	// the builder refused it.
	Problem string `json:"problem,omitempty"`
}

// Broken is why a push(p) evaluation failed.
type Broken struct {
	// Error is the script's error, as policyscript.Error renders it.
	Error string
	// Pos is "line:col" in policyscript.Path, "" when the failure has no
	// place in the file; Line is that line's text.
	Pos  string
	Line string
}

// LineNumber is the failing line's number, 0 when Pos names none.
func (b Broken) LineNumber() int {
	line, _, _ := strings.Cut(b.Pos, ":")
	n := 0
	for _, c := range line {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// Evaluation is one queued or evaluated ref update.
type Evaluation struct {
	ID     string
	RepoID string
	// Ref is the full ref name ("refs/heads/main", "refs/tags/v1").
	Ref string
	// Kind is policyscript.PushBase, PushBranch or PushTag.
	Kind  string
	Cause string
	// Before is the ref's old commit, "" for a created ref.
	Before string
	// SHA is the ref's new object as pushed (a tag object for an
	// annotated tag); Commit is the commit it names, filled when
	// evaluated.
	SHA    string
	Commit string
	// Actor is who moved the ref (a user's ULID, "server", an
	// integration actor); Agent: with an agent's token.
	Actor string
	Agent bool
	State string
	// Checks are what push(p) asked for (StateDone).
	Checks []Check
	// Broken is why push(p) failed (StateBroken).
	Broken Broken
	// PolicySHA is the commit whose policy.star ran, "" for none.
	PolicySHA string
	// ReviewID is, for a broken evaluation, the review that landed the
	// script that broke, "" when no review did or it is not known.
	ReviewID  string
	Attempt   int
	CreatedAt time.Time
}

func fromRow(r db.PushEvaluation) Evaluation {
	e := Evaluation{ID: r.ID, RepoID: r.RepoID, Ref: r.Ref, Kind: r.Kind, Cause: r.Cause, Before: r.BeforeSHA, SHA: r.SHA,
		Commit: r.CommitSHA, Actor: r.Actor, Agent: r.Agent, State: r.State,
		Broken: Broken{Error: r.Error, Pos: r.ErrorPos, Line: r.ErrorLine}, PolicySHA: r.PolicySHA, ReviewID: r.ReviewID,
		Attempt: int(r.Attempt), CreatedAt: r.CreatedAt}
	// A list this server wrote; one it cannot read lists nothing.
	_ = json.Unmarshal([]byte(r.ChecksJSON), &e.Checks)
	return e
}

func fromRows(rows []db.PushEvaluation) []Evaluation {
	out := make([]Evaluation, 0, len(rows))
	for _, r := range rows {
		out = append(out, fromRow(r))
	}
	return out
}

// RevertChecks are the names of the checks the evaluation asked for with
// on_fail = "revert".
func (e Evaluation) RevertChecks() []string {
	var out []string
	for _, c := range e.Checks {
		if c.OnFail == policyscript.OnFailRevert {
			out = append(out, c.Name)
		}
	}
	return out
}

// Store keeps the evaluations on the app database.
type Store struct {
	q, qw *db.Queries
	now   func() time.Time
}

// NewStore binds the store to the app database's read and write pools.
func NewStore(readDB, writeDB *sql.DB) *Store {
	return &Store{q: db.New(readDB), qw: db.New(writeDB), now: time.Now}
}

// WithClock sets the store's clock, for tests.
func (s *Store) WithClock(now func() time.Time) *Store { s.now = now; return s }

// Enqueue queues e (its RepoID, Ref, Kind, SHA, and Cause, Before, Actor
// and Agent) as pending, due now, with a new id, and returns it.
func (s *Store) Enqueue(ctx context.Context, e Evaluation) (Evaluation, error) {
	if e.RepoID == "" || e.Ref == "" || e.SHA == "" || e.Kind == "" {
		return Evaluation{}, errors.New("pushpolicy: enqueue needs a repo, ref, kind and commit")
	}
	if e.Cause == "" {
		e.Cause = CausePush
	}
	id, err := ulid.New()
	if err != nil {
		return Evaluation{}, err
	}
	now := s.now().UTC()
	e.ID, e.State, e.CreatedAt = id, StatePending, now
	err = s.qw.InsertPushEvaluation(ctx, db.InsertPushEvaluationParams{ID: id, RepoID: e.RepoID, Ref: e.Ref, Kind: e.Kind,
		Cause: e.Cause, BeforeSHA: e.Before, SHA: e.SHA, Actor: e.Actor, Agent: e.Agent, Now: now})
	return e, err
}

// Lease is how long a claimed evaluation is held before another server
// may take it.
const Lease = 2 * time.Minute

// Claim takes up to max due evaluations, oldest first, for Lease.
func (s *Store) Claim(ctx context.Context, max int) ([]Evaluation, error) {
	now := s.now().UTC()
	rows, err := s.qw.ClaimPushEvaluations(ctx, db.ClaimPushEvaluationsParams{LeaseUntil: now.Add(Lease), Now: now, MaxRows: int32(max)})
	if err != nil {
		return nil, err
	}
	return fromRows(rows), nil
}

// Finish records e's outcome: its State, Commit, Checks, Broken,
// PolicySHA and ReviewID.
func (s *Store) Finish(ctx context.Context, e Evaluation) error {
	checks := e.Checks
	if checks == nil {
		checks = []Check{}
	}
	b, err := json.Marshal(checks)
	if err != nil {
		return err
	}
	return s.qw.FinishPushEvaluation(ctx, db.FinishPushEvaluationParams{ID: e.ID, State: e.State, CommitSHA: e.Commit,
		ChecksJSON: string(b), Error: e.Broken.Error, ErrorPos: e.Broken.Pos, ErrorLine: e.Broken.Line, PolicySHA: e.PolicySHA,
		ReviewID: e.ReviewID, Now: s.now().UTC()})
}

// MaxAttempts bounds the tries of one evaluation that cannot run; 30
// seconds doubling is about an hour.
const MaxAttempts = 8

// Retry puts e back for later, after a failure that may clear (git or
// the evaluator unavailable), or skips it for good once it has been
// tried MaxAttempts times.
func (s *Store) Retry(ctx context.Context, e Evaluation, cause error) error {
	backoff := 30 * time.Second << min(e.Attempt, MaxAttempts)
	now := s.now().UTC()
	msg := ""
	if cause != nil {
		msg = cause.Error()
	}
	return s.qw.RetryPushEvaluation(ctx, db.RetryPushEvaluationParams{ID: e.ID, Final: e.Attempt >= MaxAttempts,
		NextAt: now.Add(backoff), LastError: msg, Now: now})
}

// NewerEvaluated reports whether a newer update of e's ref than e was
// already evaluated.
func (s *Store) NewerEvaluated(ctx context.Context, e Evaluation) (bool, error) {
	return s.qw.NewerPushEvaluated(ctx, db.NewerPushEvaluatedParams{RepoID: e.RepoID, Ref: e.Ref, CreatedAt: e.CreatedAt, ID: e.ID})
}

// Latest is ref's newest evaluated update in repoID; false when none was.
func (s *Store) Latest(ctx context.Context, repoID, ref string) (Evaluation, bool, error) {
	rows, err := s.q.LatestPushEvaluation(ctx, db.LatestPushEvaluationParams{RepoID: repoID, Ref: ref})
	if err != nil || len(rows) == 0 {
		return Evaluation{}, false, err
	}
	return fromRow(rows[0]), true, nil
}

// Superseded is ref's newest update to sha in repoID that was superseded
// (StateSuperseded): it asked for nothing. False when there is none.
func (s *Store) Superseded(ctx context.Context, repoID, ref, sha string) (Evaluation, bool, error) {
	rows, err := s.q.SupersededPushEvaluation(ctx, db.SupersededPushEvaluationParams{RepoID: repoID, Ref: ref, SHA: sha})
	if err != nil || len(rows) == 0 {
		return Evaluation{}, false, err
	}
	return fromRow(rows[0]), true, nil
}

// ForCommit is the evaluated updates that moved a ref of repoID to the
// commit sha, newest first.
func (s *Store) ForCommit(ctx context.Context, repoID, sha string) ([]Evaluation, error) {
	rows, err := s.q.PushEvaluationsForCommit(ctx, db.PushEvaluationsForCommitParams{RepoID: repoID, CommitSHA: sha})
	if err != nil {
		return nil, err
	}
	return fromRows(rows), nil
}

// BrokenBases is, of repoIDs, the repos whose base branch's newest
// evaluated update is broken, by repo id: one read for a page of repos.
func (s *Store) BrokenBases(ctx context.Context, repoIDs []string) (map[string]Evaluation, error) {
	out := map[string]Evaluation{}
	if len(repoIDs) == 0 {
		return out, nil
	}
	rows, err := s.q.LatestBasePushEvaluations(ctx, db.TextList(repoIDs))
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.State == StateBroken {
			out[r.RepoID] = fromRow(r)
		}
	}
	return out, nil
}

// RevertChecks are the checks with on_fail = "revert" that push(p) asked
// for when ref (a full ref name) moved to the commit sha in repoID, and
// whether that evaluation was broken. found is false when no evaluation
// of ref at sha has finished yet.
func (s *Store) RevertChecks(ctx context.Context, repoID, ref, sha string) (names []string, broken, found bool, err error) {
	evs, err := s.ForCommit(ctx, repoID, sha)
	if err != nil {
		return nil, false, false, err
	}
	for _, e := range evs {
		if e.Ref != ref {
			continue
		}
		return e.RevertChecks(), e.State == StateBroken, true, nil
	}
	return nil, false, false, nil
}

// BaseBroken reports whether rec's base branch shows "policy broken" now:
// its newest evaluated update failed.
func (s *Store) BaseBroken(ctx context.Context, repoID, baseRef string) (bool, error) {
	e, ok, err := s.Latest(ctx, repoID, baseRef)
	return ok && e.State == StateBroken, err
}

// Queue turns a ref move into queued evaluations. It runs while the
// operation that moved the refs may still hold the repo's lock, so it
// only writes rows; a job evaluates them.
type Queue struct {
	Store *Store
	// Wake, when set, is told a row was queued, so the job runs now
	// rather than at its next interval.
	Wake func()
}

const zeroCommit = "0000000000000000000000000000000000000000"

// Updates are the evaluations e asks for in rec: the base branch after a
// land or a direct push, every other branch a push moved that is not a
// stack's branch, and every tag a push created. A deleted ref, a lane and
// the server's other moves (restacks, reverts, repairs, pulls) ask for
// none.
func Updates(rec registry.Repo, e gitserver.BranchesMoved) []Evaluation {
	if e.Cause != gitserver.CausePush && e.Cause != gitserver.CauseLand {
		return nil
	}
	cause := CausePush
	if e.Cause == gitserver.CauseLand {
		cause = CauseLand
	}
	base := rec.BaseBranch()
	var out []Evaluation
	for _, m := range e.Moves {
		if m.New == "" || m.New == zeroCommit {
			continue
		}
		kind := policyscript.PushBranch
		switch {
		case m.Branch == base:
			kind = policyscript.PushBase
		case e.Cause == gitserver.CauseLand || e.StackPush:
			// A land moves its stack's branch too, and a stack push's
			// branch builds through its reviews.
			continue
		}
		before := m.Old
		if before == zeroCommit {
			before = ""
		}
		out = append(out, Evaluation{RepoID: rec.ID, Ref: "refs/heads/" + m.Branch, Kind: kind, Cause: cause,
			Before: before, SHA: m.New, Actor: e.ActorULID, Agent: e.ActorAgent})
	}
	for _, t := range e.Tags {
		// A tag never moves; one created asks for its checks once, and a
		// deleted one for none.
		if t.Old != "" || t.New == "" {
			continue
		}
		out = append(out, Evaluation{RepoID: rec.ID, Ref: "refs/tags/" + t.Name, Kind: policyscript.PushTag, Cause: cause,
			SHA: t.New, Actor: e.ActorULID, Agent: e.ActorAgent})
	}
	return out
}

// RefsMoved queues e's updates (Updates) for rec. Best effort: a failed
// write is logged, and that update runs no push(p).
func (q *Queue) RefsMoved(ctx context.Context, rec registry.Repo, e gitserver.BranchesMoved) {
	if q == nil || q.Store == nil || rec.ID == "" || rec.Archived() {
		return
	}
	queued := false
	for _, u := range Updates(rec, e) {
		if _, err := q.Store.Enqueue(ctx, u); err != nil {
			log.WarnContext(ctx, "push policy: queue an update", "repo", rec.QualifiedName(), "ref", u.Ref, "err", err)
			continue
		}
		queued = true
	}
	if queued && q.Wake != nil {
		q.Wake()
	}
}

// String names the evaluation in logs.
func (e Evaluation) String() string {
	return fmt.Sprintf("%s %s@%s", e.Kind, e.Ref, e.SHA)
}
