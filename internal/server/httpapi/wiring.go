package httpapi

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/account/newaccount"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/account/syncmeter"
	"github.com/alethi-dev/gitstack/internal/server/activity"
	"github.com/alethi-dev/gitstack/internal/server/analytics"
	"github.com/alethi-dev/gitstack/internal/server/automerge"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/entitycache"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/clihandshake"
	"github.com/alethi-dev/gitstack/internal/server/identity/devauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/invites"
	"github.com/alethi-dev/gitstack/internal/server/identity/loginlinks"
	"github.com/alethi-dev/gitstack/internal/server/identity/recoverycodes"
	"github.com/alethi-dev/gitstack/internal/server/identity/scopedtokens"
	"github.com/alethi-dev/gitstack/internal/server/identity/signup"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/issuemail"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/laneci"
	"github.com/alethi-dev/gitstack/internal/server/notices"
	"github.com/alethi-dev/gitstack/internal/server/release"
	"github.com/alethi-dev/gitstack/internal/server/repos/cla"
	"github.com/alethi-dev/gitstack/internal/server/repos/moderation"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/ttlstore"
)

// Optional-dependency wiring. New constructs the Server with only its
// required stores; the serve graft node injects everything else through the
// With* setters below after construction. Handlers that depend on an unwired
// optional dependency degrade to 503 (or no-op) rather than failing at boot.

// WithJobs makes the Start* methods run their jobs on r, the process-wide
// runner the serve graft node shares with the other background jobs. Call
// it before any Start* method.
func (s *Server) WithJobs(r jobs.Runner) {
	s.jobs = r
}

// jobRunner is the runner the Start* methods use. The serve graft node
// wires it with WithJobs before any Start*, so a nil runner is a wiring
// bug: panic at boot rather than run jobs on a runner nobody else sees.
func (s *Server) jobRunner() jobs.Runner {
	if s.jobs == nil {
		panic("httpapi: Start* called before WithJobs")
	}
	return s.jobs
}

// WithGitReads wires the git side's read operations, so the API and the
// UI share one instance. Called by the serve graft node.
func (s *Server) WithGitReads(git gitserver.Reads) {
	s.git = git
}

// WithGitDiffs wires the git side's diff reads, so the API and the UI
// share one instance. Called by the serve graft node.
func (s *Server) WithGitDiffs(d gitserver.Diffs) {
	s.diffs = d
}

// WithRewrites wires the history rewrites. Without it an old commit id
// reads as unknown.
func (s *Server) WithRewrites(rw gitserver.Rewrites) { s.rewrites = rw }

// WithGitHistory wires the git side's history reads, so the API and the
// UI share one instance. Called by the serve graft node.
func (s *Server) WithGitHistory(h gitserver.History) {
	s.history = h
}

// WithGitSearch wires the git side's code search, so the API and the UI
// share one engine and its caches. Called by the serve graft node.
func (s *Server) WithGitSearch(search gitserver.Search) {
	s.search = search
}

// WithGitTransport wires the git side's smart-HTTP transport. Called by
// the serve graft node.
func (s *Server) WithGitTransport(t gitserver.Transport) {
	s.transport = t
}

// WithReviewReads wires the git side's review reads, so the API and the UI
// share one instance. Called by the serve graft node.
func (s *Server) WithReviewReads(reviews gitserver.ReviewReads) {
	s.reviews = reviews
}

// WithStacks wires the git side's stack operations, so the API and the UI
// share one instance whose callbacks reach this server's land gate. Called
// by the serve graft node.
func (s *Server) WithStacks(stacks gitserver.Stacks) {
	s.stacks = stacks
}

// WithCLIHandshake wires the Phase F CLI handshake store. Called by
// the serve graft node. Tests that exercise the begin/claim handlers
// call this directly with an in-memory store.
func (s *Server) WithCLIHandshake(store *clihandshake.Store) {
	s.cliHandshakes = store
}

// WithServerErrorPage installs the UI's 500 responder, which the panic
// recoverer uses for browser and htmx requests. Called through
// uiserver.Options.InstallServerErrorPage when the UI routes mount.
func (s *Server) WithServerErrorPage(fn func(http.ResponseWriter, *http.Request)) {
	s.serverErrorPage = fn
}

// WithDashboardRepos installs the UI's list of the repos on a viewer's
// dashboard, the repos GET /api/v1/me/events follows. Called through
// uiserver.Options.InstallDashboardRepos when the UI routes mount.
func (s *Server) WithDashboardRepos(fn func(ctx context.Context, viewer *users.User) []registry.Repo) {
	s.dashboardRepos = fn
}

// WithBrowserErrorPage installs the UI's HTML error page, which
// browserErrors renders for a browser navigation in place of a JSON error:
// status is the envelope's HTTP status and code its error.code ("" when the
// body named none). The page must not show the envelope's message, which
// can carry internal detail. Called through
// uiserver.Options.InstallBrowserErrorPage when the UI routes mount.
func (s *Server) WithBrowserErrorPage(fn func(w http.ResponseWriter, r *http.Request, status int, code string)) {
	s.browserErrorPage = fn
}

// WithFeedback wires the feedback store consumed by the admin feedback
// endpoints. Called by the serve graft node with the same store the SSR
// feedback pages use.
func (s *Server) WithFeedback(store feedback.Store) {
	s.feedback = store
}

// WithAnalytics wires the PostHog client used for server-side domain
// events (repo_created, review_landed, ...). Called by the serve graft
// node; tests may skip it (captures no-op on the nil client).
func (s *Server) WithAnalytics(c *analytics.Client) {
	s.analytics = c
}

// WithRelease wires the latest-release checker consulted by versionGate.
// Called by the serve graft node; when unset the latest-client header is
// simply not sent.
func (s *Server) WithRelease(c *release.Checker) {
	s.release = c
}

// WithEntityCache hands over the process's cache of app entities, whose
// counters server_health reports. The stores read through it on their own
// (the serve node wraps them); nil, the counters stay 0.
func (s *Server) WithEntityCache(c *entitycache.Cache) { s.entityCache = c }

// WithReadDB wires the app database's read pool, which the health
// snapshot reports on beside the write pool.
func (s *Server) WithReadDB(read *sql.DB) {
	s.readDB = read
}

// WithAdminDB wires the app database's write pool used by the read-only
// /api/v1/admin/* state endpoints. Called by the serve graft node; when
// unset those endpoints return 503 admin_disabled.
func (s *Server) WithAdminDB(sqlDB *sql.DB) {
	s.sqlDB = sqlDB
	// Recovery links and recovery codes live there too.
	s.loginLinks = loginlinks.NewStore(sqlDB)
	s.recoveryCodes = recoverycodes.NewStore(sqlDB)
	// A public repo's block lists and hidden comments, contributors' CLA
	// agreements and the new-account daily limits live in the same
	// database, and so do writers' approvals of a lane's CI.
	s.blocks, s.cla = moderation.New(sqlDB), cla.New(sqlDB)
	s.laneCI = laneci.New(sqlDB)
	var limits newaccount.Limits
	if s.cfg != nil {
		limits = newaccount.Limits{Pushes: s.cfg.Limits.NewAccountDailyPushes, Comments: s.cfg.Limits.NewAccountDailyComments}
	}
	s.newAccounts = newaccount.New(sqlDB, limits)
}

// WithSharedState moves the server's own short-lived sign-in state to pg,
// shared by every server: pending signups, OIDC's begun sign-ins, held
// recovery codes and the recovery code attempt limits. Call it after
// WithAdminDB and before WithOIDC. The other rate limits stay per server:
// they run on hot paths (every API request) or bound floods that the
// shared stores' own caps bound too, so two servers only double them. The other
// sign-in stores (GitHub's states, passkey ceremonies, gs login
// handshakes, GitHub App bounces) are opened by the serve node and handed
// over shared.
func (s *Server) WithSharedState(pg *ttlstore.Postgres) {
	s.sharedState = pg
	s.signups = signup.NewSharedPendingStore(pg, time.Now)
	if s.sqlDB != nil {
		s.recoveryCodes = recoverycodes.NewSharedStore(s.sqlDB, pg)
	}
	s.recoveryCodeIPLimiter = newSharedIPRateLimiter(pg, "ratelimit_recovery_code_ip", time.Now, recoveryCodeIPPerSecond, recoveryCodeIPBurst)
	s.recoveryCodeHandleLimiter = newSharedIPRateLimiter(pg, "ratelimit_recovery_code_handle", time.Now, recoveryCodeHandlePerSecond, recoveryCodeHandleBurst)
}

// WithAutomerge wires the per-branch automerge flag store. Called by the serve
// graft node; when unset the automerge setting endpoint returns 503 and the
// automerge evaluator is a no-op.
func (s *Server) WithAutomerge(store *automerge.Store) {
	s.automerge = store
}

// WithPlans wires the namespace→tier store used for SKU enforcement. When
// unset, planEnforced() returns false and every gate is a no-op.
func (s *Server) WithPlans(store *plans.Store) {
	s.plans = store
}

// WithSyncMeter wires the monthly sync-operation counter. When unset,
// syncQuotaExceeded is always false and every increment is a no-op, so a
// server without it behaves exactly as it did before metering existed.
func (s *Server) WithSyncMeter(m *syncmeter.Meter) {
	s.syncMeter = m
}

// WithActivity wires the contribution chart's recorder: lands and
// approvals are counted on it. Unset counts nothing.
func (s *Server) WithActivity(r *activity.Recorder) {
	s.activity = r
}

// WithCommitIndex wires the chart's commit index: GitHub pulls and
// imports kick it, the land path's callbacks kick it when the default
// branch moves, and the admin endpoint runs it. Unset counts nothing.
func (s *Server) WithCommitIndex(ix *activity.CommitIndex) {
	s.commitIndex = ix
}

// WithBilling wires the Stripe client wrapper. Called by the serve graft
// node; a disabled client (no secret key configured) is still safe to wire
// here since it makes no Stripe calls.
func (s *Server) WithBilling(c *billing.Client) {
	s.billing = c
}

// WithBillingResolver wires the effective-plan resolver that
// namespaceTier, entitlementsForNamespace, the read-only checks and the
// trial gates ask. Unset, every namespace reads as free and writable.
func (s *Server) WithBillingResolver(r *billing.Resolver) {
	s.resolver = r
}

// WithBillingStore wires the billing data store (customers, subscriptions,
// webhook events) consumed by POST /hooks/stripe, StartCheckout,
// and StartPortal/BillingState. Called by the serve graft
// node; when unset the webhook handler returns 503, checkout fails closed,
// StartPortal returns billing.ErrNoBillingCustomer, and BillingState reports
// no customer/subscription.
func (s *Server) WithBillingStore(store *billing.Store) {
	s.billingStore = store
}

// WithBillingApplier wires the Stripe webhook event processor that
// POST /hooks/stripe delegates to after verifying a delivery's signature and
// recording it in billing_events. Called by the serve graft node.
func (s *Server) WithBillingApplier(applier *billing.Applier) {
	s.billingApplier = applier
}

// WithInvites wires the user-to-user invite service. Called by the
// serve graft node; when unset /invite/{token} bounces to the login page
// with err=invite_invalid and the OAuth callback ignores invite cookies.
func (s *Server) WithInvites(svc *invites.Service) {
	s.invites = svc
}

// WithNotices wires the account emails
// (docs/design/2026-11-21-transactional-email.md): the security notices a
// sign-in change sends and the billing sweep's grace warnings. Unset sends
// none.
func (s *Server) WithNotices(n *notices.Notifier) {
	s.notices = n
}

// WithUserCount wires the cheap total-account count probe backing the
// signup user cap and the admin overview's signups-open flag. fetch
// is db.Queries.CountUsers in production; the server caches the result for
// userCountTTL so gate checks never materialize user rows or hammer the store. Called by the serve graft
// node; when unset the cap check fails open (mode-only gate behavior).
func (s *Server) WithUserCount(fetch func(ctx context.Context) (int64, error)) {
	s.userCount = newUserCountCache(fetch, userCountTTL, time.Now)
}

// WithOrgNamespaces enables org-scoped namespaces (GitHub org repo import).
func (s *Server) WithOrgNamespaces(store registry.OrgNamespaceStore) {
	s.orgNamespaces = store
}

// WithOrgMembers wires the org membership store used for owner seeding on
// org creation and the additive membership sync on installation refresh.
func (s *Server) WithOrgMembers(store registry.OrgMemberStore) {
	s.orgMembers = store
}

// WithGitHubOAuth wires the Phase D OAuth dependencies. Called by the
// serve graft node. Tests that don't exercise OAuth can skip this.
func (s *Server) WithGitHubOAuth(cfg githuboauth.Config, client githuboauth.Client, states *githuboauth.PendingStore) {
	s.ghMu.Lock()
	s.ghConfig = cfg
	s.ghClient = client
	s.ghMu.Unlock()
	s.ghStates = states
}

func (s *Server) WithGitHubApp(provider githubapp.Provider, states *githubapp.PendingStore, mirror *githubapp.Mirror) {
	s.ghAppProvider = provider
	s.ghAppStates = states
	s.mirror = mirror
	if mirror != nil && mirror.Managed == nil {
		// The mirror never pushes a GitHub-managed branch; the list lives in
		// the landing policy on the base branch.
		mirror.Managed = func(ctx context.Context, rec registry.Repo) (func(string) bool, error) {
			f, err := s.mirrorPolicy(ctx, &rec)
			if err != nil {
				return nil, err
			}
			return f.GitHubManaged, nil
		}
	}
	if mirror != nil && mirror.OnOutcome == nil {
		// A push GitHub received starts the checks a land was waiting to
		// start on it, and refreshes the branch's check status.
		mirror.OnOutcome = s.mirrorPushed
	}
}

// WithIntegrations wires the repos' integrations with outside services and
// the tokens that belong to them.
func (s *Server) WithIntegrations(st *integrations.Store) { s.integrations = st }

// WithScopedTokens wires the users' scoped tokens
// (docs/design/2026-12-24-scoped-tokens.md): credentials that act as their
// maker in one repo, within their scopes.
func (s *Server) WithScopedTokens(st *scopedtokens.Store) { s.scopedTokens = st }

// WithIssues wires the repos' issue trackers (package issues): the land
// and abandon paths queue a completed stack's closes through it, and the
// issue routes reach a tracker's pages. It reads a stack's reviews through
// this server's git side and the repo of each close through its
// integrations store.
func (s *Server) WithIssues(svc *issues.Service) {
	s.issues = svc.WithCloses(serverStackReads{s}, s.repoByID)
}

// serverStackReads reads a stack's reviews through the server's git side
// as it is wired when it reads, so a later WithReviewReads holds.
type serverStackReads struct{ s *Server }

func (r serverStackReads) Manifest(ctx context.Context, repo gitserver.RepoID, branch string) (*manifest.Manifest, error) {
	return r.s.reviews.Manifest(ctx, repo, branch)
}

func (r serverStackReads) ListReviews(ctx context.Context, repo gitserver.RepoID, filter store.Filter) ([]gitserver.ReviewRecord, error) {
	return r.s.reviews.ListReviews(ctx, repo, filter)
}

// StartIssueCloses runs the job that delivers the closes completed stacks
// queue. No-op without WithIssues.
func (s *Server) StartIssueCloses(ctx context.Context) {
	if s.issues != nil {
		s.issues.StartCloses(ctx, s.jobRunner())
	}
}

// StartIssueEmail runs the job that emails issue subscribers
// (package issuemail). No-op without WithIssues and WithNotices.
func (s *Server) StartIssueEmail(ctx context.Context, sqlDB *sql.DB) {
	if s.issues == nil || s.notices == nil {
		return
	}
	issuemail.New(issuemail.Deps{DB: sqlDB, Issues: s.issues, Users: s.users, RepoByID: s.repoByID,
		Member: s.withOrgMemberships, Sender: s.notices}).Start(ctx, s.jobRunner())
}

// WithChecks wires the neutral CI results the land gate, the review bar
// and the review lists read.
// When r also writes (the checks store), the CI connectors record their
// results through it.
func (s *Server) WithChecks(r checks.Reader) {
	s.checks = r
	if w, ok := r.(checkWriter); ok {
		s.checkWrites = w
	}
}

// WithGitHubInbound enables issue/CI inbound: webhook receiver, write-back,
// and backfill poll. Optional — when unset, /hooks/github and issue write-back
// routes return 503.
func (s *Server) WithGitHubInbound(store githubinbound.Store, wb *githubinbound.WriteBack, poller *githubinbound.Poller, webhookSecret string) {
	s.ghInbound = store
	s.ghWriteBack = wb
	s.ghPoller = poller
	s.ghMu.Lock()
	s.ghWebhookSecret = webhookSecret
	s.ghMu.Unlock()
	// Backstop the real-time push handler: fast-forward ALL branches each
	// poll cycle; see pullAllBranchesFromGitHub for semantics.
	if poller != nil {
		// What the check backstop changes reaches open pages the same way a
		// webhook's result does.
		poller.WithCheckChange(func(ctx context.Context, rec registry.Repo, commitSHAs []string) {
			s.autorevertOnChecks(rec.Namespace, rec.Name, commitSHAs...)
			s.publishChecksUpdated(ctx, rec.Namespace, rec.Name, commitSHAs...)
		})
		poller.WithBranchSync(func(ctx context.Context, rec registry.Repo, full bool) error {
			onGitHub, err := s.pullAllBranchesFromGitHub(ctx, &rec)
			if err != nil {
				return err
			}
			// Backstop dropped check_run deliveries the same way: re-pull each
			// branch head's check state so a stale pending/missing tip self-heals.
			// The poll leaves settled branches out; a resync asks about all.
			return s.reconcileRepoChecks(ctx, &rec, onGitHub, full)
		})
	}
}

// WithWebhookQueue enables async webhook ingest: /hooks/github persists each
// delivery to the queue and returns 202, and a background worker applies it.
// When unset, the handler falls back to synchronous processing. Build the
// worker here so the handler can wake it as soon as the queue is wired.
func (s *Server) WithWebhookQueue(q *githubinbound.WebhookQueue) {
	if q == nil { // sync mode: leave the handler on its synchronous fallback
		return
	}
	s.webhookQueue = q
	s.webhookWorker = githubinbound.NewWorker(q, s.newWebhookReceiver)
}

// StartWebhookWorker launches the drain loop until ctx is done. No-op when no
// queue is wired. Called once by the serve graft node.
func (s *Server) StartWebhookWorker(ctx context.Context) {
	if s.webhookWorker == nil {
		return
	}
	s.jobRunner().Start(ctx, s.webhookWorker.Job())
}

// webhookRetention is how long an applied webhook delivery is kept. GitHub
// redelivers only recent deliveries, so the delivery-id dedupe never needs
// a row this old.
const webhookRetention = 30 * 24 * time.Hour

// StartWebhookRetention runs the daily delete of the applied webhook
// deliveries older than webhookRetention; failed ones stay. No-op when no
// queue is wired. Called once by the serve graft node.
func (s *Server) StartWebhookRetention(ctx context.Context) {
	if s.webhookQueue == nil {
		return
	}
	s.jobRunner().Start(ctx, jobs.Job{
		Name: "webhook-retention", Scope: jobs.Cluster,
		Interval: 24 * time.Hour, Immediate: true,
		Run: func(ctx context.Context) {
			n, err := s.webhookQueue.PruneDone(ctx, time.Now().Add(-webhookRetention))
			if err != nil {
				log.ErrorContext(ctx, "webhook retention: delete applied deliveries", "deleted", n, "err", err)
				return
			}
			if n > 0 {
				log.InfoContext(ctx, "webhook retention: deleted applied deliveries", "deleted", n, "older_than_days", int(webhookRetention.Hours()/24))
			}
		},
	})
}

// actionsSuiteFromFork is the webhook's lookup of a GitHub Actions check
// suite's provenance on ns/name (githubapp.ActionsProvenance). A repo with
// no record, no GitHub link, or a provider that can't tell answers fork,
// known (asking again won't change it).
func (s *Server) actionsSuiteFromFork(ctx context.Context, ns, name, sha string, suiteID int64) (fork, known bool) {
	rec, ok := s.repos.Get(ctx, ns, name)
	if !ok || !rec.GitHubLink.Configured() || s.ghAppProvider == nil {
		return true, true
	}
	ap, ok := githubapp.Current(s.ghAppProvider).(githubapp.ActionsProvenance)
	if !ok {
		return true, true
	}
	return ap.ActionsSuiteFromFork(ctx, rec.GitHubLink, sha, suiteID)
}

// newWebhookReceiver builds a Receiver wired to this server's resolve,
// materialize, synced-comment SSE, and automerge-on-CI hooks. Used by both the
// synchronous handler fallback and the async worker, so processing is identical
// either way. Hooks read server fields lazily, so wiring order doesn't matter.
func (s *Server) newWebhookReceiver() *githubinbound.Receiver {
	resolve := func(ctx context.Context, repoID, installationID int64) (string, string, bool) {
		rec, ok := s.repos.ByGitHubRepoID(ctx, repoID)
		if !ok {
			return "", "", false
		}
		// The delivery must come from the installation the repo is linked
		// through: a repository id is GitHub's, and an event about it from
		// any other installation (or none) is not this link's to apply.
		if installationID != rec.GitHubLink.InstallationID {
			log.WarnContext(ctx, "github webhook: the delivery's installation is not the repo link's; ignoring it",
				"repo", rec.QualifiedName(), "github_repo_id", repoID,
				"installation", installationID, "link_installation", rec.GitHubLink.InstallationID)
			return "", "", false
		}
		if s.ghPoller != nil {
			s.reconcileMarkActive(rec.Namespace, rec.Name)
		}
		return rec.Namespace, rec.Name, true
	}
	var materialize func(ctx context.Context, ns, name string, number int, push *gitserver.PullRequestPush) error
	if s.pullRequests != nil {
		materialize = MaterializeFunc(s.repos, s.pullRequests, s.prMaterialized)
	}
	recv := githubinbound.NewReceiverWithMaterializer(s.webhookSecret(), s.ghInbound, resolve, materialize)
	recv.WithReviewActivity(s.publishSyncedCommentActivity)
	// A PR opened on a public repo's mirror is closed and pointed at lanes.
	recv.WithPRRedirect(s.redirectPullRequest)
	// A GitHub Actions check run is a fork's when its workflow run's head
	// repository is not the repo; anything that can't be asked is a fork's.
	recv.WithActionsProvenance(s.actionsSuiteFromFork)
	// A run a GitHub builder's check request started answers that request.
	recv.WithActionsCheck(s.recordActionsResult)
	// A CI status change can make an automerge stack eligible; re-evaluate the
	// repo's enabled branches off the processing path. It also changes what
	// the stacks page and the commit's review pages show, so they hear it.
	recv.WithCheckActivity(func(ctx context.Context, ns, name, commitSHA string) {
		go s.evaluateRepoAutomerge(context.Background(), ns, name)
		// A red on a land's commit is the auto-revert watcher's to judge.
		s.autorevertOnChecks(ns, name, commitSHA)
		s.publishChecksUpdated(ctx, ns, name, commitSHA)
	})
	// A push to the default branch on GitHub (e.g. a PR merged there directly)
	// advances the bare repo's land base off the processing path, and a push
	// to a GitHub-managed branch moves GitStack's copy to match.
	recv.WithBranchSync(func(ctx context.Context, ns, name, ref, after string) {
		go s.syncBranchFromGitHub(context.Background(), ns, name, ref)
	})
	// A tag created on GitHub comes into GitStack; one deleted there is
	// only logged. Off the processing path like the branch sync: the fetch
	// waits on the repo lock.
	recv.WithTagSync(func(ctx context.Context, ns, name, tag, after string) {
		go s.syncTagFromGitHub(context.Background(), ns, name, tag, after)
	})
	// A branch deleted on GitHub (usually on PR merge) is deleted on the forge
	// too when that loses nothing; see followGitHubBranchDelete. Off the
	// processing path like the branch sync above: it waits on the repo lock,
	// which a reconcile fetch can hold for a while.
	recv.WithBranchDelete(func(ctx context.Context, ns, name, ref, before string) {
		go s.followGitHubBranchDelete(context.Background(), ns, name, ref, before)
	})
	// Nearly every push delivery is the echo of GitStack's own mirror push;
	// those the forge already matches skip the fetch. The App pushes as its
	// bot account, "<slug>[bot]", and the slug is configuration the App
	// cannot run without (its install URL is built from it).
	if slug := s.appSlug(); slug != "" {
		recv.WithOwnPushes(slug+"[bot]", s.forgeMatchesPush)
	}
	// A GitHub installation change (e.g. newly-accepted permissions) invalidates
	// any cached installation token — drop it so the next mirror push mints a
	// token with the new grants, no restart required.
	recv.WithInstallationChange(func(ctx context.Context, installationID int64) {
		if s.ghAppProvider != nil {
			s.ghAppProvider.ForgetInstallation(installationID)
		}
	})
	// A ruleset or branch protection change on GitHub makes the cached
	// protection reading stale; drop it so the repo home re-reads GitHub on
	// its next view instead of up to githubapp.ProtectionTTL later.
	recv.WithRuleChange(func(ctx context.Context, installationID int64, owner, repo string) {
		if s.ghAppProvider != nil {
			s.ghAppProvider.ForgetBranchProtection(installationID, owner, repo)
		}
	})
	// A member who left a GitHub org, or stopped being an admin of it, loses
	// the org membership GitHub gave them here.
	recv.WithOrgMembership(s.applyGitHubOrgMemberEvent)
	// Deliveries carry the repo's star count; record it for the repo pages.
	recv.WithRepoStats(s.recordGitHubStats)
	// A repository renamed or transferred on GitHub: the link follows it.
	recv.WithRepositoryMoved(s.followGitHubRepoName)
	// SYNC OPERATION 2 of 2: one inbound GitHub mirror event.
	//
	// Hung off WithApplied, not off resolve. resolve runs before every branch's
	// store write, so a delivery whose write kept failing was metered once per
	// retry attempt -- five operations for one event that never persisted --
	// and an event dropped after resolve (a check with no SHA, a push for a
	// deleted ref) was metered and then discarded. WithApplied fires only after
	// the write landed, so one delivery costs exactly one operation.
	//
	// COUNTED BUT NEVER THROTTLED, unlike a push. A webhook is not the
	// namespace's request to refuse: GitHub would redeliver, and dropping the
	// event would desync the mirror rather than slow anyone down. Over-quota
	// pressure surfaces on the namespace's own pushes, which is where the user
	// can act on it.
	//
	// context.Background() is right here and needs no WithoutCancel: this runs
	// on the webhook worker goroutine, not a request, so there is no client
	// connection whose close could cancel the write.
	recv.WithApplied(func(ns, name string) {
		s.recordSyncOps(context.Background(), ns, syncmeter.KindMirror, 1)
	})
	return recv
}

// forgeMatchesPush reports whether ns/name already matches a push GitHub
// reported: after is reachable from the forge's ref (its tip or an ancestor
// of it), or, for a deletion (after all zeros), the forge lacks the branch. Any doubt (an unknown repo, a commit
// the forge does not have, a failed read) answers false, so the push is
// synced as usual.
func (s *Server) forgeMatchesPush(ctx context.Context, ns, name, ref, after string) bool {
	rec, ok := s.repos.Get(ctx, ns, name)
	if !ok || s.git == nil {
		return false
	}
	if after == githubapp.ZeroSHA {
		forge, err := s.git.Refs(ctx, repoID(rec))
		if err != nil {
			return false
		}
		branch := strings.TrimPrefix(ref, "refs/heads/")
		for _, b := range forge.Branches {
			if b.Name == branch {
				return false
			}
		}
		return true
	}
	n, err := s.git.CountCommits(ctx, repoID(rec), []gitserver.CommitRange{{Include: after, Exclude: ref}})
	return err == nil && len(n) == 1 && n[0] == 0
}

// admitInboundFetch is the check a fetch from GitHub into ns/name passes
// before it writes objects; what names the fetching path in the log lines.
func (s *Server) admitInboundFetch(ctx context.Context, ns, name, what string) error {
	if err := repo.Validate(ns, name); err != nil {
		return err
	}
	// An archived repo takes no branches, tags or pull requests from
	// GitHub: they would write to it.
	if rec, ok := s.repos.Get(ctx, ns, name); ok && rec.Archived() {
		return fmt.Errorf("%s/%s is archived, so it is read-only", ns, name)
	}
	// Per-repo size cap: skip rather than grow a repo already at
	// its cap; the operator raising the cap or shrinking the repo is
	// what unblocks it, and the next webhook or reconcile retries.
	if _, over := s.receivePackCap(ctx, ns, name, false); over != nil {
		log.WarnContext(ctx, what+": fetch skipped, repository at its size cap",
			"repo", ns+"/"+name, "plan_cap", over.plan,
			"limit", over.limit, "used", over.used)
		return fmt.Errorf("repository %s/%s: %s", ns, name, repoOverCapAPIMsg(over))
	}
	// Low-disk read-only mode: the fetch writes objects, so it
	// must not run while the volume is below its free-space low-water
	// mark. The next webhook or reconcile retries once space frees.
	if !s.storageWritable() {
		log.WarnContext(ctx, what+": fetch skipped, data volume low on free space",
			"repo", ns+"/"+name)
		return fmt.Errorf("%s/%s: %s", ns, name, storageReadOnlyAPIMsg)
	}
	return nil
}

// WithGitHubMaterializer wires the git side's PR operations, used by the
// eject handler and the webhook receiver, and cb, the app's answers to
// their callbacks. Kept as a sibling of WithGitHubInbound rather than
// extending its signature so the existing inbound wiring stays stable.
// Optional — when unset, /reviews/{id}/eject returns 503.
//
// The PR-head fetch writes objects into the bare repo just like a push, so
// this wiring also installs its fetch admission gate in cb: the cap check
// lives on the Server, and cb is shared with the backfill poller, so gating
// it here covers the webhook and poller paths alike.
func (s *Server) WithGitHubMaterializer(prs gitserver.PullRequests, cb *gitcallbacks.PullRequests) {
	s.pullRequests = prs
	// The backfill poller materializes too (a dropped webhook, an import's
	// open PRs); route it through the same hook so what it changes reaches
	// open review pages like a webhook's result does.
	if s.ghPoller != nil && prs != nil {
		// No webhook vouches for what the poller syncs: a push it finds
		// first records no pusher.
		materialize := MaterializeFunc(s.repos, prs, s.prMaterialized)
		s.ghPoller.WithMaterializer(func(ctx context.Context, ns, name string, number int) error {
			return materialize(ctx, ns, name, number, nil)
		})
	}
	if cb == nil {
		return
	}
	cb.SetFetchGate(func(ctx context.Context, ns, name string) error {
		return s.admitInboundFetch(ctx, ns, name, "pr materialize")
	})
	// After every fetch attempt, drop the cached repo size so the next push
	// admission re-measures: the gate above just SEEDED the cache,
	// and the fetch may have written objects, even when it failed. Same
	// placement rationale as the invalidates after PullFromGitHub in
	// repos_pull.go.
	cb.SetFetchDone(func(ns, name string) {
		if err := repo.Validate(ns, name); err == nil {
			s.storageCounter().Invalidate(ns, name)
		}
	})
}

// MaterializeFunc adapts prs to the materialize hook the webhook receiver
// and the backfill poller take, naming the repo by its id from repos, and
// hands what each call changed to announce (nil-safe). A failed call can
// still have changed something before it failed, so the change is
// announced either way. push is the head move a webhook reports, nil for
// the poller (gitserver.PullRequests.MaterializePR).
func MaterializeFunc(repos registry.Store, prs gitserver.PullRequests, announce func(ctx context.Context, ns, name string, change gitserver.StackChange)) func(ctx context.Context, ns, name string, number int, push *gitserver.PullRequestPush) error {
	return func(ctx context.Context, ns, name string, number int, push *gitserver.PullRequestPush) error {
		change, err := prs.MaterializePR(ctx, registry.LookupRepoID(ctx, repos, ns, name), number, push)
		if announce != nil {
			announce(ctx, ns, name, change)
		}
		return err
	}
}

// WithDevAuth toggles the Phase E stub-IdP route. Called by the serve
// graft node from cfg.Auth.DevAuth. Tests flip it directly. The route
// is mounted at most once — calling WithDevAuth(true) a second time is
// a no-op (chi panics on duplicate routes).
func (s *Server) WithDevAuth(enabled bool) {
	s.devAuth = enabled
	s.mountDevAuthRoute()
}

// mountDevAuthRoute registers POST /auth/dev/login when s.devAuth is true.
// Idempotent: calling it twice with the same flag value is a no-op (chi
// would panic on a duplicate route). Unmount-on-toggle is NOT supported —
// dev_auth is a boot-time switch per the spec's dev_auth boundary table.
func (s *Server) mountDevAuthRoute() {
	if !s.devAuth || s.devAuthMounted {
		return
	}
	// Anonymous: cross-origin protection stands in for the session CSRF
	// token, so another site cannot sign a browser in.
	s.router.Post("/auth/dev/login", crossOriginProtected(devauth.HandleDevLogin(s.users, s.mintDevSession)))
	s.devAuthMounted = true
}

// mintDevSession is dev login's session: the one mint, as sign_in_method
// dev.
func (s *Server) mintDevSession(w http.ResponseWriter, r *http.Request, u *users.User) (*users.User, error) {
	return s.mintSession(w, r, sessionMint{
		User: u, Method: signInDev, Event: "login", Props: map[string]any{"method": "browser"},
	})
}

// adminAccounts returns the bootstrap-admin set (GITSTACK_ADMIN_ACCOUNTS).
// Tolerates the nil cfg some tests construct the server with.
func (s *Server) adminAccounts() users.AdminAccounts {
	if s.cfg == nil {
		return users.AdminAccounts{}
	}
	return users.AdminAccounts{GitHubIDs: s.cfg.Auth.AdminGitHubIDs, ULIDs: s.cfg.Auth.AdminULIDs}
}

// WithNewAccounts replaces the new-account daily limits WithAdminDB built
// from the config, for tests that need others.
func (s *Server) WithNewAccounts(l *newaccount.Limiter) {
	s.newAccounts = l
}

// Blocks and NewAccounts are the stores the git side's callbacks share
// with the API (WithAdminDB builds them).
func (s *Server) Blocks() *moderation.Store        { return s.blocks }
func (s *Server) NewAccounts() *newaccount.Limiter { return s.newAccounts }
