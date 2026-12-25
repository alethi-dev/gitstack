package httpapi

import (
	"net/http"

	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// handleAdminDemoReseed serves POST /api/v1/admin/demo/reseed — tear down the
// seeded demo repos and rebuild them from the running binary's seed code, so
// a deploy that changes demo content takes effect without a restart (startup
// seeding leaves a demo repo that already exists alone).
func (s *Server) handleAdminDemoReseed(w http.ResponseWriter, r *http.Request) {
	if s.sqlDB == nil {
		writeErr(w, http.StatusServiceUnavailable, "no_admin_db", "admin database is not configured")
		return
	}
	if err := gsrepo.Validate(demoseed.Namespace, demoseed.Name); err != nil {
		writeInternalErr(r.Context(), w, "path", err)
		return
	}
	// Whole-repo teardown: the git side's removal of each demo repo
	// (Reseed's DeleteRepo) drops the pre-receive gate's in-memory manifest
	// records for EVERY branch along with the directory, so user pushes to
	// other branches of an old demo repo leave no stale entries behind.
	deps := demoseed.Deps{
		Users:   users.NewPostgresStore(s.sqlDB),
		Repos:   registry.NewPostgresStore(s.sqlDB),
		DB:      s.sqlDB,
		Git:     s.lifecycle,
		Reviews: s.reviewWrites,
		PullRequests: func(cb gitserver.PullRequestCallbacks) gitserver.PullRequests {
			return local.NewPullRequests(s.cfg.RepoRoot, refs.SystemULID, cb)
		},
	}
	if err := demoseed.Reseed(r.Context(), deps); err != nil {
		writeInternalErr(r.Context(), w, "demo_reseed", err)
		return
	}
	repoID := demoseed.Namespace + "/" + demoseed.Name
	s.recordAudit(r.Context(), "demo.reseed", "repo", repoID, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "repo": repoID})
}
