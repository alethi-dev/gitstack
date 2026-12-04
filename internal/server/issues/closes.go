package issues

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Closing on land (docs/design/2026-11-24-issue-trackers.md): when a stack
// completes (no open review, at least one landed), core writes one
// issue_closes row per link the stack has not closed yet, and the
// issue-close cluster job delivers them, as ci-deliver delivers build
// requests. A failed close backs off and tries again for a day; a tracker
// that refuses the integration's credentials marks it broken, and its
// closes fail for good. A fully abandoned stack closes nothing; a revert
// reopens nothing.

// States of a close.
const (
	ClosePending = "pending"
	CloseDone    = "done"
	CloseFailed  = "failed"
)

// CloseLifetime is how long a close is tried before it fails for good.
const CloseLifetime = 24 * time.Hour

// closeLease is how long a claimed close is held by the server sending it.
const closeLease = 2 * time.Minute

// closeTimeout bounds one call to a tracker's Close or Link.
const closeTimeout = 30 * time.Second

// closeBatch caps the closes one pass claims.
const closeBatch = 20

// StackReads is what a stack's completion reads of its reviews (the git
// side's gitserver.ReviewReads).
type StackReads interface {
	Manifest(ctx context.Context, repo gitserver.RepoID, branch string) (*manifest.Manifest, error)
	ListReviews(ctx context.Context, repo gitserver.RepoID, filter store.Filter) ([]gitserver.ReviewRecord, error)
}

// closeDeps is what completion and the close job need beyond the links.
type closeDeps struct {
	reviews StackReads
	// repoByID is the registered repo with the stable id.
	repoByID func(ctx context.Context, id string) (*registry.Repo, bool)
	wake     chan struct{}
}

// WithCloses wires what a stack's completion reads (its reviews) and what
// the close job reads (the repo of each close).
func (s *Service) WithCloses(reviews StackReads, repoByID func(ctx context.Context, id string) (*registry.Repo, bool)) *Service {
	s.closes = closeDeps{reviews: reviews, repoByID: repoByID, wake: make(chan struct{}, 1)}
	return s
}

// The calls issue_closes queues, its op: a completed stack's close, and
// the Link call a connect.LinkDeliverer is owed for each new link (with no
// completion, and the connect.Stack as its done_json). Both deliver
// through the issue-close job with the same retries, and go with their
// link when a push drops the reference.
const (
	OpClose = "close"
	OpLink  = "link"
)

// queueLink queues the Link call src is owed for the stack on branch
// newly naming key, when src hears of links (connect.LinkDeliverer).
func (s *Service) queueLink(ctx context.Context, rec registry.Repo, src Source, branch, key string, by Pusher) error {
	if d, ok := src.Tracker.(connect.LinkDeliverer); !ok || !d.DeliversLinks() {
		return nil
	}
	body, err := json.Marshal(connect.Stack{Branch: branch, ReviewID: by.ReviewID})
	if err != nil {
		return err
	}
	id, err := ulid.New()
	if err != nil {
		return err
	}
	now := s.now().UTC()
	n, err := s.qw.InsertIssueClose(ctx, db.InsertIssueCloseParams{
		ID: id, RepoID: rec.ID, Branch: branch, IntegrationID: src.In.ID, IssueKey: key,
		Op: OpLink, DoneJSON: string(body), Now: now, ExpiresAt: now.Add(CloseLifetime),
	})
	if err == nil && n > 0 {
		s.Wake()
	}
	return err
}

// Close is one queued call (an issue_closes row): a close, or a Link
// call when Link is set (op OpLink).
type Close struct {
	ID            string
	RepoID        string
	Branch        string
	IntegrationID string
	Key           string
	// Completion is the stack's landed reviews, "R3,R4".
	Completion string
	Done       connect.Done
	// Op is OpClose or OpLink; Link is Op == OpLink, a queued Link call
	// to Stack rather than a close.
	Op        string
	Link      bool
	Stack     connect.Stack
	State     string
	Attempt   int
	NextAt    time.Time
	LastError string
}

func closeFromRow(r db.IssueClose) Close {
	c := Close{ID: r.ID, RepoID: r.RepoID, Branch: r.Branch, IntegrationID: r.IntegrationID, Key: r.IssueKey,
		Completion: r.Completion, State: r.State, Attempt: int(r.Attempt), NextAt: r.NextAt, LastError: r.LastError}
	c.Op = r.Op
	if c.Link = r.Op == OpLink; c.Link {
		_ = json.Unmarshal([]byte(r.DoneJSON), &c.Stack)
		return c
	}
	_ = json.Unmarshal([]byte(r.DoneJSON), &c.Done)
	return c
}

// StackCompleted queues the closes the stack on branch owes once it is
// complete: every review of its current stack landed or abandoned, and at
// least one landed. completed is the reviews the land or abandon that
// calls it just closed which held a manifest row when it started; by is
// who ran it. It never fires while an open review of the stack remains,
// nor for a stack abandoned wholesale. Failures are logged: the land or
// abandon has committed by the time it runs.
//
// "Current stack" is the reviews listed in the branch's manifest plus
// completed. Review records persist forever, so a branch name reused for
// a second stack would otherwise inherit the first stack's landed reviews
// (closing issues a wholly abandoned second stack never shipped) or be
// wedged by a stray open review from a past incarnation (one whose row a
// push dropped). The open check is scoped to the manifest rows, and a
// stray is never in completed, so closing one cannot pull its old stack's
// landed reviews in. A partial land drops the landed rows from the
// manifest (a whole-stack land keeps them), so the landed set is grown
// from the rows and completed to a fixed point: a landed record joins when
// it is already a member or any review in its UppersAtLand (the open
// reviews above it when it landed) is a member. That chains a stack's
// earlier lands to the reviews still in (or just leaving) the manifest
// without pulling in a past incarnation's reviews. The one remaining gap
// is conservative: a landed review whose stack-mates were all later
// abandoned and replaced by reviews created after it landed has no link
// to the current stack, so it is missing from the back-reference, and if
// no landed review is linked nothing is closed (the issue stays open
// rather than closing on the wrong evidence).
//
// The closes are rows, one per link and set of landed reviews, so a land
// and an abandon racing to complete one stack queue each close once.
func (s *Service) StackCompleted(ctx context.Context, rec registry.Repo, branch string, completed []string, by connect.Actor) {
	if s == nil || s.closes.reviews == nil || branch == "" {
		return
	}
	links, err := s.q.ListStackIssueLinks(ctx, db.ListStackIssueLinksParams{RepoID: rec.ID, Branch: branch})
	if err != nil {
		log.WarnContext(ctx, "issues: read a stack's links", "repo", rec.QualifiedName(), "branch", branch, "err", err)
		return
	}
	if len(links) == 0 {
		return
	}
	landed, ok := s.completedStack(ctx, rec, branch, completed)
	if !ok {
		return
	}
	done := connect.Done{Branch: branch, By: connect.Actor{Handle: by.Handle, ULID: by.ULID}}
	ids := make([]string, len(landed))
	for i, r := range landed {
		done.Landed = append(done.Landed, connect.LandedReview{ReviewID: r.ReviewID, CommitSHA: r.LandedCommitSHA})
		ids[i] = r.ReviewID
	}
	body, err := json.Marshal(done)
	if err != nil {
		return
	}
	now := s.now().UTC()
	queued := false
	for _, l := range links {
		id, err := ulid.New()
		if err != nil {
			return
		}
		n, err := s.qw.InsertIssueClose(ctx, db.InsertIssueCloseParams{
			ID: id, RepoID: rec.ID, Branch: branch, IntegrationID: l.IntegrationID, IssueKey: l.IssueKey,
			Op: OpClose, Completion: strings.Join(ids, ","), DoneJSON: string(body), Now: now, ExpiresAt: now.Add(CloseLifetime),
		})
		if err != nil {
			log.WarnContext(ctx, "issues: queue a close", "repo", rec.QualifiedName(), "branch", branch, "issue", l.IssueKey, "err", err)
			continue
		}
		queued = queued || n > 0
	}
	if queued {
		s.Wake()
	}
}

// completedStack is the landed reviews of the stack on branch in land
// order, when the stack is complete; false while a review of it is open
// or when none of it landed.
func (s *Service) completedStack(ctx context.Context, rec registry.Repo, branch string, completed []string) ([]*store.Review, bool) {
	repo := rec.RepoID()
	repoQual := rec.QualifiedName()
	m, err := s.closes.reviews.Manifest(ctx, repo, branch)
	if err != nil {
		log.WarnContext(ctx, "issues: read the stack's manifest", "branch", branch, "err", err)
		return nil, false
	}
	rows := map[string]struct{}{}
	if m != nil {
		for _, row := range m.Reviews {
			rows[row.ReviewID] = struct{}{}
		}
	}
	open, err := s.closes.reviews.ListReviews(ctx, repo, store.Filter{Repo: repoQual, Branch: branch, Status: store.StatusOpen})
	if err != nil {
		log.WarnContext(ctx, "issues: list open reviews", "branch", branch, "err", err)
		return nil, false
	}
	for _, r := range open {
		if _, ok := rows[r.Review.ReviewID]; ok {
			return nil, false // the stack is not complete yet
		}
	}
	allLanded, err := s.closes.reviews.ListReviews(ctx, repo, store.Filter{Repo: repoQual, Branch: branch, Status: store.StatusLanded})
	if err != nil {
		log.WarnContext(ctx, "issues: list landed reviews", "branch", branch, "err", err)
		return nil, false
	}
	member := make(map[string]bool, len(rows)+len(completed))
	for id := range rows {
		member[id] = true
	}
	for _, id := range completed {
		member[id] = true
	}
	isMember := func(id string) bool { return member[id] }
	var landed []*store.Review
	taken := make([]bool, len(allLanded))
	for grew := true; grew; {
		grew = false
		for i := range allLanded {
			r := &allLanded[i].Review
			if taken[i] || !(member[r.ReviewID] || slices.ContainsFunc(r.UppersAtLand, isMember)) {
				continue
			}
			taken[i], member[r.ReviewID], grew = true, true, true
			landed = append(landed, r)
		}
	}
	if len(landed) == 0 {
		return nil, false // nothing of this stack shipped: leave the issues open
	}
	// Landed records keep the position they held when they landed
	// (incremental lands all freeze at 1), so LandedAt is the primary key;
	// position then number break same-second ties.
	sort.Slice(landed, func(i, j int) bool {
		if landed[i].LandedAt != landed[j].LandedAt {
			return landed[i].LandedAt < landed[j].LandedAt
		}
		if landed[i].PositionInStack != landed[j].PositionInStack {
			return landed[i].PositionInStack < landed[j].PositionInStack
		}
		return reviewNum(landed[i].ReviewID) < reviewNum(landed[j].ReviewID)
	})
	return landed, true
}

// reviewNum is the number of a review id R<n>; malformed ids sort first.
func reviewNum(id string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "R"))
	return n
}

// Wake runs the close job now, on this server when it holds the job.
func (s *Service) Wake() {
	if s == nil || s.closes.wake == nil {
		return
	}
	select {
	case s.closes.wake <- struct{}{}:
	default:
	}
}

// StartCloses runs the job that delivers queued closes on one server of
// the cluster, every 10 seconds and whenever this process queues one.
// No-op until WithCloses.
func (s *Service) StartCloses(ctx context.Context, runner jobs.Runner) {
	if s == nil || s.closes.repoByID == nil || runner == nil {
		return
	}
	runner.Start(ctx, jobs.Job{
		Name: "issue-close", Scope: jobs.Cluster, Interval: 10 * time.Second, Wake: s.closes.wake,
		Run: func(ctx context.Context) { s.DeliverDue(ctx) },
	})
}

// DeliverDue sends every due close it can claim.
func (s *Service) DeliverDue(ctx context.Context) {
	for {
		now := s.now().UTC()
		rows, err := s.qw.ClaimIssueCloses(ctx, db.ClaimIssueClosesParams{LeaseUntil: now.Add(closeLease), Now: now, MaxRows: closeBatch})
		if err != nil {
			log.WarnContext(ctx, "issues: claim closes", "err", err)
			return
		}
		for _, r := range rows {
			s.deliver(ctx, closeFromRow(r))
		}
		if len(rows) < closeBatch {
			return
		}
	}
}

// deliver sends one claimed close to its tracker and records the outcome.
func (s *Service) deliver(ctx context.Context, c Close) {
	in, ok, err := s.ints.Get(ctx, c.IntegrationID)
	if err != nil {
		s.retry(ctx, c, err, false)
		return
	}
	if !ok {
		s.retry(ctx, c, errors.New("the tracker was removed"), true)
		return
	}
	t, hasTracker := s.trackers.Get(in.Kind)
	rec, hasRepo := s.closes.repoByID(ctx, c.RepoID)
	switch {
	case !hasTracker || !hasRepo:
		s.retry(ctx, c, errors.New("the tracker's kind or repo is gone"), true)
		return
	case in.Status == integrations.StatusBroken:
		// A tracker turned off (StatusOff) still takes the closes its
		// links owe: its issues are kept, and show closed by the stack
		// once it is turned on again.
		s.retry(ctx, c, errors.New("the tracker is broken: "+in.StatusDetail), true)
		return
	}
	cctx, cancel := context.WithTimeout(ctx, closeTimeout)
	if c.Link {
		err = t.Link(cctx, connectIntegration(*rec, in), c.Key, c.Stack)
	} else {
		err = t.Close(cctx, connectIntegration(*rec, in), c.Key, c.Done)
	}
	cancel()
	if err != nil {
		var ce *connect.Error
		broken := errors.As(err, &ce) && ce.Broken
		// A tracker with no such issue will not have one on a retry.
		final := broken || errors.Is(err, connect.ErrNoIssue)
		if broken && in.Status != integrations.StatusBroken {
			if serr := s.ints.SetStatus(ctx, in.ID, integrations.StatusBroken, ce.Message); serr != nil {
				log.WarnContext(ctx, "issues: mark a tracker broken", "integration", in.ID, "err", serr)
			}
		}
		log.WarnContext(ctx, "issues: deliver to a tracker", "repo", rec.QualifiedName(), "integration", in.ID,
			"issue", c.Key, "link", c.Link, "attempt", c.Attempt, "err", err)
		s.retry(ctx, c, err, final)
		return
	}
	now := s.now().UTC()
	if err := s.qw.FinishIssueClose(ctx, db.FinishIssueCloseParams{ID: c.ID, Now: now}); err != nil {
		log.WarnContext(ctx, "issues: record a close", "close", c.ID, "err", err)
	}
	if c.Link {
		return
	}
	if err := s.qw.MarkIssueLinkClosed(ctx, db.MarkIssueLinkClosedParams{
		RepoID: c.RepoID, Branch: c.Branch, IntegrationID: c.IntegrationID, IssueKey: c.Key, ClosedAt: now.Format(time.RFC3339),
	}); err != nil {
		log.WarnContext(ctx, "issues: mark a link closed", "close", c.ID, "err", err)
	}
}

// retry records a failed close: due again after the CI queue's backoff,
// or failed for good when final or past its lifetime.
func (s *Service) retry(ctx context.Context, c Close, cause error, final bool) {
	now := s.now().UTC()
	if err := s.qw.RetryIssueClose(ctx, db.RetryIssueCloseParams{ID: c.ID, Final: final,
		NextAt: now.Add(cirequests.Backoff(c.Attempt)), LastError: cause.Error(), Now: now}); err != nil {
		log.WarnContext(ctx, "issues: record a failed close", "close", c.ID, "err", err)
	}
}

// RepoCloses is the repo's newest closes, at most n.
func (s *Service) RepoCloses(ctx context.Context, repoID string, n int) ([]Close, error) {
	rows, err := s.q.ListIssueClosesForRepo(ctx, db.ListIssueClosesForRepoParams{RepoID: repoID, Limit: int32(n)})
	if err != nil {
		return nil, err
	}
	out := make([]Close, len(rows))
	for i, r := range rows {
		out[i] = closeFromRow(r)
	}
	return out, nil
}
