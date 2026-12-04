package local

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// Repair implements gitserver.Lifecycle. The audit is a read and takes no
// lock (an audit of a repo whose directory is missing is
// gitserver.ErrRepoNotFound); every other kind runs under the repo lock, so
// it serializes with pushes, lands and PR syncs like any other server-side
// ref write.
//
// A repair that changed the repo reports its size before returning, and
// RepairRemeasure does nothing else.
func (s *Server) Repair(ctx context.Context, req gitserver.RepairRequest) (gitserver.RepairReport, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.Repair")
	defer endSpan()
	bare, err := s.path(req.Repo)
	if err != nil {
		return gitserver.RepairReport{}, err
	}
	if req.Kind == gitserver.RepairRemeasure {
		if err := s.kept(ctx, req.Repo, bare); err != nil {
			return gitserver.RepairReport{}, err
		}
		if s.opts.publisher == nil {
			n, _ := ownerRepoBytesOf(ctx, req.Repo, bare)
			return gitserver.RepairReport{Bytes: n}, nil
		}
		return gitserver.RepairReport{Bytes: s.reportSize(ctx, req.Repo, bare)}, nil
	}
	if req.Kind == gitserver.RepairPushState {
		rep, err := socket.ReconcileRepoPushState(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
		if err != nil {
			return gitserver.RepairReport{}, err
		}
		return gitserver.RepairReport{Changed: !rep.Empty()}, nil
	}
	if req.Kind == gitserver.RepairRaiseCounters {
		// Review data alone: nothing on disk changes size, and it takes the
		// repo lock itself (counters.go).
		if err := s.kept(ctx, req.Repo, bare); err != nil {
			return gitserver.RepairReport{}, err
		}
		rep, err := s.raiseCounters(ctx, req.Repo, bare, req.Floor)
		if err != nil {
			return gitserver.RepairReport{}, err
		}
		return gitserver.RepairReport{Changed: true, Counters: rep}, nil
	}
	rep, err := s.repair(ctx, req, bare)
	// A repair that changed the repo reports its size even when it then
	// failed: the change is on disk.
	if rep.Changed {
		s.reportSize(ctx, req.Repo, bare)
	}
	return rep, err
}

// repair runs every kind but RepairRemeasure, RepairPushState and
// RepairRaiseCounters.
func (s *Server) repair(ctx context.Context, req gitserver.RepairRequest, bare string) (_ gitserver.RepairReport, err error) {
	if req.Kind == gitserver.RepairAudit {
		if err := s.kept(ctx, req.Repo, bare); err != nil {
			return gitserver.RepairReport{}, err
		}
		// A read: under the storage core it runs in the repo's read view.
		audit, err := readBare(ctx, s, req.Repo, func(dir string) (*store.AuditReport, error) {
			h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: dir})
			if err != nil {
				return nil, err
			}
			defer h.Close()
			return store.AuditReviews(ctx, h, dir)
		})
		if err != nil {
			return gitserver.RepairReport{}, err
		}
		return gitserver.RepairReport{Audit: audit}, nil
	}

	// What a catch-up below records is published once the lock is released.
	var owed []gitserver.Event
	defer func() { s.publishOwed(ctx, owed) }()
	lockCtx := ctx
	if req.Kind == gitserver.RepairPruneInvalid {
		// The prune deletes every pin of every invalid review, and the
		// dangling ones, in one update-ref each, all or nothing: more than
		// the commit step lets a write delete undeclared.
		lockCtx = repolock.WithBulkDelete(ctx)
	}
	wl, err := lockRepo(lockCtx, req.Repo, bare)
	if err != nil {
		return gitserver.RepairReport{}, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	switch req.Kind {
	case gitserver.RepairPruneInvalid:
		// No catch-up first: the prune acts on what no owed push can change
		// (records that fail their checks, pins and rows whose objects are
		// missing) and plans nothing from a stack, and a record that fails
		// its checks also fails the catch-up of its branch, so the repair
		// that removes it must not wait on that catch-up.
		h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
		if err != nil {
			return gitserver.RepairReport{}, err
		}
		defer h.Close()
		rep, err := store.PruneInvalidReviews(ctx, h, bare, req.DryRun)
		if err != nil {
			return gitserver.RepairReport{}, err
		}
		changed := !req.DryRun && (len(rep.Refs) > 0 || len(rep.Rows) > 0 || len(rep.Records) > 0)
		return gitserver.RepairReport{Changed: changed, Prune: rep}, nil
	case gitserver.RepairRestoreBase:
		h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
		if err != nil {
			return gitserver.RepairReport{}, err
		}
		defer h.Close()
		// The restore checks every open review's tip, so every branch that
		// owes a push is caught up first, and one that cannot be refuses it.
		var failed map[string]error
		if owed, failed, err = catchUpOwed(ctx, h, req.Repo, bare, req.BaseBranch); err != nil {
			return gitserver.RepairReport{}, &gitserver.StepError{Step: "list_reviews", Err: err}
		}
		if len(failed) > 0 {
			return gitserver.RepairReport{}, catchUpRefusal(failed[slices.Sorted(maps.Keys(failed))[0]])
		}
		rep, err := restoreBase(ctx, h, bare, req.Repo.String(), req.BaseBranch, req.SHA)
		if err != nil {
			return rep, err
		}
		if err := raiseReviewFloor(ctx, h, store.Repo{ID: req.Repo.ID, Bare: bare}, req.Floor); err != nil {
			return rep, &gitserver.StepError{Step: "raise_review_counter", Err: err}
		}
		return rep, nil
	case gitserver.RepairSkipPush:
		h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
		if err != nil {
			return gitserver.RepairReport{}, err
		}
		defer h.Close()
		rep, err := socket.SkipPush(ctx, h, bare, req.Branch, req.BaseBranch, req.Repo.String(), req.DryRun)
		if errors.Is(err, store.ErrUnavailable) {
			return gitserver.RepairReport{}, err
		}
		if err != nil {
			return gitserver.RepairReport{}, &gitserver.Refusal{Code: "skip_push_refused", Message: err.Error()}
		}
		return gitserver.RepairReport{Changed: rep.Written, SkipPush: rep}, nil
	}
	return gitserver.RepairReport{}, fmt.Errorf("unknown repair %q", req.Kind)
}

// raiseReviewFloor raises the repo's review counter to at least floor (0
// does nothing), never lowering it: a restore from a clone pushes the
// clone's stack next, into a repo that may have been made again and never
// handed out the numbers its manifest names, which the push gate refuses
// (socket.rejectUnallocatedRow). The caller holds the repo lock and h.
func raiseReviewFloor(ctx context.Context, h *store.Handle, repo store.Repo, floor int) error {
	if floor <= 0 {
		return nil
	}
	next, err := h.NextReviewID(ctx)
	if err != nil || next > floor {
		return err
	}
	c := store.RepoAdmins()
	if c == nil {
		return errNoRepoAdmin
	}
	return c.RaiseCounters(ctx, repo, floor, 0)
}

// restoreBase moves baseBranch back to sha, refusing once any review has
// landed or when sha is not an ancestor of every open review's tip. The
// caller holds the repo lock and h.
func restoreBase(ctx context.Context, h *store.Handle, bare, repoQual, baseBranch, sha string) (gitserver.RepairReport, error) {
	if _, err := refs.GitOut(ctx, bare, "cat-file", "-e", sha+"^{commit}"); err != nil {
		return gitserver.RepairReport{}, &gitserver.Refusal{Code: "unknown_commit",
			Message: fmt.Sprintf("commit %s is not present in the repository", sha)}
	}
	reviews, err := restoreReviews(ctx, h, repoQual)
	if err != nil {
		return gitserver.RepairReport{}, &gitserver.StepError{Step: "list_reviews", Err: err}
	}
	for _, rev := range reviews {
		if rev.Status == store.StatusLanded {
			return gitserver.RepairReport{}, &gitserver.Refusal{Code: "landed_history_exists",
				Message: "cannot restore main after reviews have landed"}
		}
		if rev.Status != store.StatusOpen {
			continue
		}
		tip := latestReviewTip(rev)
		if tip == "" {
			continue
		}
		ok, err := isAncestor(ctx, bare, sha, tip)
		if err != nil {
			return gitserver.RepairReport{}, &gitserver.StepError{Step: "ancestor_check", Err: err}
		}
		if !ok {
			return gitserver.RepairReport{}, &gitserver.Refusal{Code: "base_not_ancestor",
				Message: fmt.Sprintf("%s is not an ancestor of %s tip %s", sha, rev.ReviewID, tip)}
		}
	}

	old, _ := refs.GitOut(ctx, bare, "rev-parse", "--verify", "--quiet", "refs/heads/"+baseBranch)
	rep := gitserver.RepairReport{Before: old, After: sha}
	if old == sha {
		return rep, nil
	}
	if err := updateBaseRef(ctx, bare, baseBranch, sha, old); err != nil {
		return gitserver.RepairReport{}, &gitserver.StepError{Step: "update_main", Err: err}
	}
	rep.Changed = true
	return rep, nil
}

// restoreReviews lists the repo's reviews, stamping repoQual, the repo's
// current name, into any record that predates the Repo field or carries a
// name the repo had before a rename. The handle reads this repo's records
// alone (they are keyed by its id), so a record with another name is one a
// rename interrupted between its two databases left behind: repair
// finishes it.
func restoreReviews(ctx context.Context, h *store.Handle, repoQual string) ([]*store.Review, error) {
	all, err := store.ListReviews(ctx, h, store.Filter{})
	if err != nil {
		return nil, err
	}
	var out []*store.Review
	for _, rev := range all {
		if rev.Repo != repoQual {
			current, version, err := h.LoadReview(ctx, rev.ReviewID)
			if err != nil {
				return nil, err
			}
			current.Repo = repoQual
			if _, err := store.SaveReview(ctx, h, current, version); err != nil {
				return nil, err
			}
			rev = current
		}
		out = append(out, rev)
	}
	return out, nil
}

func latestReviewTip(rev *store.Review) string {
	tip := ""
	maxNum := 0
	for _, ps := range rev.Patchsets {
		if ps.Num > maxNum {
			maxNum = ps.Num
			tip = ps.TipSHA
		}
	}
	return tip
}

func updateBaseRef(ctx context.Context, bare, branch, sha, old string) error {
	args := []string{"update-ref", "refs/heads/" + branch, sha}
	if old != "" {
		args = append(args, old)
	}
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("git update-ref refs/heads/%s: %w\n%s", branch, err, out)
	}
	return nil
}
