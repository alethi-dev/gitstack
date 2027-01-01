package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The steps after a rewrite's switch. ApplyRewrite runs them at once, and
// a job runs again whatever is left. Every step may run twice.

const rewriteStepsInterval = time.Minute

// RewriteJob finishes the steps left of applied rewrites, and drops the
// rewrites nobody confirmed in time.
func (s *Server) RewriteJob() jobs.Job {
	return jobs.Job{Name: "history-rewrites", Scope: jobs.Cluster, Interval: rewriteStepsInterval, Immediate: true, Run: s.runRewrites}
}

func (s *Server) runRewrites(ctx context.Context) {
	admin := store.Rewrites()
	if admin == nil {
		return
	}
	open, err := admin.OpenRewrites(ctx)
	if err != nil {
		log.WarnContext(ctx, "rewrites: list the open ones", "err", err)
		return
	}
	for _, rw := range open {
		repo := gitserver.RepoID{ID: rw.RepoID}
		var err error
		switch {
		case rw.State != store.RewriteVerified:
			err = s.finishRewrite(ctx, repo, rw.ID)
		case rewriteExpired(rw.CreatedAt):
			err = s.CancelRewrite(ctx, repo, rw.ID)
		}
		if err != nil {
			log.WarnContext(ctx, "rewrites: left for the next pass", "repo", rw.RepoID, "rewrite", rw.ID, "err", err)
		}
	}
}

// finishRewrite runs every step left of a rewrite that was applied or taken
// back. The steps do
// not wait for each other, but for the last: the old files are let go only
// once nothing else is left, since every other step's way out needs them.
func (s *Server) finishRewrite(ctx context.Context, repo gitserver.RepoID, id string) error {
	p, admin, sw, err := s.rewriteParts(repo)
	if err != nil {
		return err
	}
	rec := store.Repo{ID: repo.ID, Bare: p}
	rw, err := s.oneRewrite(ctx, admin, rec, id)
	if err != nil || (rw.State != gitserver.RewriteSwitched && rw.State != gitserver.RewriteUndoing) {
		return err
	}
	raw, err := findRewrite(ctx, admin, rec, id)
	if err != nil {
		return err
	}
	var failed []error
	for _, name := range gitserver.RewriteStepOrder {
		step := rw.Steps[name]
		if step.Finished() {
			continue
		}
		if name == gitserver.RewriteStepFiles && len(failed) > 0 {
			break
		}
		err := s.rewriteStep(ctx, admin, sw, rec, repo, raw, name)
		step.Tries++
		step.Error = ""
		if err != nil {
			err = fmt.Errorf("step %s: %w", name, err)
			step.Error = err.Error()
			failed = append(failed, err)
		} else {
			step.DoneAt = time.Now().UTC()
		}
		body, merr := json.Marshal(step)
		if merr != nil {
			return merr
		}
		if serr := admin.SetRewriteStep(ctx, rec, id, name, body, name == gitserver.RewriteStepFiles && err == nil); serr != nil {
			return errors.Join(append(failed, serr)...)
		}
	}
	return errors.Join(failed...)
}

func (s *Server) rewriteStep(ctx context.Context, admin store.RewriteAdmin, sw repolock.Switcher, rec store.Repo, repo gitserver.RepoID, rw store.Rewrite, name string) error {
	undoing := rw.State == store.RewriteUndoing
	switch name {
	case gitserver.RewriteStepMarker:
		if undoing {
			return sw.MarkRestored(ctx, rw.OldStore, rw.NewStore, rw.ID)
		}
		full, err := admin.LoadRewrite(ctx, rec, rw.ID)
		if err != nil {
			return err
		}
		// The marker is for the review data as it was before the switch.
		full.Steps, full.State = nil, store.RewriteVerified
		body, err := json.Marshal(full)
		if err != nil {
			return err
		}
		return sw.MarkReplaced(ctx, repolock.Repo{ID: rec.ID, Bare: rec.Bare}, rw.OldStore, rw.ID, body)
	case gitserver.RewriteStepApp:
		if s.opts.rewriter == nil {
			return errNoRewriter
		}
		full, err := admin.LoadRewrite(ctx, rec, rw.ID)
		if err != nil {
			return err
		}
		to, err := rewrittenRepo(repo, full)
		if err != nil {
			return err
		}
		if undoing {
			back := make(map[string]string, len(to.Commits))
			for _, old := range slices.Backward(slices.Sorted(maps.Keys(to.Commits))) {
				back[to.Commits[old]] = old
			}
			// What the app forgot of the old files stays forgotten.
			to.Commits, to.Files = back, []string{}
		}
		return s.opts.rewriter.UpdateRewritten(ctx, to)
	case gitserver.RewriteStepFiles:
		if undoing {
			return sw.Release(ctx, rw.NewStore, 0)
		}
		keep := max(0, gitserver.RewriteWait-time.Since(rw.AppliedAt))
		if rw.DeleteNow {
			keep = 0
		}
		return sw.Release(ctx, rw.OldStore, keep)
	}
	return fmt.Errorf("no step %q", name)
}

func rewrittenRepo(repo gitserver.RepoID, rw store.NewRewrite) (gitserver.RewrittenRepo, error) {
	out := gitserver.RewrittenRepo{Repo: repo, Commits: make(map[string]string, len(rw.Commits))}
	for old, now := range rw.Commits {
		out.Commits[old] = now.SHA
	}
	var report gitserver.RewriteReport
	if err := json.Unmarshal(rw.Report, &report); err != nil {
		return out, fmt.Errorf("its report: %w", err)
	}
	if report.FileCount == len(report.Files) {
		out.Files = make([]string, len(report.Files))
		for i, f := range report.Files {
			out.Files[i] = f.Path
		}
	}
	return out, nil
}
