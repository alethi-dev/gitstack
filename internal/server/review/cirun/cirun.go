// Package cirun runs GitHub CI on demand for a single review's tip.
//
// GitHub CI runs only on pushed branch heads, and a stack's branch head is its
// top review, so the land gate (which checks the exact tip of the highest
// review being landed) can never pass for a lower review on its own. A CI
// request pushes that review's latest patchset tip to the mirror as
// githubapp.CIMirrorRef(<review-id>), where the repo's on-push workflows run.
// Their results come back through the ordinary check webhooks keyed by commit
// SHA, so the land gate needs no change.
//
// The git side records each request (gitserver.GitHub.RequestCI), and its
// record is the source of truth for which GitHub CI branches exist; this
// package pushes and deletes those branches through the app's mirror queue.
// Sweep retires a request once its review lands, is abandoned, or gets a new
// patchset.
package cirun

import (
	"context"
	"errors"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// settleTimeout bounds how long a background waiter follows a CI branch push
// or deletion. It outlasts the mirror's worst case for one push (three
// attempts at its 3-minute timeout plus the retry sleeps).
const settleTimeout = 15 * time.Minute

// sweepGit is the part of the git side (gitserver.GitHub) that Sweep
// retires requests through.
type sweepGit interface {
	StaleCIRequests(ctx context.Context, repo gitserver.RepoID) (map[string]string, error)
	DropCIRequest(ctx context.Context, repo gitserver.RepoID, reviewID, sha string) error
}

// startGit is the part of the git side (gitserver.GitHub) that Start
// records a request through.
type startGit interface {
	sweepGit
	RequestCI(ctx context.Context, repo gitserver.RepoID, reviewID string) (gitserver.CIRequest, error)
	CIRequests(ctx context.Context, repo gitserver.RepoID) (map[string]string, error)
}

// Started is the outcome of Start.
type Started struct {
	// Branch is the review's branch.
	Branch string
	// TipSHA is the requested tip, the review's latest patchset.
	TipSHA string
	// Already reports that this exact tip was requested before. The push is
	// re-sent anyway: pushing an unchanged ref is a no-op on GitHub (no new
	// workflow run), and it heals a request whose first push was lost.
	Already bool
	// Ticket resolves with the mirror push outcome.
	Ticket *githubapp.PushTicket
}

// Start records a CI request for reviewID's latest tip on the git side,
// which checks the review under its repo lock (gitserver.GitHub.RequestCI
// refusals pass through), and enqueues the push of that tip to the review's
// CI branch on the mirror. A newer tip replaces an older request. The caller
// has checked that the repo mirrors to GitHub. If the push fails, the
// request is retired again in the background once the push settles, so it
// does not keep reading as requested.
func Start(ctx context.Context, git startGit, rec registry.Repo, mirror *githubapp.Mirror, reviewID string) (*Started, error) {
	req, err := git.RequestCI(ctx, rec.RepoID(), reviewID)
	if err != nil {
		return nil, err
	}
	return enqueue(ctx, git, rec, mirror, reviewID, req)
}

// landGit is startGit with the lane land's request.
type landGit interface {
	startGit
	RequestLandCI(ctx context.Context, repo gitserver.RepoID, reviewID, tip string) (gitserver.CIRequest, error)
}

// StartLand is Start for a contributor's lane, which a writer lets run CI
// (gitserver.GitHub.RequestLandCI): their land's own CI run, or their
// approval of the lane's CI on its tip. A tip other than "" is the one the
// writer let run; a review moved past it is refused (tip_moved).
func StartLand(ctx context.Context, git landGit, rec registry.Repo, mirror *githubapp.Mirror, reviewID, tip string) (*Started, error) {
	req, err := git.RequestLandCI(ctx, rec.RepoID(), reviewID, tip)
	if err != nil {
		return nil, err
	}
	return enqueue(ctx, git, rec, mirror, reviewID, req)
}

// enqueue queues the push of a recorded request's tip to the review's CI
// branch on the mirror.
func enqueue(ctx context.Context, git startGit, rec registry.Repo, mirror *githubapp.Mirror, reviewID string, req gitserver.CIRequest) (*Started, error) {
	repo := rec.RepoID()
	tip := req.TipSHA
	// No pre-image: the CI namespace is the forge's own, so the push forces
	// (and never needs a lease base the status rows do not keep for it).
	tickets := mirror.EnqueueRepo(ctx, rec, []githubapp.RefUpdate{{New: tip, Ref: githubapp.CIMirrorRef(reviewID)}})
	if len(tickets) == 0 {
		_ = git.DropCIRequest(ctx, repo, reviewID, tip)
		return nil, errors.New("the repo has no GitHub mirror")
	}
	// The git side released its lock before the push was enqueued, so a
	// write in between (a land or abandon) may already have retired this
	// request and queued its branch's deletion ahead of the push. Retire it
	// again, so a deletion follows the push.
	if gone, sha := retiredMeanwhile(ctx, git, repo, reviewID, tip); gone {
		retire(ctx, git, rec, mirror, reviewID, sha)
	}
	ticket := tickets[0]
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), settleTimeout)
		defer cancel()
		// A failed push retires the request like a stale one: GitHub may
		// still hold an older tip on the branch, so delete it there first
		// and drop the ref only once that succeeds, never leaking it.
		if out, done := ticket.Wait(bg); done && out.Err != nil && out.SHA == tip {
			retire(bg, git, rec, mirror, reviewID, tip)
		}
	}()
	return &Started{Branch: req.Branch, TipSHA: tip, Already: req.Already, Ticket: ticket}, nil
}

// retiredMeanwhile reports whether reviewID's request at tip was dropped,
// or went stale, since RequestCI recorded it, and the tip still recorded
// ("" when dropped). A request a newer one replaced is not this caller's to
// retire. Read failures report false: the sweeps backstop it.
func retiredMeanwhile(ctx context.Context, git startGit, repo gitserver.RepoID, reviewID, tip string) (bool, string) {
	reqs, err := git.CIRequests(ctx, repo)
	if err != nil {
		return false, ""
	}
	cur, ok := reqs[reviewID]
	if !ok {
		return true, ""
	}
	if cur != tip {
		return false, ""
	}
	stale, err := git.StaleCIRequests(ctx, repo)
	if err != nil {
		return false, ""
	}
	_, isStale := stale[reviewID]
	return isStale, tip
}

// Sweep retires stale CI requests: those whose review is gone, no longer
// open, or has a latest patchset past the requested tip. Each retired
// request's GitHub branch is deleted through the mirror queue, and its forge
// ref is dropped only once that deletion succeeds, so a failed deletion is
// retried by the next sweep instead of leaking the branch. Without a mirror
// the ref is dropped at once. Best effort: errors are logged, never returned,
// because every caller runs it after its own write already committed.
func Sweep(ctx context.Context, git sweepGit, rec registry.Repo, mirror *githubapp.Mirror) {
	stale, err := git.StaleCIRequests(ctx, rec.RepoID())
	if err != nil {
		log.WarnContext(ctx, "ci runs: list requests", "repo", rec.QualifiedName(), "err", err)
		return
	}
	for reviewID, sha := range stale {
		retire(ctx, git, rec, mirror, reviewID, sha)
	}
}

// Retire retires reviewID's request at sha now, as Sweep does a stale
// one: its CI branch on the mirror is deleted, then the request dropped, so
// the next request for the tip pushes it afresh and its on-push workflows
// run again. Cancelling the review's CI uses it. Best effort, like Sweep.
func Retire(ctx context.Context, git sweepGit, rec registry.Repo, mirror *githubapp.Mirror, reviewID, sha string) {
	retire(ctx, git, rec, mirror, reviewID, sha)
}

// retire deletes reviewID's CI branch on the mirror and then drops its
// request if it is still at sha ("" drops nothing).
func retire(ctx context.Context, git sweepGit, rec registry.Repo, mirror *githubapp.Mirror, reviewID, sha string) {
	repo := rec.RepoID()
	drop := func(ctx context.Context) error {
		if sha == "" {
			return nil
		}
		return git.DropCIRequest(ctx, repo, reviewID, sha)
	}
	tickets := mirror.EnqueueRepo(ctx, rec, []githubapp.RefUpdate{{New: githubapp.ZeroSHA, Ref: githubapp.CIMirrorRef(reviewID)}})
	if len(tickets) == 0 {
		if err := drop(ctx); err != nil {
			log.WarnContext(ctx, "ci runs: drop request", "repo", rec.QualifiedName(), "review", reviewID, "err", err)
		}
		return
	}
	ticket := tickets[0]
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), settleTimeout)
		defer cancel()
		out, done := ticket.Wait(bg)
		// A re-request that coalesced into this deletion pushes its new tip
		// instead (out.SHA is then that tip), and has re-pointed the ref.
		if !done || out.Err != nil || out.SHA != githubapp.ZeroSHA {
			return
		}
		_ = drop(bg)
	}()
}
