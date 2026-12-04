package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/reposizes"
	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
)

// WithRepoSizes wires the table of repo sizes the git side reports (#303).
// The server's own git side (the one New builds, for servers wired without
// the shared one) reports into it.
func (s *Server) WithRepoSizes(st *reposizes.Store) { s.sizeReports = st }

// sizePublisher hands the size reports of the git side New builds to the
// app's callbacks over this server's table. The table is read at publish
// time, so WithRepoSizes may come after New.
type sizePublisher struct{ s *Server }

func (p sizePublisher) Publish(ctx context.Context, ev gitserver.Event) error {
	if p.s.sizeReports == nil {
		return nil
	}
	return gitcallbacks.New(p.s.cfg, gitcallbacks.Deps{Repos: p.s.repos, Sizes: p.s.sizeReports}).Publish(ctx, ev)
}

// StartSizeBackfill asks the git side, once and in the background, to
// measure every registered repo it has never reported (#303): the repos
// that predate the sizes table, or whose report was lost. Until a repo is
// reported, the quota readers measure it on disk exactly as before, so the
// backfill changes no number; it only moves those repos off the walk.
// One repo at a time: it is a walk per repo, and nothing waits on it.
func (s *Server) StartSizeBackfill(ctx context.Context) {
	if s.sizeReports == nil || s.lifecycle == nil {
		return
	}
	s.jobRunner().Start(ctx, jobs.Job{
		Name:  "repo-size-backfill",
		Scope: jobs.Cluster,
		Run:   func(ctx context.Context) { s.backfillSizes(ctx) },
	})
}

// backfillSizes is one backfill pass. It returns how many repos it
// reported.
func (s *Server) backfillSizes(ctx context.Context) int {
	missing, err := s.sizeReports.Unreported(ctx)
	if err != nil {
		log.WarnContext(ctx, "repo size backfill: list unreported repos", "err", err)
		return 0
	}
	n := 0
	for _, r := range missing {
		if ctx.Err() != nil {
			break
		}
		if _, err := s.lifecycle.Repair(ctx, gitserver.RepairRequest{
			Repo: r.RepoID(),
			Kind: gitserver.RepairRemeasure,
		}); err != nil {
			log.WarnContext(ctx, "repo size backfill: remeasure", "repo", r.Namespace+"/"+r.Name, "err", err)
			continue
		}
		n++
	}
	if n > 0 {
		log.InfoContext(ctx, "repo size backfill: reported repos", "count", n)
	}
	return n
}

// handleAdminRepoRemeasure is POST /admin/repos/{ns}/{name}/remeasure: the
// git side measures the repo on disk and reports its size, the repair for a
// reported size that went stale behind the git side's back (an operator
// edit to the repo on disk). Answers the measured bytes.
func (s *Server) handleAdminRepoRemeasure(w http.ResponseWriter, r *http.Request) {
	ns, name := chi.URLParam(r, "ns"), chi.URLParam(r, "name")
	rec, ok := s.repos.Get(r.Context(), ns, name)
	if !ok {
		writeErr(w, http.StatusNotFound, "repo_not_found", "no such repo")
		return
	}
	rep, err := s.lifecycle.Repair(r.Context(), gitserver.RepairRequest{
		Repo: rec.RepoID(),
		Kind: gitserver.RepairRemeasure,
	})
	if errors.Is(err, gitserver.ErrRepoNotFound) {
		writeErr(w, http.StatusNotFound, "repo_not_found", "no repository on disk")
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "remeasure", err)
		return
	}
	// The server's measurement cache serves repos with no report; drop it
	// too.
	if err := gsrepo.Validate(ns, name); err == nil {
		s.storageCounter().Invalidate(ns, name)
	}
	s.recordAudit(r.Context(), "repo.remeasure", "repo", ns+"/"+name, map[string]any{"bytes": rep.Bytes})
	writeJSON(w, http.StatusOK, map[string]any{"repo": ns + "/" + name, "bytes": rep.Bytes})
}
