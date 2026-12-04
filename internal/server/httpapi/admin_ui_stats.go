package httpapi

import (
	"context"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminhealth"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
)

// Admin console fact providers. Each returns typed facts for the /admin
// overview and its health roll-up (internal/server/adminhealth); the node
// layer injects them into uiserver.Options. All read through the same
// AdminStatus / AdminActivity assemblies the JSON API serves, so the console
// and gsadmin cannot drift.

// AdminSignupCapacityFacts reads the signup-capacity facts: the effective
// mode, whether an arbitrary new visitor could sign up right now (mode open,
// OAuth wired, cap headroom), the account count, and the cap. Modes come from
// static config; the count comes from the same TTL-cached counter the gate
// consults, so the overview and the gate agree.
func (s *Server) AdminSignupCapacityFacts(ctx context.Context) adminhealth.Signup {
	mode := s.signupMode()
	if mode == "" {
		// The gate treats an empty mode as open (signup.Gate.OpenMode).
		mode = "open"
	}
	users := int64(-1)
	if n, err := s.userCount.Count(ctx); err == nil {
		users = n
	}
	return adminhealth.Signup{
		Mode:  mode,
		Open:  s.signupsOpen(ctx),
		Users: users,
		Cap:   s.cfg.Auth.SignupUserCap,
	}
}

// AdminHealthStatus reads the AdminStatus assembly as the typed facts the
// admin console's health roll-up and overview render from. Same source as
// the JSON endpoint, so the console and gsadmin cannot drift.
func (s *Server) AdminHealthStatus(ctx context.Context) (*adminhealth.Status, error) {
	rep, err := s.AdminStatus(ctx)
	if err != nil {
		return nil, err
	}
	st := &adminhealth.Status{
		Users:                rep.Users,
		Repos:                rep.Repos,
		DiskTotalBytes:       rep.DiskTotalBytes,
		DiskFreeBytes:        rep.DiskFreeBytes,
		DiskUsedPct:          rep.DiskUsedPct,
		DiskMinFreeBytes:     rep.DiskMinFreeBytes,
		DiskReadOnly:         rep.DiskReadOnly,
		CacheBytes:           rep.CacheBytes,
		CacheBudgetBytes:     rep.CacheBudgetBytes,
		DBSizeBytes:          rep.DBSizeBytes,
		GitActive:            rep.GitActiveProcesses,
		GitQueued:            rep.GitQueuedProcesses,
		GitRejected:          rep.GitRejectedTotal,
		CreateImportActive:   rep.CreateImportActive,
		CreateImportQueued:   rep.CreateImportQueued,
		CreateImportRejected: rep.CreateImportRejected,
		WebhookQueueDepth:    rep.WebhookQueueDepth,
		MirrorQueueDepth:     rep.MirrorQueueDepth,
		AuthRateLimited:      rep.AuthRateLimitedTotal,
		APIRateLimited:       rep.APIRateLimitedTotal,
		SignupThrottled:      rep.SignupThrottledTotal,
		DBPoolQueued:         rep.AppPoolQueued,
		// The backstop only runs with GitHub inbound wired (StartReconcilePoll
		// is a no-op otherwise); without it "never ran" is by design.
		ReconcileEnabled:  s.ghPoller != nil,
		ReconcileDuration: time.Duration(rep.ReconcileLastDurationMS) * time.Millisecond,
		ReconcileErrors:   rep.ReconcileErrors,
		GitHubRemaining:   rep.GitHubRateRemaining,
		GitHubLimit:       rep.GitHubRateLimit,

		ReviewDataConfigError: s.reviewDataProblem,
		ReservedNamespaces:    s.ReservedNamespaceHolders(ctx),
	}
	if clientip.Watched.Misconfigured() {
		st.ProxyMisconfigured = clientip.MisconfiguredMessage
	}
	if s.reviewCatchupFailing != nil {
		if n, err := s.reviewCatchupFailing(ctx); err == nil {
			st.ReviewCatchupFailing = n
		}
	}
	if rep.ReconcileLastRunUnix > 0 {
		st.ReconcileLastRun = time.Unix(rep.ReconcileLastRunUnix, 0)
	}
	if rep.GitHubRateResetUnix > 0 {
		st.GitHubReset = time.Unix(rep.GitHubRateResetUnix, 0)
	}
	return st, nil
}
