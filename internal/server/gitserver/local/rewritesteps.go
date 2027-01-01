package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/debug"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/errcount"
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
			err = s.finishRewrite(ctx, repo, rw.ID, rewritePushWait)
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
// pushWait bounds the wait for GitHub; the job, which waits longest, leaves
// a push that keeps being refused alone for longer each time.
func (s *Server) finishRewrite(ctx context.Context, repo gitserver.RepoID, id string, pushWait time.Duration) error {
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
		if name == gitserver.RewriteStepGitHub && pushWait == rewritePushWait && !githubStepDue(step, time.Now()) {
			failed = append(failed, errGitHubLater)
			continue
		}
		err := s.rewriteStep(ctx, admin, sw, rec, repo, raw, name, pushWait)
		step.Tries++
		step.TriedAt = time.Now().UTC()
		step.Error, step.Code, step.Branches = "", "", nil
		if end := (*stepEnd)(nil); errors.As(err, &end) {
			step.Code, step.Branches = end.code, end.branches
			if end.done {
				err = nil
			}
		}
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
	if len(failed) == 1 && errors.Is(failed[0], errGitHubLater) {
		return nil
	}
	return errors.Join(failed...)
}

// rewriteWork counts the rewrites whose steps run in the background. A test
// waits them out before it swaps the backend they use.
var rewriteWork = newBackgroundWork()

// finishAfter is finishRewrite and then, after a person's request, run once
// that request is answered. What fails or is cut short is the job's.
func (s *Server) finishAfter(ctx context.Context, repo gitserver.RepoID, id string, then func(ctx context.Context)) {
	ctx = context.WithoutCancel(ctx)
	rewriteWork.add()
	go func() {
		defer rewriteWork.done()
		defer func() {
			if p := recover(); p != nil {
				errcount.Add(errcount.Panic)
				log.ErrorContext(ctx, "rewrite: a step after the switch panicked", "repo", repo.String(), "rewrite", id,
					"panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			}
		}()
		s.finishNow(ctx, repo, id, then)
	}()
}

func (s *Server) finishNow(ctx context.Context, repo gitserver.RepoID, id string, then func(ctx context.Context)) {
	if err := s.finishRewrite(ctx, repo, id, rewritePushInline); err != nil {
		log.WarnContext(ctx, "rewrite: a step is left for the job", "repo", repo.String(), "rewrite", id, "err", err)
	}
	then(ctx)
}

// clearFailures makes the steps of rw that failed read as not tried.
func clearFailures(ctx context.Context, admin store.RewriteAdmin, rec store.Repo, rw gitserver.Rewrite) error {
	for name, step := range rw.Steps {
		if step.Finished() || step.Error == "" {
			continue
		}
		step.Error, step.Code, step.Branches = "", "", nil
		body, err := json.Marshal(step)
		if err != nil {
			return err
		}
		if err := admin.SetRewriteStep(ctx, rec, rw.ID, name, body, false); err != nil {
			return err
		}
	}
	return nil
}

// errGitHubLater is a GitHub step the job tries again on a later pass.
var errGitHubLater = errors.New("GitHub is tried again later")

func (s *Server) rewriteStep(ctx context.Context, admin store.RewriteAdmin, sw repolock.Switcher, rec store.Repo, repo gitserver.RepoID, rw store.Rewrite, name string, pushWait time.Duration) error {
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
			// What the app forgot of the old files stays forgotten.
			to.Commits, to.Files = undoneCommits(full.Commits), []string{}
		}
		return s.opts.rewriter.UpdateRewritten(ctx, to)
	case gitserver.RewriteStepGitHub:
		return s.pushRewritten(ctx, admin, rec, repo, rw, pushWait)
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
