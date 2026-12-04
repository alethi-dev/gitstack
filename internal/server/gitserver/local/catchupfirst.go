package local

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/repos/gitfile"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Catch-up first (docs/design/2026-10-20-review-data-in-postgres.md,
// Writes, rule 6). A repo's pushes are recorded by catching each branch up
// to its manifest, so a push git committed can still be unrecorded: its post-receive never ran, or review storage
// was down. Every operation that takes the repo lock to act on a branch
// therefore records what that branch owes before it reads anything else,
// so it never plans from records a push has not written yet, and a server
// manifest write never lands over an unrecorded push (which the next
// catch-up would then record as the system user's, with its resolves
// failed). The stack's base branch is caught up too where the operation
// reads its records. Other branches are never touched.
//
// The order inside an operation is: the repo lock, the handle, the
// catch-up, then the operation as it was. A failed catch-up refuses the
// operation (socket.CatchUpBranch: review storage unavailable, or a
// *socket.CatchupError naming the operator's skip-push). What a catch-up
// recorded is published once the lock is released (publishOwed), as a
// push's post-receive publishes.

// catchUpFirst catches each of branches up, in order (skipping "",
// repeats and names no branch can have), and returns the events what it
// recorded publishes. It stops at the first failure and returns it, with
// the events of the catch-ups before it, which the caller still publishes.
// repoDefault is the repo's default branch, "" to read it from the repo's
// HEAD. The caller holds the repo lock and h, not inside an Apply.
func catchUpFirst(ctx context.Context, h *store.Handle, repo gitserver.RepoID, bare, repoDefault string, branches ...string) ([]gitserver.Event, error) {
	events, _, err := catchUpEach(ctx, h, repo, bare, repoDefault, branches...)
	return events, err
}

// catchUpEach is catchUpFirst that also returns what each branch's
// catch-up found, by branch.
func catchUpEach(ctx context.Context, h *store.Handle, repo gitserver.RepoID, bare, repoDefault string, branches ...string) ([]gitserver.Event, map[string]*socket.CatchUp, error) {
	if repoDefault == "" {
		repoDefault = headBranch(ctx, bare)
	}
	var (
		events []gitserver.Event
		done   []string
	)
	found := map[string]*socket.CatchUp{}
	for _, branch := range branches {
		// A name no branch can have (a request's, checked later by the
		// operation itself) owes nothing.
		if branch == "" || slices.Contains(done, branch) || refs.ValidStackKey(branch) != nil {
			continue
		}
		done = append(done, branch)
		cu, err := socket.CatchUpBranch(ctx, h, bare, branch, repoDefault, repo.String())
		if err != nil {
			return events, found, err
		}
		found[branch] = cu
		events = append(events, cu.Events(repo)...)
	}
	return events, found, nil
}

// catchUpBranchAlone is catchUpFirst through a handle of its own, closed
// on return, for an operation that opens its handles one after another
// (an API commit: the carve, then the server push's halves). The caller
// holds the repo lock and no handle.
func catchUpBranchAlone(ctx context.Context, repo gitserver.RepoID, bare, repoDefault string, branches ...string) ([]gitserver.Event, error) {
	h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
	if err != nil {
		return nil, err
	}
	defer h.Close()
	return catchUpFirst(ctx, h, repo, bare, repoDefault, branches...)
}

// catchUpReviews is catchUpFirst for the branches the reviews named by ids
// live on: the branch each record names, or, for a review with no record
// yet (one only an unrecorded push carries), the owed branch whose
// manifest lists it. A review found on neither is left for the operation
// to refuse.
func catchUpReviews(ctx context.Context, h *store.Handle, repo gitserver.RepoID, bare, repoDefault string, ids ...string) ([]gitserver.Event, error) {
	branches := make([]string, 0, len(ids))
	for _, id := range ids {
		branch, err := reviewBranch(ctx, h, bare, id)
		if err != nil {
			return nil, err
		}
		branches = append(branches, branch)
	}
	return catchUpFirst(ctx, h, repo, bare, repoDefault, branches...)
}

// catchUpOwed catches up every branch of the repo that owes a catch-up,
// for an operation that reads the records of every branch (a prune that
// keeps the branches with open reviews, a base restore that checks every
// open review's tip). A branch that fails is left as it was and returned
// in failed with its error; the others are caught up all the same. One
// for-each-ref and the recorded branches.
func catchUpOwed(ctx context.Context, h *store.Handle, repo gitserver.RepoID, bare, repoDefault string) (events []gitserver.Event, failed map[string]error, err error) {
	manifests, heads, err := stackRefs(ctx, bare)
	if err != nil {
		return nil, nil, err
	}
	recorded, err := h.RecordedBranches(ctx)
	if err != nil {
		return nil, nil, err
	}
	if repoDefault == "" {
		repoDefault = headBranch(ctx, bare)
	}
	for _, branch := range slices.Sorted(maps.Keys(manifests)) {
		if !heads[branch] || recorded[branch].Manifest == manifests[branch] {
			continue
		}
		more, err := catchUpFirst(ctx, h, repo, bare, repoDefault, branch)
		events = append(events, more...)
		if err != nil {
			if failed == nil {
				failed = map[string]error{}
			}
			failed[branch] = err
		}
	}
	return events, failed, nil
}

// catchUpStack is catchUpFirst for branch and then for the base its stack
// lands into, when that is neither the repo default (which never carries a
// stack) nor the branch itself. The base is the one the branch's manifest
// names, read from the recorded manifest the catch-up just brought level
// with it, so it costs no git.
func catchUpStack(ctx context.Context, h *store.Handle, repo gitserver.RepoID, bare, repoDefault, branch string) ([]gitserver.Event, error) {
	if repoDefault == "" {
		repoDefault = headBranch(ctx, bare)
	}
	events, found, err := catchUpEach(ctx, h, repo, bare, repoDefault, branch)
	if err != nil {
		return events, err
	}
	// The catch-up read or wrote the recorded manifest; the base comes from
	// it, read again only when it could not tell.
	var base string
	if cu := found[branch]; cu != nil && cu.BaseKnown {
		base = cu.Base
	} else if base, err = recordedBase(ctx, h, branch); err != nil {
		return events, err
	}
	if base == "" || base == repoDefault || base == branch {
		return events, nil
	}
	more, err := catchUpFirst(ctx, h, repo, bare, repoDefault, base)
	return append(events, more...), err
}

// recordedBase is the base that branch's manifest names in the recorded
// manifest; "" when it names none (the repo default) or nothing is
// recorded.
func recordedBase(ctx context.Context, h *store.Handle, branch string) (string, error) {
	rb, err := h.RecordedBranch(ctx, branch)
	if err != nil || rb.Body == nil {
		return "", err
	}
	var m manifest.Manifest
	if err := json.Unmarshal(rb.Body, &m); err != nil {
		// The catch-up parsed it a moment ago; one that cannot be parsed
		// names no base worth catching up.
		return "", nil
	}
	return m.Base, nil
}

// reviewBranch is the branch reviewID lives on: its record's, else the
// owed branch whose manifest lists it, else "". A record that fails to load
// for another reason is left for the operation's own load to report.
func reviewBranch(ctx context.Context, h *store.Handle, bare, reviewID string) (string, error) {
	rec, _, err := h.LoadReview(ctx, reviewID)
	switch {
	case err == nil:
		return rec.BranchName, nil
	case !errors.Is(err, store.ErrNotFound):
		return "", nil
	}
	return owedBranchListing(ctx, h, bare, reviewID)
}

// owedBranchListing finds the branch whose manifest lists reviewID among
// the branches that owe a catch-up: a review created by a push not yet
// recorded has no record, only a manifest row. One for-each-ref and the
// recorded branches; a manifest read only for a branch that owes one.
func owedBranchListing(ctx context.Context, h *store.Handle, bare, reviewID string) (string, error) {
	manifests, heads, err := stackRefs(ctx, bare)
	if err != nil {
		return "", err
	}
	recorded, err := h.RecordedBranches(ctx)
	if err != nil {
		return "", err
	}
	for _, branch := range slices.Sorted(maps.Keys(manifests)) {
		blob := manifests[branch]
		if !heads[branch] || recorded[branch].Manifest == blob {
			continue
		}
		body, err := gitBytes(ctx, bare, "cat-file", "blob", blob)
		if err != nil {
			return "", err
		}
		m, err := manifest.UnmarshalBlob(body)
		if err != nil {
			// The branch's own catch-up reports it, when an operation acts
			// on that branch.
			continue
		}
		for _, row := range m.Reviews {
			if row.ReviewID == reviewID {
				return branch, nil
			}
		}
	}
	return "", nil
}

// headBranch is the branch the repo's HEAD names, its default branch, for
// the operations whose request does not carry it; "main" when HEAD names
// none.
func headBranch(ctx context.Context, bare string) string {
	if b, ok := gitfile.HeadBranch(ctx, bare); ok {
		return b
	}
	return "main"
}

// catchUpStackErr is the refusal of a stack operation whose branch could
// not be caught up: 409 review_catchup_failed naming the operator's
// skip-push, or, for review storage that cannot answer, 503
// review_storage_unavailable.
func catchUpStackErr(err error) *gitserver.StackError {
	var ce *socket.CatchupError
	if errors.As(err, &ce) {
		return stackErr(409, gitserver.CodeReviewCatchupFailed, ce.Error(), map[string]any{"branch": ce.Branch})
	}
	return internalErr("review_catchup", err)
}

// catchUpRefusal is the same refusal for the operations that answer
// *gitserver.Refusal: review storage that cannot answer comes back as it
// is (store.ErrUnavailable, which the API answers 503).
func catchUpRefusal(err error) error {
	var ce *socket.CatchupError
	if errors.As(err, &ce) {
		return &gitserver.Refusal{Code: gitserver.CodeReviewCatchupFailed, Message: ce.Error()}
	}
	return err
}

// publishOwed publishes what an operation's catch-ups recorded, once the
// operation released the repo lock, to the catch-up publisher
// (PublishCatchUpsTo), else the Server's own. The records exist whatever
// the caller does next, so a caller that went away does not stop the
// events.
func (s *Server) publishOwed(ctx context.Context, events []gitserver.Event) {
	if len(events) == 0 {
		return
	}
	pub := s.opts.publisher
	if p := s.catchUps.Load(); p != nil {
		pub = *p
	}
	if pub == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	for _, ev := range events {
		if err := pub.Publish(ctx, ev); err != nil {
			log.WarnContext(ctx, "publish a catch-up's event", "repo", ev.Header().Repo, "err", err)
		}
	}
}

// CatchUpEvents is a git side whose operations catch their branches up
// first and can be told where the events of what they recorded go.
type CatchUpEvents interface {
	PublishCatchUpsTo(p Publisher)
}

var (
	_ CatchUpEvents = (*Server)(nil)
	_ CatchUpEvents = (*PullRequests)(nil)
)

// PublishCatchUpsTo sends the events of what the Server's operations'
// catch-ups record (a push's ReviewsChanged, the CI sweep's BranchesMoved)
// to p: the app's full callbacks, where a push's post-receive and the
// minute job send theirs. The Server's own events (repo sizes) keep going
// to the publisher it was made with. A Server whose publisher only takes
// sizes would otherwise drop them. Called once, at wiring.
func (s *Server) PublishCatchUpsTo(p Publisher) {
	if p == nil {
		s.catchUps.Store(nil)
		return
	}
	s.catchUps.Store(&p)
}

// PublishCatchUpsTo is Server.PublishCatchUpsTo for the PR operations.
func (p *PullRequests) PublishCatchUpsTo(pub Publisher) { p.srv.PublishCatchUpsTo(pub) }

// mergeDetails is a with b's keys added.
func mergeDetails(a, b map[string]any) map[string]any {
	if a == nil {
		a = map[string]any{}
	}
	maps.Copy(a, b)
	return a
}
