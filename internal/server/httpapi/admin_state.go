package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/health"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// errAdminDisabled signals that admin state is not available on this server
// (no DB wired via WithAdminDB). The JSON handlers map it to 503
// admin_disabled; the UI providers treat it as "skip the block".
var errAdminDisabled = errors.New("admin state is not available")

// adminQueries returns a *db.Queries over the server's SQLite handle, or nil
// when admin state is disabled (no DB wired via WithAdminDB).
func (s *Server) adminQueries() *db.Queries {
	if s.sqlDB == nil {
		return nil
	}
	return db.New(s.sqlDB)
}

// AdminStatusReport is the full admin status payload: db/disk-derived counts
// from the adminstate core augmented with this process's health snapshot,
// reconcile-backstop timing, and GitHub quota. One assembly shared by the
// GET /api/v1/admin/status handler and the admin UI providers (see
// admin_ui_stats.go), so the two surfaces cannot drift.
type AdminStatusReport struct {
	// Entity counts + DB (legacy keys; consumed by gsadmin).
	Repos       int    `json:"repos"`
	Users       int    `json:"users"`
	Admins      int    `json:"admins"`
	Sessions    int    `json:"sessions"`
	DB          string `json:"db"`
	DBSizeBytes int64  `json:"db_size_bytes"`

	Version                 string `json:"version"`
	UptimeSeconds           int64  `json:"uptime_seconds"`
	GitHubAppPendingStates  int    `json:"github_app_pending_states"`
	GitHubOAuthPendingState int    `json:"github_oauth_pending_states"`
	CLIHandshakePending     int    `json:"cli_handshake_pending"`
	AuthRateLimitedTotal    uint64 `json:"auth_rate_limited_total"`
	APIRateLimitedTotal     uint64 `json:"api_rate_limited_total"`
	SignupThrottledTotal    uint64 `json:"signup_throttled_total"`
	GitActiveProcesses      int    `json:"git_active_processes"`
	GitQueuedProcesses      int    `json:"git_queued_processes"`
	GitRejectedTotal        uint64 `json:"git_rejected_total"`
	GitCompletedTotal       uint64 `json:"git_completed_total"`
	GitCompletedMSTotal     uint64 `json:"git_completed_duration_ms_total"`

	// Repo create/import admission pool (#199).
	CreateImportActive      int    `json:"create_import_active"`
	CreateImportQueued      int    `json:"create_import_queued"`
	CreateImportRejected    uint64 `json:"create_import_rejected_total"`
	CreateImportCompleted   uint64 `json:"create_import_completed_total"`
	CreateImportCompletedMS uint64 `json:"create_import_completed_duration_ms_total"`

	// The disk the repo caches are on, runtime, and queue depths.
	// DiskMinFreeBytes / DiskReadOnly surface the low-disk degrade state
	// (#198): the configured low-water mark and whether writes are
	// currently refused. CacheBytes and CacheBudgetBytes are the storage
	// core's repo caches and their budget (GITSTACK_STORAGE_CACHE_BUDGET);
	// both 0 before the core reports.
	DiskTotalBytes   uint64  `json:"disk_total_bytes"`
	DiskFreeBytes    uint64  `json:"disk_free_bytes"`
	DiskUsedPct      float64 `json:"disk_used_pct"`
	DiskMinFreeBytes int64   `json:"disk_min_free_bytes"`
	DiskReadOnly     bool    `json:"disk_read_only"`
	CacheBytes       int64   `json:"storage_cache_bytes"`
	CacheBudgetBytes int64   `json:"storage_cache_budget_bytes"`
	Goroutines       int     `json:"goroutines"`
	HeapAllocBytes   uint64  `json:"heap_alloc_bytes"`
	// AppPoolQueued is how many times a statement on the app database's
	// pools found every connection lent out and queued for one, both
	// pools, since start.
	AppPoolQueued     int64 `json:"app_pool_queued"`
	WebhookQueueDepth int   `json:"webhook_queue_depth"`
	MirrorQueueDepth  int   `json:"mirror_queue_depth"`

	// Reconcile backstop + GitHub quota (#200).
	ReconcileLastRunUnix    int64 `json:"reconcile_last_run_unix"`
	ReconcileLastDurationMS int64 `json:"reconcile_last_duration_ms"`
	ReconcileReposDue       int   `json:"reconcile_repos_due"`
	ReconcileReposSynced    int   `json:"reconcile_repos_synced"`
	ReconcileReposSkipped   int   `json:"reconcile_repos_skipped"`
	ReconcileErrors         int   `json:"reconcile_errors"`
	ReconcileDeferred       int   `json:"reconcile_deferred"`
	GitHubRateRemaining     int   `json:"github_rate_remaining"`
	GitHubRateLimit         int   `json:"github_rate_limit"`
	GitHubRateResetUnix     int64 `json:"github_rate_reset_unix"`
}

// AdminStatus assembles the AdminStatusReport. Entity counts come straight
// from the admin-state core, so a failed read surfaces as an error rather
// than silently reporting zeros; collectHealth deliberately omits these to
// keep the 60s emitter off the write connection. Returns errAdminDisabled
// when no admin DB is wired.
func (s *Server) AdminStatus(ctx context.Context) (*AdminStatusReport, error) {
	q := s.adminQueries()
	if q == nil {
		return nil, errAdminDisabled
	}
	rep, err := adminstate.ServerStatus(ctx, q, db.Describe(s.cfg.AppDB.DatabaseURL))
	if err != nil {
		return nil, err
	}
	snap := s.collectHealth(ctx)

	// Reconcile backstop timing (#200). Zero-valued times are emitted as 0
	// rather than the epoch-negative zero-time Unix value.
	rec := s.reconcileStatus()
	var reconcileLastRunUnix int64
	if !rec.At.IsZero() {
		reconcileLastRunUnix = rec.At.Unix()
	}

	// GitHub quota, read fresh from the provider so an unknown budget reports
	// -1 (not the reconcile snapshot's zero-value, which would read as
	// exhausted before any cycle has run).
	ghRemaining := -1
	var ghLimit int
	var ghResetUnix int64
	if s.ghAppProvider != nil {
		if rl := s.ghAppProvider.RateLimitSnapshot(0); rl.Seen {
			ghRemaining = rl.Remaining
			ghLimit = rl.Limit
			if !rl.Reset.IsZero() {
				ghResetUnix = rl.Reset.Unix()
			}
		}
	}

	return &AdminStatusReport{
		Repos: rep.Repos, Users: rep.Users, Admins: rep.Admins,
		Sessions: rep.Sessions, DB: rep.DB, DBSizeBytes: rep.DBSizeBytes,
		Version:                 buildinfo.Version,
		UptimeSeconds:           snap.UptimeSeconds,
		GitHubAppPendingStates:  snap.GHAppPending,
		GitHubOAuthPendingState: snap.OAuthPending,
		CLIHandshakePending:     snap.CLIPending,
		AuthRateLimitedTotal:    snap.AuthRateLimitedTotal,
		APIRateLimitedTotal:     snap.APIRateLimitedTotal,
		SignupThrottledTotal:    snap.SignupThrottledTotal,
		GitActiveProcesses:      snap.GitActive,
		GitQueuedProcesses:      snap.GitQueued,
		GitRejectedTotal:        snap.GitRejectedTotal,
		GitCompletedTotal:       snap.GitCompletedTotal,
		GitCompletedMSTotal:     snap.GitCompletedMSTotal,
		CreateImportActive:      snap.CreateImportActive,
		CreateImportQueued:      snap.CreateImportQueued,
		CreateImportRejected:    snap.CreateImportRejectedTotal,
		CreateImportCompleted:   snap.CreateImportCompletedTotal,
		CreateImportCompletedMS: snap.CreateImportCompletedMSTotal,
		DiskTotalBytes:          snap.DiskTotalBytes,
		DiskFreeBytes:           snap.DiskFreeBytes,
		DiskUsedPct:             snap.UsedPct(),
		DiskMinFreeBytes:        s.cfg.Limits.MinFreeBytes,
		DiskReadOnly:            !s.storageWritable(),
		CacheBytes:              cacheOf(snap).Bytes,
		CacheBudgetBytes:        cacheOf(snap).Budget,
		Goroutines:              snap.Goroutines,
		HeapAllocBytes:          snap.HeapAllocBytes,
		AppPoolQueued:           snap.AppPool.Queued + snap.AppReadPool.Queued,
		WebhookQueueDepth:       snap.WebhookQueueDepth,
		MirrorQueueDepth:        snap.MirrorQueueDepth,

		ReconcileLastRunUnix:    reconcileLastRunUnix,
		ReconcileLastDurationMS: rec.Duration.Milliseconds(),
		ReconcileReposDue:       rec.Due,
		ReconcileReposSynced:    rec.Synced,
		ReconcileReposSkipped:   rec.Skipped,
		ReconcileErrors:         rec.Errors,
		ReconcileDeferred:       rec.Deferred,
		GitHubRateRemaining:     ghRemaining,
		GitHubRateLimit:         ghLimit,
		GitHubRateResetUnix:     ghResetUnix,
	}, nil
}

// AdminListUsers returns every user with device/session counts and last-seen
// times. Provider form of GET /api/v1/admin/users, shared with the admin UI.
func (s *Server) AdminListUsers(ctx context.Context) ([]adminstate.UserSummary, error) {
	q := s.adminQueries()
	if q == nil {
		return nil, errAdminDisabled
	}
	return adminstate.ListUsers(ctx, q)
}

// AdminUserDetail returns the full report for one user. Provider form of
// GET /api/v1/admin/users/{handle}; adminstate.ErrUserNotFound when absent.
func (s *Server) AdminUserDetail(ctx context.Context, handle string) (*adminstate.UserReport, error) {
	q := s.adminQueries()
	if q == nil {
		return nil, errAdminDisabled
	}
	return adminstate.UserDetail(ctx, q, handle)
}

// AdminListRepos returns every repo, admin-global. Provider form of
// GET /api/v1/admin/repos.
func (s *Server) AdminListRepos(ctx context.Context) ([]adminstate.RepoSummary, error) {
	q := s.adminQueries()
	if q == nil {
		return nil, errAdminDisabled
	}
	return adminstate.ListRepos(ctx, q)
}

// AdminRepoListings returns every repo with its disk size, open-review
// counts, and mirror timing for the admin console's repos table. Expensive
// (see adminstate.ListRepoListings), so the console caches it. Sizes read
// through the storage counter, the same number the plan caps use (the
// git side's report, or the cached walk for a repo with none), so the table
// and the caps agree and a recent push costs no walk.
func (s *Server) AdminRepoListings(ctx context.Context) ([]adminstate.RepoListing, error) {
	q := s.adminQueries()
	if q == nil {
		return nil, errAdminDisabled
	}
	counter := s.storageCounter()
	return adminstate.ListRepoListings(ctx, q, adminRepos{s}, func(ns, name string) int64 {
		return counter.RepoBytesAt(ctx, ns, name)
	})
}

// AdminNamespaceFacts returns namespace -> plan tier, repo count, and org
// flag for the admin console's users and repos tables.
func (s *Server) AdminNamespaceFacts(ctx context.Context) (map[string]adminstate.NamespaceFacts, error) {
	q := s.adminQueries()
	if q == nil {
		return nil, errAdminDisabled
	}
	return adminstate.ListNamespaceFacts(ctx, q)
}

// AdminRepoDetail returns the full report for one repo. Provider form of
// GET /api/v1/admin/repos/{ns}/{name}; adminstate.ErrRepoNotFound when absent.
func (s *Server) AdminRepoDetail(ctx context.Context, ns, name string) (*adminstate.RepoReport, error) {
	q := s.adminQueries()
	if q == nil {
		return nil, errAdminDisabled
	}
	return adminstate.RepoDetail(ctx, q, adminRepos{s}, ns, name)
}

// adminRepos is how the operator reports read repos in the server: through
// the git side.
type adminRepos struct{ s *Server }

// ListReviews implements adminstate.Repos.
func (a adminRepos) ListReviews(ctx context.Context, repo gitserver.RepoID, f store.Filter) ([]*store.Review, error) {
	recs, err := a.s.reviews.ListReviews(ctx, repo, f)
	if err != nil || recs == nil {
		return nil, err
	}
	out := make([]*store.Review, len(recs))
	for i := range recs {
		out[i] = &recs[i].Review
	}
	return out, nil
}

// DiskBytes implements adminstate.Repos: a measurement that fails reads as
// 0, as the walk it replaces did.
func (a adminRepos) DiskBytes(ctx context.Context, repo gitserver.RepoID) int64 {
	n, err := a.s.lifecycle.MeasureRepo(ctx, gitserver.MeasureRequest{Repo: repo, Raw: true})
	if err != nil {
		return 0
	}
	return n
}

// AdminActivity returns recent-usage aggregates (active users, new signups,
// this month's sync ops) for operator surfaces.
func (s *Server) AdminActivity(ctx context.Context) (adminstate.ActivityReport, error) {
	q := s.adminQueries()
	if q == nil {
		return adminstate.ActivityReport{}, errAdminDisabled
	}
	return adminstate.Activity(ctx, q, time.Now())
}

// handleAdminStatus serves GET /api/v1/admin/status via the shared AdminStatus
// assembly.
func (s *Server) handleAdminStatus(w http.ResponseWriter, r *http.Request) {
	rep, err := s.AdminStatus(r.Context())
	if err != nil {
		if errors.Is(err, errAdminDisabled) {
			writeErr(w, http.StatusServiceUnavailable, "admin_disabled", "admin state is not available")
			return
		}
		// A status endpoint must not silently report zeros.
		writeInternalErr(r.Context(), w, "admin_status", err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// handleAdminRepos serves GET /api/v1/admin/repos — all repos, admin-global.
func (s *Server) handleAdminRepos(w http.ResponseWriter, r *http.Request) {
	repos, err := s.AdminListRepos(r.Context())
	if err != nil {
		if errors.Is(err, errAdminDisabled) {
			writeErr(w, http.StatusServiceUnavailable, "admin_disabled", "admin state is not available")
			return
		}
		writeInternalErr(r.Context(), w, "admin_repos", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"repos": repos})
}

// handleAdminRepoGet serves GET /api/v1/admin/repos/{ns}/{name}.
func (s *Server) handleAdminRepoGet(w http.ResponseWriter, r *http.Request) {
	rep, err := s.AdminRepoDetail(r.Context(), chi.URLParam(r, "ns"), chi.URLParam(r, "name"))
	if err != nil {
		switch {
		case errors.Is(err, errAdminDisabled):
			writeErr(w, http.StatusServiceUnavailable, "admin_disabled", "admin state is not available")
		case errors.Is(err, adminstate.ErrRepoNotFound):
			writeErr(w, http.StatusNotFound, "repo_not_found", "no such repo")
		default:
			writeInternalErr(r.Context(), w, "admin_repo", err)
		}
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// handleAdminUsers serves GET /api/v1/admin/users — all users with device and
// session counts.
func (s *Server) handleAdminUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.AdminListUsers(r.Context())
	if err != nil {
		if errors.Is(err, errAdminDisabled) {
			writeErr(w, http.StatusServiceUnavailable, "admin_disabled", "admin state is not available")
			return
		}
		writeInternalErr(r.Context(), w, "admin_users", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": users})
}

// handleAdminUserGet serves GET /api/v1/admin/users/{handle}.
func (s *Server) handleAdminUserGet(w http.ResponseWriter, r *http.Request) {
	rep, err := s.AdminUserDetail(r.Context(), chi.URLParam(r, "handle"))
	if err != nil {
		switch {
		case errors.Is(err, errAdminDisabled):
			writeErr(w, http.StatusServiceUnavailable, "admin_disabled", "admin state is not available")
		case errors.Is(err, adminstate.ErrUserNotFound):
			writeErr(w, http.StatusNotFound, "user_not_found", "no such user")
		default:
			writeInternalErr(r.Context(), w, "admin_user", err)
		}
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// cacheOf is the snapshot's reading of the repo caches, zero without one.
func cacheOf(snap health.Snapshot) health.StorageCache {
	if snap.StorageCache == nil {
		return health.StorageCache{}
	}
	return *snap.StorageCache
}
