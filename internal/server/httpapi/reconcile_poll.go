package httpapi

import (
	"context"
	"math/rand/v2"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/cirun"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// The reconcile backstop re-syncs GitHub-linked repos to catch webhook
// deliveries GitHub dropped or that exhausted the async worker's retries.
// Each due repo also gets a push-state reconcile pass (push_state.go), so
// dangling patchset state on a repo no one is pushing to is repaired on the
// same cadence (issue #266).
// Rather than re-sync every linked repo on a fixed 15m tick (cost linear in
// repo count, a thundering herd at the tick, and quota burn that competes with
// live user traffic), each repo carries its own next-due time and poll
// interval. A fast tick processes only the repos that are due, staggered, then
// reschedules each by whether its last sync found activity: active repos stay
// hot at the base interval, quiet repos back off toward a cap. Steady-state
// work then scales with churn, not total repo count. Issue #200.

// reconcileBaseInterval is the poll interval for an active repo (one whose last
// sync found changes) and the initial interval for a newly-seen repo.
const reconcileBaseInterval = 15 * time.Minute

var (
	// reconcileTickInterval is how often the scheduler wakes to process due
	// repos. Much shorter than the base interval so per-repo due times spread
	// across the window instead of bursting at one tick. A var so tests can
	// drive ticks explicitly.
	reconcileTickInterval = 1 * time.Minute

	// reconcileIntervalCap bounds the backoff: a repo that stays quiet is still
	// polled at least this often, preserving the webhook backstop for repos
	// that are simply idle rather than dead. A var for tests.
	reconcileIntervalCap = 60 * time.Minute

	// reconcileStagger spaces per-repo syncs within a tick so a burst of due
	// repos can't hit the GitHub rate-limit bucket all at once. A var so tests
	// can zero it.
	reconcileStagger = 500 * time.Millisecond

	// reconcileRateFloor is the absolute floor of an installation's GitHub REST
	// remaining-request budget below which its repos are skipped this cycle to
	// spare live user traffic. The effective reserve is the larger of this floor
	// and 10% of the installation's ceiling. A var for tests.
	reconcileRateFloor = 100

	// reconcileNow returns the current time; a var so tests can pin the clock.
	reconcileNow = time.Now

	// reconcileJitter returns a pseudo-random duration in [0, window), used to
	// spread per-repo due times so repos synced together do not re-cluster one
	// interval later. A var so tests can make scheduling deterministic (return
	// 0 disables jitter). A window <= 0 yields 0.
	reconcileJitter = func(window time.Duration) time.Duration {
		if window <= 0 {
			return 0
		}
		return rand.N(window)
	}
)

// reconcileEntry is one repo's adaptive schedule.
type reconcileEntry struct {
	interval time.Duration // current backoff interval
	nextDue  time.Time     // earliest time this repo should be synced again
}

// reconcileSnapshot summarizes the most recent reconcile cycle for
// /admin/status. The zero value means no cycle has run yet.
type reconcileSnapshot struct {
	At       time.Time     // when the cycle started
	Duration time.Duration // wall-clock the cycle took
	Due      int           // repos due this cycle
	Synced   int           // repos actually synced this cycle
	Skipped  int           // linked repos not due this cycle
	Errors   int           // per-repo sync errors this cycle

	// GitHub quota, captured at the end of the cycle.
	Deferred        int       // repos skipped this cycle for a low installation budget
	GitHubRemaining int       // last observed remaining budget; -1 = unknown
	GitHubLimit     int       // last observed budget ceiling
	GitHubReset     time.Time // when the primary budget refills
}

// StartReconcilePoll runs the backstop reconcile loop until ctx is done. No-op
// when inbound is not wired. Called once by the serve graft node.
func (s *Server) StartReconcilePoll(ctx context.Context) {
	if s.ghPoller == nil {
		return
	}
	s.jobRunner().Start(ctx, jobs.Job{
		Name:     "github-reconcile-poll",
		Scope:    jobs.Cluster,
		Interval: reconcileTickInterval,
		Run:      s.reconcileOnce,
	})
}

// reconcileOnce processes one scheduler tick: it syncs the GitHub-linked repos
// whose next-due time has arrived (staggered), reschedules each by its activity,
// and records a summary for /admin/status. Repos not yet due are left for a
// later tick.
func (s *Server) reconcileOnce(ctx context.Context) {
	start := reconcileNow()
	due, linked := s.reconcileDueRepos(ctx, start)

	synced, errCount, deferred := 0, 0, 0
	for _, rec := range due {
		// GitHub App rate limits are per installation, so skip only the repos
		// whose own installation budget is low rather than yielding the whole
		// cycle. A busy installation can't starve reconcile for the others, and a
		// live app-wide secondary(429) cooldown reads low for every installation
		// so every repo defers. A deferred repo leaves its nextDue unchanged, so
		// it is retried next tick with no Sync call and no quota burn.
		if s.reconcileInstallationLow(rec.GitHubLink.InstallationID) {
			deferred++
			continue
		}
		if !s.reconcileRepo(ctx, rec) {
			errCount++
		}
		synced++
		if !reconcileSleep(ctx, reconcileStagger) {
			break // ctx cancelled mid-cycle (shutdown); record what we did.
		}
	}

	snap := reconcileSnapshot{
		At:       start,
		Duration: reconcileNow().Sub(start),
		Due:      len(due),
		Synced:   synced,
		Skipped:  linked - len(due),
		Errors:   errCount,
		Deferred: deferred,
	}
	s.reconcileFillRateLimit(&snap)
	s.reconcileRecord(snap)
}

// reconcileRepo syncs one due repo and runs its per-repo passes, under a
// root span of its own ("job.github-reconcile-poll", attribute repo), so
// the repo's GitHub calls and database work read as one trace rather than
// a loose "HTTP GET" root per call. false means the sync failed.
func (s *Server) reconcileRepo(ctx context.Context, rec registry.Repo) bool {
	ctx, end := tracing.Root(ctx, "job.github-reconcile-poll", attribute.String("repo", rec.QualifiedName()))
	defer end()
	changed, err := s.ghPoller.Sync(ctx, rec)
	if err != nil {
		log.WarnContext(ctx, "reconcile poll", "repo", rec.QualifiedName(), "err", err)
	}
	// An errored sync could not confirm activity; treat it as no-change so a
	// persistently failing repo backs off instead of hammering GitHub.
	s.reconcileReschedule(rec, err == nil && changed > 0, reconcileNow())
	// An archived repo pushes nothing to GitHub and runs no CI; its GitHub
	// issues, pull requests and checks above still follow GitHub's.
	if !rec.Archived() {
		s.reconcileRetryMirror(ctx, rec)
		s.reconcileCIRequests(ctx, rec)
	}
	s.reconcilePushStateForRepo(ctx, rec)
	s.reconcileGitHubStats(ctx, rec)
	return err == nil
}

// reconcileRetryMirror re-enqueues leased mirror pushes for the repo's failing
// per-ref outcomes, so a transient push failure self-heals on the same backstop
// cadence that already covers dropped webhooks (#248). Enqueue-only: the pushes
// drain on the repo's serialized mirror queue with their own bounded contexts,
// so a slow or dead GitHub never stalls the reconcile cycle, and drain logs any
// outcome that fails again. A genuine revocation keeps failing under its lease
// and the mirror-failing surfaces stay honest.
func (s *Server) reconcileRetryMirror(ctx context.Context, rec registry.Repo) {
	if s.mirror == nil || s.cfg == nil || !rec.GitHubLink.MirrorEnabled {
		return
	}
	tickets, err := s.mirror.RetryFailing(ctx, rec)
	if err != nil {
		log.WarnContext(ctx, "reconcile mirror retry", "repo", rec.QualifiedName(), "err", err)
		return
	}
	if len(tickets) > 0 {
		log.InfoContext(ctx, "reconcile mirror retry enqueued", "repo", rec.QualifiedName(), "refs", len(tickets))
	}
}

// reconcileCIRequests backstops the CI request sweeps the write paths run
// (land, abandon, rebase, split, fold, push): whatever path left a request
// stale, its GitHub branch is deleted within one reconcile interval, and a
// deletion that failed is retried.
func (s *Server) reconcileCIRequests(ctx context.Context, rec registry.Repo) {
	if s.cfg == nil {
		return
	}
	cirun.Sweep(ctx, s.github, rec, s.mirror)
}

// reconcileRateLimitLow reports whether an installation's budget is low enough
// to skip its repos this cycle, reserving the larger of the absolute floor and
// 10% of the ceiling for live user traffic. An unknown reading, or one whose
// window has already reset (a stale frozen low Remaining GitHub has since
// refilled), never suppresses the backstop.
func reconcileRateLimitLow(rl githubapp.RateLimit, now time.Time) bool {
	if !rl.Seen || !rl.Reset.After(now) {
		return false // unknown, or a stale reading past its reset window: never suppress the backstop
	}
	reserve := reconcileRateFloor
	if tenth := rl.Limit / 10; tenth > reserve {
		reserve = tenth
	}
	return rl.Remaining <= reserve
}

// reconcileInstallationLow reports whether the GitHub App installation's budget
// is below the reserve, so this cycle should skip that installation's repos. A
// live app-wide secondary(429) cooldown reads low for every installation.
func (s *Server) reconcileInstallationLow(installationID int64) bool {
	if s.ghAppProvider == nil {
		return false
	}
	return reconcileRateLimitLow(s.ghAppProvider.RateLimitSnapshot(installationID), reconcileNow())
}

// reconcileFillRateLimit copies the provider's latest GitHub budget reading into
// the cycle snapshot. GitHubRemaining is -1 when the budget is unknown (no
// provider wired, or no response observed yet).
func (s *Server) reconcileFillRateLimit(snap *reconcileSnapshot) {
	snap.GitHubRemaining = -1
	if s.ghAppProvider == nil {
		return
	}
	rl := s.ghAppProvider.RateLimitSnapshot(0)
	if !rl.Seen {
		return
	}
	snap.GitHubRemaining = rl.Remaining
	snap.GitHubLimit = rl.Limit
	snap.GitHubReset = rl.Reset
}

// reconcileDueRepos returns the GitHub-linked repos due for a sync at now, plus
// the total linked-repo count (for the skipped tally). The seeded demo repo is
// left out: its GitHub link is fake (it exists so the tour can show a mirrored
// PR), so every sync would fail with "installation required". It lazily seeds a
// schedule entry for each newly-seen repo at a jittered offset within the base
// interval, so a fresh fleet spreads across the window rather than bursting on
// the first tick, and prunes entries for repos that were unlinked or removed.
func (s *Server) reconcileDueRepos(ctx context.Context, now time.Time) (due []registry.Repo, linked int) {
	s.reconcileMu.Lock()
	defer s.reconcileMu.Unlock()
	if s.reconcileDue == nil {
		s.reconcileDue = make(map[string]reconcileEntry)
	}
	seen := make(map[string]bool)
	for _, rec := range s.repos.List(ctx) {
		if !rec.GitHubLink.Configured() || demoseed.IsDemo(rec.Namespace, rec.Name) {
			continue
		}
		linked++
		key := rec.QualifiedName()
		seen[key] = true
		e, ok := s.reconcileDue[key]
		if !ok {
			e = reconcileEntry{
				interval: reconcileBaseInterval,
				nextDue:  now.Add(reconcileJitter(reconcileBaseInterval)),
			}
			s.reconcileDue[key] = e
		}
		if !e.nextDue.After(now) {
			due = append(due, rec)
		}
	}
	for key := range s.reconcileDue {
		if !seen[key] {
			delete(s.reconcileDue, key)
		}
	}
	return due, linked
}

// reconcileReschedule advances a repo's schedule after a sync. On activity the
// interval resets to the base to keep the repo hot; with no activity it doubles
// up to the cap to back a quiet repo off. A jittered forward offset de-clusters
// repos that were synced together so they do not all come due again at the same
// tick.
func (s *Server) reconcileReschedule(rec registry.Repo, active bool, now time.Time) {
	s.reconcileMu.Lock()
	defer s.reconcileMu.Unlock()
	if s.reconcileDue == nil {
		s.reconcileDue = make(map[string]reconcileEntry)
	}
	key := rec.QualifiedName()
	e := s.reconcileDue[key]
	switch {
	case active || e.interval <= 0:
		e.interval = reconcileBaseInterval
	default:
		e.interval *= 2
		if e.interval > reconcileIntervalCap {
			e.interval = reconcileIntervalCap
		}
	}
	e.nextDue = now.Add(e.interval + reconcileJitter(e.interval/4))
	s.reconcileDue[key] = e
}

// reconcileMarkActive brings a repo back to the base cadence after inbound
// webhook activity, so a repo kept current by webhooks does not silently relax
// its backstop. Caps the next sync at the base interval (plus jitter) and only
// ever pulls nextDue earlier, so a burst of high-frequency deliveries cannot
// force a full Sync every tick; creates the entry (seeded at now+base+jitter)
// if a webhook arrives before the first schedule seed.
func (s *Server) reconcileMarkActive(namespace, name string) {
	key := namespace + "/" + name
	now := reconcileNow()
	s.reconcileMu.Lock()
	defer s.reconcileMu.Unlock()
	if s.reconcileDue == nil {
		s.reconcileDue = make(map[string]reconcileEntry)
	}
	e, ok := s.reconcileDue[key]
	e.interval = reconcileBaseInterval
	// A webhook-covered repo must not back off past base, but a burst of
	// high-frequency deliveries (check_run/status/push all reach resolve())
	// must not force a full Sync every tick. The delivery already Upserted its
	// own data; the backstop only needs to catch DROPPED deliveries, which
	// never reach this path. Cap the next sync at base (jittered to de-cluster
	// repos that go active together) and only ever pull nextDue earlier.
	latest := now.Add(reconcileBaseInterval + reconcileJitter(reconcileBaseInterval/4))
	if !ok || e.nextDue.After(latest) {
		e.nextDue = latest
	}
	s.reconcileDue[key] = e
}

// reconcileRecord stores the latest cycle summary under the shared mutex.
func (s *Server) reconcileRecord(snap reconcileSnapshot) {
	s.reconcileMu.Lock()
	s.reconcileLast = snap
	s.reconcileMu.Unlock()
}

// reconcileStatus returns a copy of the last cycle summary under the shared
// mutex, for the admin status endpoint.
func (s *Server) reconcileStatus() reconcileSnapshot {
	s.reconcileMu.Lock()
	defer s.reconcileMu.Unlock()
	return s.reconcileLast
}

// reconcileSleep waits for d or until ctx is done. It returns false when ctx was
// cancelled (the caller should stop the cycle), true otherwise.
func reconcileSleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
