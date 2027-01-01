package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local/rewrite"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// The ways out of a rewrite, for an operator
// (docs/design/2026-12-26-rewrite-landed-history.md, "No dead ends").

// UndoRewrite implements gitserver.Rewrites.
func (s *Server) UndoRewrite(ctx context.Context, repo gitserver.RepoID, id, actorULID string) (gitserver.Rewrite, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.UndoRewrite")
	defer endSpan()
	var none gitserver.Rewrite
	p, admin, sw, err := s.rewriteParts(repo)
	if err != nil {
		return none, err
	}
	if s.opts.rewriter == nil {
		return none, errNoRewriter
	}
	rec := store.Repo{ID: repo.ID, Bare: p}
	rw, err := findRewrite(ctx, admin, rec, id)
	if err != nil {
		return none, err
	}
	switch rw.State {
	case store.RewriteUndoing, store.RewriteUndone:
		return toRewrite(rw)
	case store.RewriteSwitched, store.RewriteDone:
	default:
		return none, refuseRewrite(gitserver.RewriteNotFound, "this rewrite was never applied")
	}
	// The old store's mark must be there to be taken back.
	if err := s.finishRewrite(ctx, repo, id, rewritePushInline); err != nil {
		log.WarnContext(ctx, "rewrite: a step is unfinished before an undo", "repo", repo.String(), "rewrite", id, "err", err)
	}
	if rw, err = findRewrite(ctx, admin, rec, id); err != nil {
		return none, err
	}
	if now, err := toRewrite(rw); err != nil {
		return none, err
	} else if !now.Steps[gitserver.RewriteStepMarker].Finished() {
		return none, refuseRewrite(gitserver.RewriteBusy, "the rewrite is still finishing (step "+gitserver.RewriteStepMarker+")")
	}
	if err := refusePendingPushes(ctx, repo, p); err != nil {
		return none, err
	}
	if err := s.switchBack(ctx, admin, sw, repo, p, rw, actorULID); err != nil {
		now, ferr := findRewrite(context.WithoutCancel(ctx), admin, rec, id)
		if ferr != nil || now.State != store.RewriteUndoing {
			return none, err
		}
		log.WarnContext(ctx, "rewrite: the undo happened, though it reported a failure", "repo", repo.String(), "rewrite", id, "err", err)
	}
	log.InfoContext(ctx, "rewrite: undone; the repo serves its old history", "repo", repo.String(), "rewrite", id)
	return s.afterMove(ctx, admin, rec, repo, id)
}

// afterMove runs the steps of a rewrite that moved the repo just now. What
// fails here the job does again.
func (s *Server) afterMove(ctx context.Context, admin store.RewriteAdmin, rec store.Repo, repo gitserver.RepoID, id string) (gitserver.Rewrite, error) {
	after := context.WithoutCancel(ctx)
	if err := s.finishRewrite(after, repo, id, rewritePushInline); err != nil {
		log.WarnContext(ctx, "rewrite: a step is left for the job", "repo", repo.String(), "rewrite", id, "err", err)
	}
	s.reportSize(after, repo, rec.Bare)
	return s.oneRewrite(after, admin, rec, id)
}

func (s *Server) switchBack(ctx context.Context, admin store.RewriteAdmin, sw repolock.Switcher, repo gitserver.RepoID, p string, rw store.Rewrite, actorULID string) error {
	wl, err := lockRepo(ctx, repo, p)
	if err != nil {
		return err
	}
	defer func() { _ = wl.End(context.WithoutCancel(ctx)) }()
	wctx := wl.Context(ctx)
	now, head, err := refsAndHead(wctx, wl.Dir())
	if err != nil {
		return err
	}
	if moved := rewrite.Moved(now, rewrite.Leased(rw.NewRefs)); len(moved) > 0 {
		return refuseRewrite(gitserver.RewriteRefsMoved, "the repo changed after the rewrite, and an undo would lose that work; restore a file with a review, or rewrite the history again", moved...)
	}
	lock := repolock.Repo{ID: repo.ID, Bare: p}
	if on, err := sw.Store(wctx, lock); err != nil {
		return err
	} else if on != rw.NewStore {
		return refuseRewrite(gitserver.RewriteNotFound, "another rewrite was applied since; undo that one first")
	}
	var report gitserver.RewriteReport
	if err := json.Unmarshal(rw.Report, &report); err != nil {
		return fmt.Errorf("rewrite %s: its report: %w", rw.ID, err)
	}
	err = sw.Switch(wctx, lock, wl, rw.OldStore, func(ctx context.Context, tx refstore.Tx, refs map[string]string) error {
		if err := admin.UndoRewrite(ctx, tx, store.Repo{ID: repo.ID, Bare: p}, store.UndoRewrite{ID: rw.ID, By: actorULID, Refs: refs}); err != nil {
			return err
		}
		tip := "refs/heads/" + head
		return s.opts.rewriter.CommitRewrite(ctx, tx, gitserver.AppliedRewrite{Repo: repo, ID: rw.ID, ActorULID: actorULID,
			OldTip: now[tip], NewTip: refs[tip], Rewritten: report.Rewritten, Undone: true})
	})
	if errors.Is(err, refstore.ErrNotStaged) {
		return refuseRewrite(gitserver.RewriteFilesGone, "the old files are deleted, so this rewrite can no longer be undone")
	}
	return refuseMove(err)
}

// refuseMove words the refusals of a switch that a retry gets past.
func refuseMove(err error) error {
	if errors.Is(err, store.ErrLandUnfinished) || errors.Is(err, refstore.ErrStoreBusy) || errors.Is(err, refstore.ErrStoreMoved) {
		return refuseRewrite(gitserver.RewriteBusy, "a push or a land of this repo has not finished; try again in a moment")
	}
	return err
}

// SkipRewriteStep implements gitserver.Rewrites.
func (s *Server) SkipRewriteStep(ctx context.Context, repo gitserver.RepoID, id, step, actorULID string) (gitserver.Rewrite, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.SkipRewriteStep")
	defer endSpan()
	var none gitserver.Rewrite
	p, admin, _, err := s.rewriteParts(repo)
	if err != nil {
		return none, err
	}
	if !slices.Contains(gitserver.RewriteStepsSkippable, step) {
		return none, refuseRewrite(gitserver.RewriteStepRequired, "the step "+step+" cannot be skipped; these can", gitserver.RewriteStepsSkippable...)
	}
	rec := store.Repo{ID: repo.ID, Bare: p}
	rw, err := s.oneRewrite(ctx, admin, rec, id)
	if err != nil {
		return none, err
	}
	st := rw.Steps[step]
	if (rw.State != gitserver.RewriteSwitched && rw.State != gitserver.RewriteUndoing) || st.Finished() {
		return none, refuseRewrite(gitserver.RewriteNotFound, "the step "+step+" is not waiting")
	}
	st.DoneAt, st.SkippedBy = time.Now().UTC(), actorULID
	body, err := json.Marshal(st)
	if err != nil {
		return none, err
	}
	if err := admin.SetRewriteStep(ctx, rec, id, step, body, false); err != nil {
		return none, err
	}
	log.WarnContext(ctx, "rewrite: a step was skipped", "repo", repo.String(), "rewrite", id, "step", step, "by", actorULID, "last_error", st.Error)
	return s.afterMove(ctx, admin, rec, repo, id)
}

// RecoverRewrite implements gitserver.Rewrites. A repo rewritten more than
// once since the moment the database was restored to takes one pass for
// each.
func (s *Server) RecoverRewrite(ctx context.Context, repo gitserver.RepoID, actorULID string) (gitserver.Rewrite, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.RecoverRewrite")
	defer endSpan()
	var none gitserver.Rewrite
	p, admin, sw, err := s.rewriteParts(repo)
	if err != nil {
		return none, err
	}
	if s.opts.rewriter == nil {
		return none, errNoRewriter
	}
	rec, lock := store.Repo{ID: repo.ID, Bare: p}, repolock.Repo{ID: repo.ID, Bare: p}
	var ids []string
	for {
		on, err := sw.Store(ctx, lock)
		if err != nil {
			return none, err
		}
		id, body, err := sw.ReplacedBy(ctx, on)
		if err != nil {
			return none, err
		}
		if id == "" {
			break
		}
		if slices.Contains(ids, id) {
			return none, fmt.Errorf("rewrite %s: applied again, and the repo is still on the store it replaced", id)
		}
		if err := s.recoverOne(ctx, admin, sw, rec, repo, id, body, actorULID); err != nil {
			return none, err
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return none, refuseRewrite(gitserver.RewriteNotFound, "no rewrite of this repo is missing from the database")
	}
	log.WarnContext(ctx, "rewrite: applied again after a database restore", "repo", repo.String(), "rewrites", ids)
	var out gitserver.Rewrite
	for _, id := range ids {
		if out, err = s.afterMove(ctx, admin, rec, repo, id); err != nil {
			return none, err
		}
	}
	return out, nil
}

func (s *Server) recoverOne(ctx context.Context, admin store.RewriteAdmin, sw repolock.Switcher, rec store.Repo, repo gitserver.RepoID, id string, body []byte, actorULID string) error {
	var saved store.NewRewrite
	if err := json.Unmarshal(body, &saved); err != nil {
		return fmt.Errorf("rewrite %s: its marker: %w", id, err)
	}
	all, err := admin.Rewrites(ctx, rec)
	if err != nil {
		return err
	}
	known := false
	for _, rw := range all {
		switch {
		case rw.ID == id:
			known = rw.State == store.RewriteVerified
		case rw.State == store.RewriteVerified:
			// Made from the history this one replaces.
			if err := s.cancelRewrite(ctx, admin, sw, rec, rw); err != nil {
				return err
			}
		}
	}
	if !known {
		if err := admin.RecordRewrite(ctx, rec, saved); err != nil {
			return err
		}
	}
	var report gitserver.RewriteReport
	if err := json.Unmarshal(saved.Report, &report); err != nil {
		return fmt.Errorf("rewrite %s: its report: %w", id, err)
	}
	return refuseMove(sw.Recover(ctx, repolock.Repo{ID: rec.ID, Bare: rec.Bare}, id, gitserver.RewriteWait, func(ctx context.Context, tx refstore.Tx, refs map[string]string) error {
		if err := admin.ApplyRewrite(ctx, tx, rec, store.ApplyRewrite{ID: id, By: saved.AppliedBy, Reason: saved.Reason, DeleteNow: saved.DeleteNow, Refs: refs, Recovered: true}); err != nil {
			return err
		}
		return s.opts.rewriter.CommitRewrite(ctx, tx, gitserver.AppliedRewrite{Repo: repo, ID: id, ActorULID: actorULID,
			Reason: saved.Reason, Rewritten: report.Rewritten, Recovered: true})
	}))
}
