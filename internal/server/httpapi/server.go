package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/newaccount"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/account/reposizes"
	"github.com/alethi-dev/gitstack/internal/server/account/storage"
	"github.com/alethi-dev/gitstack/internal/server/account/syncmeter"
	"github.com/alethi-dev/gitstack/internal/server/activity"
	"github.com/alethi-dev/gitstack/internal/server/analytics"
	"github.com/alethi-dev/gitstack/internal/server/automerge"
	"github.com/alethi-dev/gitstack/internal/server/autorevert"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/entitycache"
	"github.com/alethi-dev/gitstack/internal/server/errcount"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/findings"
	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/health"
	"github.com/alethi-dev/gitstack/internal/server/identity/clihandshake"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/invites"
	"github.com/alethi-dev/gitstack/internal/server/identity/loginlinks"
	"github.com/alethi-dev/gitstack/internal/server/identity/passkeys"
	"github.com/alethi-dev/gitstack/internal/server/identity/recoverycodes"
	"github.com/alethi-dev/gitstack/internal/server/identity/scopedtokens"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/signup"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/laneci"
	"github.com/alethi-dev/gitstack/internal/server/notices"
	"github.com/alethi-dev/gitstack/internal/server/policyevals"
	"github.com/alethi-dev/gitstack/internal/server/pushpolicy"
	"github.com/alethi-dev/gitstack/internal/server/readygate"
	"github.com/alethi-dev/gitstack/internal/server/release"
	"github.com/alethi-dev/gitstack/internal/server/repos/cla"
	"github.com/alethi-dev/gitstack/internal/server/repos/moderation"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/requestid"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/settings"
	"github.com/alethi-dev/gitstack/internal/server/setup"
	"github.com/alethi-dev/gitstack/internal/server/telemetry"
	"github.com/alethi-dev/gitstack/internal/server/ttlstore"
	"github.com/alethi-dev/gitstack/internal/server/vouch"
	"github.com/alethi-dev/gitstack/ui/cspnonce"
	"github.com/alethi-dev/gitstack/ui/prefetch"
	"github.com/alethi-dev/gitstack/ui/theme"
)

// The Server struct, constructor, and cross-cutting request plumbing live
// here. Route registration is in routes.go; optional-dependency wiring
// (the With* setters) in wiring.go; the auth middleware in
// auth_middleware.go; the health probe in health.go.

type ctxKey int

const (
	ctxKeyUser ctxKey = 1
	ctxKeyRepo ctxKey = 2
	// ctxKeyCSRFToken carries the CSRF token bound to the current
	// cookie-authed session. Populated by the auth middleware when a
	// session cookie is present and valid; checked by the csrf
	// middleware on POST/PUT/DELETE requests.
	ctxKeyCSRFToken ctxKey = 3
	// ctxKeyAuthVia carries the auth scheme used for this request:
	// "bearer", "basic", or "cookie". Used by the csrf middleware to
	// exempt CLI clients.
	ctxKeyAuthVia ctxKey = 4
	// ctxKeyIntegration carries the integration token that authenticated
	// a git fetch (integrationPrincipal); there is no user then.
	ctxKeyIntegration ctxKey = 5
	// ctxKeyAgent is set (true) when the request authenticated with an
	// agent's device token (devices.Device.Agent); AgentToken reads it.
	ctxKeyAgent ctxKey = 6
	// ctxKeyScoped carries the scoped token a request authenticated with
	// (scopedPrincipal); the user it acts as is ctxKeyUser.
	ctxKeyScoped ctxKey = 7
)

// AgentToken reports whether the request authenticated with an agent's
// device token (gs login --agent): its ops are stamped client_kind
// "agent" and its pushes pushed_by_agent. False for a person's token, a
// browser session and an anonymous request.
func AgentToken(ctx context.Context) bool {
	agent, _ := ctx.Value(ctxKeyAgent).(bool)
	return agent
}

// AuthorULID returns the authenticated user's ULID from a request context,
// or "", false if the request was not authenticated. Thin shim around the
// new *users.User context value retained for handlers still keyed on ULID.
func AuthorULID(ctx context.Context) (string, bool) {
	u, _ := ctx.Value(ctxKeyUser).(*users.User)
	if u == nil {
		return "", false
	}
	return u.ULID, true
}

type Server struct {
	cfg      *config.Config
	token    string
	users    users.Store
	repos    registry.Store
	sessions *sessions.Store
	router   chi.Router
	bus      *events.Bus

	// serverErrorPage answers a recovered panic on a browser or htmx
	// request (see recoverer). Set by WithServerErrorPage; nil keeps the
	// JSON envelope for every request.
	serverErrorPage func(http.ResponseWriter, *http.Request)
	// browserErrorPage answers a browser navigation that met a JSON error
	// (see browserErrors) with the HTML page for the envelope's status and
	// error.code. Set by WithBrowserErrorPage; nil keeps the JSON envelope
	// for every request.
	browserErrorPage func(w http.ResponseWriter, r *http.Request, status int, code string)

	// Phase D GitHub OAuth dependencies. Optional at construction time
	// so existing tests that don't exercise OAuth still compile; the
	// serve graft node populates them via WithGitHubOAuth at startup.
	// ghConfig, ghClient, ghWebhookSecret and ghApp change at runtime
	// (SetGitHub): read them through the accessors in github_live.go.
	ghMu     sync.RWMutex
	ghConfig githuboauth.Config
	ghClient githuboauth.Client
	ghApp    *githubAppLive
	ghStates *githuboauth.PendingStore
	// serverSettings are the stored server settings; nil in tests.
	serverSettings *settings.Store
	// setup is the setup wizard's claim on an empty server; nil on the
	// hosted service and in tests.
	setup *setup.Setup
	// localGitHub is the sandbox's stand-in for GitHub's sign-in pages
	// (UseLocalGitHubOAuth), served ahead of the router; nil everywhere
	// else.
	localGitHub http.Handler
	// localBuildkite is the sandbox's stand-in for Buildkite
	// (UseLocalBuildkite), nil everywhere else.
	localBuildkite http.Handler

	ghAppProvider githubapp.Provider
	ghAppStates   *githubapp.PendingStore
	mirror        *githubapp.Mirror
	// ghImportCache holds GitHub's recent answers for the import page
	// (github_import_listing.go). The zero value is ready to use.
	ghImportCache githubImportCache
	// actionsOIDC verifies GitHub builders' Actions tokens on the checks
	// API (checks_api_oidc.go).
	actionsOIDC actionsOIDC

	// git is the git side's read operations (code browse JSON and raw
	// blobs). New reads cfg.RepoRoot in-process; WithGitReads replaces it.
	git gitserver.Reads
	// diffs is the git side's diff reads (review, commit and uncovered
	// file diffs, context expansion). New reads cfg.RepoRoot in-process;
	// WithGitDiffs replaces it.
	diffs gitserver.Diffs
	// rewrites follows commit ids from before a history rewrite; nil in
	// tests that need none.
	rewrites gitserver.Rewrites
	// history is the git side's commit history reads (the /log route).
	// New reads cfg.RepoRoot in-process; WithGitHistory replaces it.
	history gitserver.History
	// search is the git side's code search engine (the /search, /symbols
	// and /references routes). New builds an in-process one;
	// WithGitSearch replaces it, so the API and the web UI share one
	// engine and its caches.
	search gitserver.Search
	// transport runs the smart-HTTP git exchanges (advertise, upload-pack,
	// receive-pack with its hooks). New builds the in-process one;
	// WithGitTransport replaces it.
	transport gitserver.Transport
	// reviews is the git side's review reads (review aggregates, review
	// lists). New reads cfg.RepoRoot in-process; WithReviewReads replaces
	// it.
	reviews gitserver.ReviewReads
	// reviewWrites is the git side's review writes (comments, LGTMs,
	// record edits, stack descriptions). New writes cfg.RepoRoot
	// in-process; WithReviewWrites replaces it.
	reviewWrites gitserver.Reviews
	// stacks is the git side's stack operations (land, abandon, rebase,
	// split, fold, reorder). Nil until WithStacks; gitStacks then builds an
	// in-process one per call.
	stacks gitserver.Stacks
	// github, lifecycle and settings are the git side's GitHub sync, repo
	// lifecycle and settings-proposal operations. New builds in-process
	// ones; WithGitOps replaces them.
	github    gitserver.GitHub
	lifecycle gitserver.Lifecycle
	// storage is the storage core's operator view; nil on a server
	// without one (tests).
	storage gitserver.Storage
	// storageCache reads the core's repo caches for the health snapshot;
	// nil without the core.
	storageCache func() health.StorageCache
	// storageBucket reads this server's bucket traffic for the health
	// snapshot; nil without the core. Its false leaves it out.
	storageBucket func() (health.StorageBucket, bool)
	// reviewDataProblem is the review data setting the server cannot use (review data is refused on every repo); "" otherwise.
	reviewDataProblem string
	// reviewCatchupFailing counts the branches whose catch-up keeps
	// failing, for server_health; nil with no review database wired.
	reviewCatchupFailing func(ctx context.Context) (int, error)
	// reviewRoundTrip times one round trip to the review data's Postgres,
	// for server_health; nil with no review database wired.
	reviewRoundTrip func(ctx context.Context) (time.Duration, error)
	// reviewSummaryCheck compares the review summaries with their op logs
	// and, with fix, rewrites the ones that drifted; nil with no review
	// database wired (admin_review_summaries.go).
	reviewSummaryCheck func(ctx context.Context, fix bool) (store.SummaryCheck, error)
	settings           gitserver.Settings
	// vouch is the vouch gate: who may comment, file issues and push lanes
	// on a repo with a [vouch] policy (vouch_gate.go).
	vouch *vouch.Gate
	// stackIDs caches the review endpoints' stack ids (reviewStack).
	stackIDs stackIDCache

	// GitHub inbound (issues + CI). Optional — wired at startup by the
	// graft node via WithGitHubInbound. When nil, /hooks/github and
	// issue write-back routes return 503.
	ghInbound githubinbound.Store
	// checks is the neutral CI results every check read goes through
	// (WithChecks); nil reads as no checks reported.
	checks checks.Reader
	// dismissals keeps the finding dismissals (WithFindingDismissals).
	dismissals *findings.Store
	// integrations is the repos' integrations and their tokens
	// (WithIntegrations); nil turns integration tokens away.
	integrations *integrations.Store
	// scopedTokens is the users' scoped tokens (WithScopedTokens); nil
	// turns scoped tokens away.
	scopedTokens *scopedtokens.Store
	// lapsed is the integration credentials refused lately because their
	// creator no longer administers the repo, so each is audited once an
	// hour (credential_creator.go).
	lapsed lapsedNotes
	// checkWrites writes the checks the CI connectors report (WithChecks
	// with a store that writes); ciConnectors are the CI services the
	// server calls directly (WithCIConnectors).
	checkWrites  checkWriter
	ciConnectors connect.Registry
	// ciRequests is the durable queue of check requests (WithCIRequests);
	// ciWake runs its delivery job early.
	ciRequests *cirequests.Store
	ciWake     chan struct{}
	// checkBranchSweeps paces the sweep of GitHub's gitstack/ci/
	// branches (check_branch_sweep.go).
	checkBranchSweeps checkBranchSweeps
	// policyEvals is the queue of stacks whose policy.star the
	// policy-eval job runs again (WithPolicyEvals); policyEvalWake runs
	// the job early.
	policyEvals    *policyevals.Store
	policyEvalWake chan struct{}
	// planNow is the planner's clock, for the ready line's undo window;
	// nil is time.Now (tests set it).
	planNow func() time.Time
	// checkRefWaitFor, when not zero, replaces checkRefWait (tests).
	checkRefWaitFor time.Duration
	// pushPolicy keeps the push(p) evaluations of ref updates
	// (WithPushPolicy); pushWake runs its job early.
	pushPolicy *pushpolicy.Store
	pushWake   chan struct{}
	// issues is the repos' issue trackers: their links, closes and pages
	// (WithIssues).
	issues          *issues.Service
	ghWriteBack     *githubinbound.WriteBack
	ghPoller        *githubinbound.Poller
	ghWebhookSecret string

	// Reconcile backstop scheduler state (reconcile_poll.go). reconcileDue
	// tracks each GitHub-linked repo's adaptive poll interval + next-due time;
	// reconcileLast is the previous cycle's summary surfaced on /admin/status.
	// reconcileChecked is what the check backstop knows of each repo's
	// branches, by repo id and branch name (reconcile_checks.go).
	// All guarded by reconcileMu, which the reconcile goroutine and the admin
	// status handler share.
	reconcileMu      sync.Mutex
	reconcileDue     map[string]reconcileEntry
	reconcileLast    reconcileSnapshot
	reconcileChecked map[string]map[string]checkedTip

	// webhookQueue + webhookWorker provide async webhook ingest, wired via
	// WithWebhookQueue. When nil (tests / minimal setups), /hooks/github
	// processes deliveries synchronously instead.
	webhookQueue  *githubinbound.WebhookQueue
	webhookWorker *githubinbound.Worker

	// pullRequests is the git side's PR operations: it turns PR projection
	// rows into gh-pr/<n> branch refs + synthetic reviews and detaches them
	// (EjectPR). Optional — wired by the graft node via
	// WithGitHubMaterializer (a sibling setter to WithGitHubInbound). When
	// nil, /reviews/{id}/eject returns 503.
	pullRequests gitserver.PullRequests

	// Phase E dev_auth flag. When true, POST /auth/dev/login is mounted
	// and routes anonymous requests to devauth.HandleDevLogin. Default
	// false — the route is otherwise unmounted (404).
	devAuth        bool
	devAuthMounted bool

	// Phase F CLI handshake store. When non-nil, the routes
	// POST /api/v1/auth/cli/begin and POST /api/v1/auth/cli/claim
	// are served via handleCLIBegin / handleCLIClaim. When nil
	// (test-default), the handlers return 503 cli_handshake_disabled.
	cliHandshakes *clihandshake.Store

	// feedback is the site-wide bug report / feature request store,
	// exposed read-only to admins at /api/v1/admin/feedback so agents
	// can pull submissions down. When nil (test-default) the handlers
	// return 503 feedback_disabled.
	feedback feedback.Store

	// analytics is the PostHog client for server-side domain events.
	// Nil-safe: the zero value no-ops. Set by the serve graft node via
	// WithAnalytics; error capture rides the slog wrapper, not this field.
	analytics *analytics.Client

	// goMirrorVisits counts the Go module mirror's fetches once per repo
	// per visit (withGoMirrorFetch).
	goMirrorVisits visitWindow

	// tel is the OpenTelemetry client (traces, HTTP metrics, log bridge).
	// Nil-safe: the zero value no-ops. Set by the serve graft node via
	// WithTelemetry.
	tel *telemetry.Telemetry

	// release advertises the newest released gs binary via
	// X-GS-Latest-Client-Version. Optional: nil (tests / disabled poller)
	// means the header is omitted. Wired by the serve node via WithRelease.
	release *release.Checker

	// devices store. Used by the auth middleware (Bearer/Basic →
	// devices.ByTokenHash → users.ByULID), by the /api/v1/devices
	// handlers, and by the OAuth-callback CLI branch. Required at
	// construction time — see New.
	devices devices.Store

	// orgNamespaces is the org-scoped namespace store, wired via
	// WithOrgNamespaces in production and in test setup. The org-import
	// handlers assume it is non-nil.
	orgNamespaces registry.OrgNamespaceStore

	// orgMembers is the org membership store, wired via WithOrgMembers next
	// to WithOrgNamespaces. The org-import handlers assume it is non-nil;
	// the installation-refresh membership sync no-ops when it is nil.
	orgMembers registry.OrgMemberStore

	// ready is the server's ready gate, wired via WithReadyGate; nil in
	// tests, which count as ready. The health check reports it.
	ready *readygate.Gate
	// sqlDB is the app database's write pool, wired via WithAdminDB, used
	// by the read-only /api/v1/admin/* state endpoints (adminstate query
	// core). Nil in tests that don't exercise admin state → those routes
	// 503.
	sqlDB *sql.DB

	// loginLinks is where recovery links are used from (recovery.go),
	// over the app database; nil refuses every link.
	loginLinks *loginlinks.Store
	// recoveryCodes is where recovery codes are made and spent
	// (recovery_codes.go), over the app database; nil refuses every code.
	recoveryCodes *recoverycodes.Store
	// readDB is the app database's read pool (WithReadDB), for the health
	// snapshot's pool counts and size; nil reads the size on sqlDB.
	readDB *sql.DB
	// automerge is the per-branch automerge flag store, wired via
	// WithAutomerge. Nil when no DB is configured (tests / minimal setups);
	// the automerge setting endpoint then returns 503 and the evaluator is a
	// no-op.
	automerge *automerge.Store
	// autorevert is the post-land watcher that reverts a land that turned
	// its base branch red (WithAutorevert); nil leaves it off.
	autorevert      *autorevert.Watcher
	autorevertStore *autorevert.Store
	// plans resolves a namespace's billing tier. Wired via WithPlans by the
	// serve node; when nil, plan enforcement is inert (fail-open).
	plans *plans.Store
	// syncMeter counts sync operations per namespace per month. Wired
	// via WithSyncMeter by the serve node; nil is inert, so a server without
	// it behaves exactly as it did before metering existed. The hook-socket
	// node builds its own Meter over the same *sql.DB -- the meter is a
	// stateless query wrapper plus process-local counters, not a cache, so
	// two instances agree on the persisted count by construction.
	syncMeter *syncmeter.Meter
	// newAccounts caps a new account's lane pushes and comments a day,
	// blocks are the users and comments each repo's maintainers blocked and
	// hid, and cla the contributors' CLA agreements: all in the app
	// database, built by WithAdminDB.
	newAccounts *newaccount.Limiter
	blocks      *moderation.Store
	cla         *cla.Store
	// laneCI holds writers' approvals to run CI on a contributor's lane
	// (lane_ci_approval.go), in the app database, built by WithAdminDB.
	laneCI *laneci.Store
	// activity counts lands and approvals on the contribution chart (and
	// keeps the users' time zones); nil counts nothing.
	activity *activity.Recorder
	// commitIndex counts default-branch commits for the chart's Commits
	// mode; nil counts nothing.
	commitIndex *activity.CommitIndex
	// billing is the Stripe client wrapper, wired via WithBilling by the
	// serve node. Disabled (billing.Client.Enabled() false) when no Stripe
	// secret key is configured. Consulted by POST /hooks/stripe.
	billing *billing.Client
	// resolver is the effective-plan resolver that namespaceTier,
	// entitlementsForNamespace, the read-only checks and the trial gates
	// ask, wired via WithBillingResolver. Nil reads every namespace as free
	// and writable.
	resolver *billing.Resolver
	// billingStore reads/writes billing_customers, billing_subscriptions,
	// and billing_events. Wired via WithBillingStore by the serve node;
	// consumed by POST /hooks/stripe, StartCheckout, and
	// StartPortal/BillingState. Nil in tests that exercise none of
	// them; StartPortal then returns billing.ErrNoBillingCustomer and
	// BillingState renders as if no customer/subscription exists.
	billingStore *billing.Store
	// billingApplier applies verified Stripe webhook events to local plan
	// and subscription state. Wired via WithBillingApplier; the
	// webhook handler treats it (like billingStore) as part of the same
	// disabled/nil check as s.billing, since production wiring always sets
	// all three together.
	billingApplier *billing.Applier
	// billingSubscriptionFetch overrides the Stripe subscription fetch used
	// by the admin billing reconcile handler. nil in production,
	// which falls back to s.billing.GetSubscription; tests in this package
	// set it directly to a canned billing.SubscriptionFetcher so reconcile
	// tests never make a live Stripe call, mirroring billing.Applier's own
	// injected SubscriptionFetcher seam.
	billingSubscriptionFetch billing.SubscriptionFetcher
	// billingSubscriptionCancel overrides the Stripe cancel used when an
	// account is deleted (cancelAccountSubscriptions). nil in production,
	// which falls back to s.billing.CancelSubscription; tests set it so a
	// deletion never makes a live Stripe call, the same seam as
	// billingSubscriptionFetch.
	billingSubscriptionCancel func(ctx context.Context, subscriptionID string) error
	// billingCheckoutExpire overrides the Stripe checkout-session expire used
	// when an account is deleted (retireAccountBilling). nil in production,
	// which falls back to s.billing.ExpireCheckoutSession.
	billingCheckoutExpire func(ctx context.Context, sessionID string) error
	// startedAt stamps process start for the admin status uptime field.
	startedAt time.Time

	// draining is set by BeginDrain (SIGTERM): acquireGitSlot refuses new git
	// requests so the in-flight ones can finish before the process exits.
	// gitInflight tracks those in-flight subprocesses for DrainGit. See
	// git_drain.go.
	draining    atomic.Bool
	gitInflight *gitInflight
	// gitGov bounds git subprocess concurrency (global, per-repo, and
	// per-principal) for the smart-HTTP transport. Always constructed in
	// New with defaultGitLimits; tests swap it for a smaller-capped one.
	gitGov *gitGovernor

	// disk watches free space on the data volume and degrades the server
	// to read-only below the configured low-water mark. Always
	// constructed in New (nil-safe regardless); tests swap in canned
	// statfs readings.
	disk *diskGuard

	// createImportGov bounds repo create and GitHub import concurrency,
	// a separate pool so heavy imports never occupy transport
	// slots. Always constructed in New with defaultCreateImportLimits;
	// tests swap it for a smaller-capped one.
	createImportGov *gitGovernor

	// mutationTimeout bounds one discussion mutation end to end.
	// Zero (the production value) means defaultReviewMutationTimeout;
	// tests shrink it to exercise the deadline path.
	mutationTimeout time.Duration

	// Per-IP token buckets for the public auth surfaces. Always
	// constructed in New; the route registrations capture them, so tests
	// exercise limits by sending requests, not by swapping the fields.
	cliBeginLimiter      *ipRateLimiter
	cliClaimLimiter      *ipRateLimiter
	oauthStartLimiter    *ipRateLimiter
	oauthCallbackLimiter *ipRateLimiter
	// signupCheckLimiter bounds the signup page's live handle check
	// (/signup/handle) at the auth tier, so it cannot be used to sweep
	// the handle namespace.
	signupCheckLimiter *ipRateLimiter
	// recoveryCodeIPLimiter and recoveryCodeHandleLimiter bound recovery
	// code attempts per client IP and per handle (recovery_codes.go).
	recoveryCodeIPLimiter     *ipRateLimiter
	recoveryCodeHandleLimiter *ipRateLimiter

	// apiLimiter is the per-account token-bucket limiter for the JSON API
	// (api_ratelimit.go). Always constructed in New; inert until
	// GITSTACK_PLAN_ENFORCE is on, since apiRateBudget answers "not
	// limited" when planEnforced() is false.
	apiLimiter *accountRateLimiter

	// apiEntCache memoizes apiRateBudget's per-account tier resolution for
	// a short TTL, so an enforced deploy does not pay two database
	// reads per token API request. Always constructed in New; entCache is
	// additionally nil-receiver safe for struct-literal test servers.
	apiEntCache *entCache

	// signupThrottle is the global account-creation velocity cap,
	// consulted by the OAuth callback for open-mode signups. Nil when the
	// operator disabled it (GITSTACK_SIGNUP_HOURLY_CAP=0); the nil
	// receiver admits everything.
	signupThrottle *signup.Throttle

	// signups holds the signups GitHub has vouched for while the person
	// picks a handle (signup_confirm.go), in memory, 10 minutes each.
	signups *signup.PendingStore

	// passkeys is the WebAuthn relying party (passkeys.go), nil when the
	// public URL cannot have one; passkeySignup lets new accounts sign up
	// with a passkey (GITSTACK_PASSKEY_SIGNUP). Set by WithPasskeys.
	passkeys      *passkeys.RelyingParty
	passkeySignup bool
	// oidc is the server's OIDC provider (GITSTACK_OIDC_*); nil when none
	// is configured (oidc_signin.go).
	oidc *oidcClient

	// entityCache is the process's cache of app entities, for its
	// server_health counters (WithEntityCache); nil when it is off or
	// unwired.
	entityCache *entitycache.Cache

	// userCount is the TTL-cached total-account count backing the signup
	// user cap and the admin overview's signups-open flag, wired via
	// WithUserCount. Nil when unwired (tests, minimal embedders): the cap
	// check then fails open and the gate falls back to mode-only behavior.
	userCount *userCountCache

	// sizeReports is the table of repo sizes the git side reports,
	// wired by WithRepoSizes. Nil keeps every storage reading on the git
	// side's measurement.
	sizeReports *reposizes.Store
	// sizeCache is this server's storage measurement cache: the TTL and
	// every invalidation apply across the whole server (see storageCounter).
	sizeCache *storage.Cache
	// mirrorTickets keeps the mirror pushes the git side's stack operations
	// queued, by event id, so a land response can report its own (wired
	// into the stack operations' callbacks; see MirrorTickets).
	mirrorTickets *gitcallbacks.MirrorTickets
	// checksStarted records the GitHub Actions workflows GitStack
	// dispatched for a check request, by repo and request, so one request
	// dispatches once per window (dispatchStarts).
	//
	// It stays in this process's memory, on each server. What a second
	// server misses is cheap: at most one extra run.
	checksStarted *ttlstore.Memory[time.Time]

	// checksNotify gathers each repo's check changes for one
	// checks.updated (publishChecksUpdated).
	checksNotify checksNotifier

	// sharedState is the backend of the sign-in state every server
	// shares (WithSharedState); nil keeps it in memory.
	sharedState *ttlstore.Postgres

	// jobs runs the server's background jobs (the Start* methods). The
	// serve graft node wires the process-wide runner with WithJobs before
	// any Start*.
	jobs jobs.Runner

	shutdown     chan struct{}
	shutdownOnce sync.Once

	// eventsRecheck is how often an open event stream checks that its
	// caller may still read the repo (streamReadable); zero is
	// defaultEventsRecheck. Tests shorten it.
	eventsRecheck time.Duration
	// eventsMaxAge is the longest an event stream stays open
	// (eventsLifetime); zero is defaultEventsMaxAge. Tests shorten it.
	eventsMaxAge time.Duration
	// dashboardRepos lists the repos on a viewer's dashboard, which their
	// own event stream follows (handleMeEvents); installed by the UI
	// through WithDashboardRepos, nil until then.
	dashboardRepos func(ctx context.Context, viewer *users.User) []registry.Repo

	// invites is the user-to-user invite service, wired via
	// WithInvites. When nil, /invite/{token} bounces to the login page
	// and the OAuth callback ignores invite cookies.
	invites *invites.Service

	// notices queues the account emails: security notices and billing
	// warnings (WithNotices). nil sends none.
	notices *notices.Notifier

	// commitSlots caps the commits the server builds at once (POST
	// .../commits).
	commitSlots commitSlotSet

	// rewriteUpload is held while the server checks a history rewrite: it
	// builds the repo a second time, so it does one at a time.
	rewriteUpload sync.Mutex
}

// Bus returns the in-process event bus used by write handlers to publish
// review/comment/lgtm change notifications. Exposed for the pre-receive
// hook (which runs out-of-process via hooksocket) to publish through the
// same bus by injection at server construction time — see SetBus.
func (s *Server) Bus() *events.Bus { return s.bus }

func New(cfg *config.Config, token string, usrs users.Store, rps registry.Store, sess *sessions.Store, ds devices.Store, bus *events.Bus) (*Server, error) {
	if usrs == nil {
		return nil, fmt.Errorf("users store is required")
	}
	if rps == nil {
		return nil, fmt.Errorf("repos store is required")
	}
	if sess == nil {
		return nil, fmt.Errorf("sessions store is required")
	}
	if ds == nil {
		return nil, fmt.Errorf("devices store is required")
	}
	if bus == nil {
		bus = events.New()
	}
	// The low-disk guard watches the disk the repo caches are on: the
	// storage core's folder, where every write runs.
	diskPath, minFree := "", int64(0)
	if cfg != nil {
		diskPath, minFree = cfg.Storage.CoreFolder(), cfg.Limits.MinFreeBytes
	}
	s := &Server{
		cfg:                  cfg,
		token:                token,
		users:                usrs,
		repos:                rps,
		sessions:             sess,
		devices:              ds,
		bus:                  bus,
		startedAt:            time.Now(),
		gitGov:               newGitGovernor(defaultGitLimits()),
		gitInflight:          newGitInflight(),
		disk:                 newDiskGuard(diskPath, minFree),
		createImportGov:      newGitGovernor(defaultCreateImportLimits()),
		cliBeginLimiter:      newIPRateLimiter(time.Now, authBeginPerSecond, authBeginBurst),
		cliClaimLimiter:      newIPRateLimiter(time.Now, authClaimPerSecond, authClaimBurst),
		oauthStartLimiter:    newIPRateLimiter(time.Now, authBeginPerSecond, authBeginBurst),
		oauthCallbackLimiter: newIPRateLimiter(time.Now, authBeginPerSecond, authBeginBurst),
		signupCheckLimiter:   newIPRateLimiter(time.Now, authBeginPerSecond, authBeginBurst),
		apiLimiter:           newAccountRateLimiter(time.Now),
		apiEntCache:          newEntCache(time.Now, apiEntCacheTTL),
		signupThrottle:       signupThrottleFromConfig(cfg),
		signups:              signup.NewPendingStore(time.Now),
		sizeCache:            storage.NewCache(),
		mirrorTickets:        gitcallbacks.NewMirrorTickets(),
		checksStarted:        newChecksDispatchStore(time.Now),
		shutdown:             make(chan struct{}),
	}
	s.vouch = s.newVouchGate()
	s.recoveryCodeIPLimiter = newIPRateLimiter(time.Now, recoveryCodeIPPerSecond, recoveryCodeIPBurst)
	s.recoveryCodeHandleLimiter = newIPRateLimiter(time.Now, recoveryCodeHandlePerSecond, recoveryCodeHandleBurst)
	if cfg != nil {
		// The serve graft node swaps in the shared git side (WithGitReads,
		// WithReviewReads, WithGitTransport).
		gs := local.New(cfg.RepoRoot,
			local.WithCredentials(serverMirrorRemote{s}),
			local.WithRenamer(serverRenamer{s}),
			local.WithArchiver(serverRenamer{s}),
			local.WithCommitConfig(cfg.Commit),
			local.WithMinFreeBytes(minFree, diskPath),
			local.WithPublisher(serverPublisher{s}))
		s.git = gs
		s.diffs = gs
		s.history = gs
		s.search = gs
		s.reviews = gs
		s.reviewWrites = gs
		s.github, s.lifecycle, s.settings = gs, gs, gs
		s.transport = local.NewTransport(cfg.RepoRoot, cfg.Socket, local.WithPublisher(sizePublisher{s}))
	}
	r := chi.NewRouter()
	// clientip.StripOriginSecret runs first so no later layer, handler or
	// proxied request ever holds the Cloudflare origin secret.
	// clientip.Watch counts which requests came through a trusted proxy,
	// so a server whose proxy settings are wrong says so (log, Admin).
	// requestid.Middleware runs next so every later layer, the request log
	// line included, sees the request's ID on its context.
	// privateCacheDefault runs next so even a response written before the
	// handler (an auth redirect, a recovered panic) is never shared-cached.
	// browserErrors sits after auth (its page knows the viewer) and before
	// csrf (a refused form post gets the page too). compressResponses wraps
	// it from outside: browserErrors must see a JSON error before it is
	// gzipped, and its HTML page is compressed like any other.
	// refuseOffHostPaths runs just before routing, so its 404 is the
	// router's own page with everything that page needs (the viewer, the
	// theme, the CSP nonce). prefetch.Gate refuses a hover prefetch of any
	// page that is not known to be read-only before routing can run its
	// handler (ui/prefetch). goGet runs last: it answers the go command's
	// ?go-get=1 lookups ahead of every route (goget.go).
	r.Use(clientip.StripOriginSecret, clientip.Watch, requestid.Middleware, privateCacheDefault, s.telemetryMW, routeHeader, s.requestLog, s.recoverer, s.auth, compressResponses, s.browserErrors, s.csrf, theme.Middleware, cspnonce.Middleware, securityHeadersWith(s.formActionOrigins), s.refuseOffHostPaths, prefetch.Gate(r), s.goGet)
	s.router = r
	s.registerRoutes(r)
	s.watchRenames()
	return s, nil
}

func (s *Server) Handler() http.Handler {
	var h http.Handler = s.router
	if s.localGitHub != nil {
		h = withLocalGitHub(s.localGitHub, h)
	}
	if s.localBuildkite != nil {
		h = withLocalBuildkite(s.localBuildkite, h)
	}
	return h
}

// BeginShutdown asks long-lived handlers, such as SSE streams, to return.
// http.Server.Shutdown waits for active handlers but does not cancel their
// request contexts, so streaming handlers need an explicit server-level signal.
func (s *Server) BeginShutdown() {
	if s == nil || s.shutdown == nil {
		return
	}
	s.shutdownOnce.Do(func() {
		close(s.shutdown)
	})
}

// Router returns the underlying chi.Router so the graft node can mount
// additional route trees on it — e.g., the ui/server HTML routes added
// by the 2026-05-22 UI rebuild. External callers should prefer
// Handler(); mounting on a started server is racy.
func (s *Server) Router() chi.Router {
	return s.router
}

// maxAPIBodyBytes caps JSON API request bodies. See the limitBody middleware.
const maxAPIBodyBytes = 4 << 20 // 4 MiB

// limitBody wraps the request body in an http.MaxBytesReader so an oversized
// POST is rejected during decode instead of being buffered into memory. A
// route under it with a larger cap of its own sets it with ownBodyLimit,
// which the backstop would otherwise decide for.
func limitBody(max int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = backstopBody{ReadCloser: http.MaxBytesReader(w, r.Body, max), orig: r.Body}
			next.ServeHTTP(w, r)
		})
	}
}

// backstopBody is a request body under limitBody's cap, keeping the body
// it wraps for ownBodyLimit.
type backstopBody struct {
	io.ReadCloser
	orig io.ReadCloser
}

// ownBodyLimit replaces limitBody's cap with max for the route it is
// mounted on, before anything reads the body.
func ownBodyLimit(max int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			setBodyLimit(w, r, max)
			next.ServeHTTP(w, r)
		})
	}
}

// setBodyLimit is ownBodyLimit for a cap the handler works out. 0 is no
// cap.
func setBodyLimit(w http.ResponseWriter, r *http.Request, max int64) {
	if b, ok := r.Body.(backstopBody); ok {
		r.Body = b.orig
	}
	if max > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, max)
	}
}

// withPushEvent captures a push_received product event after a
// git-receive-pack that returned 2xx. Wraps the handler with the same
// statusRecorder used by requestLog.
//
// ANALYTICS ONLY. Nothing quota-bearing may hang off this wrapper: git
// smart-HTTP answers 200 for a pre-receive decline, for a non-fast-forward,
// and for a receive-pack that exited 128, so 2xx here means "the transport
// finished", not "the push was accepted". Sync-operation metering therefore
// lives on the pre-receive hook socket, which is the only component that
// knows the outcome.
func (s *Server) withPushEvent(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rw := &statusRecorder{ResponseWriter: w, status: 200}
		next(rw, r)
		if rw.status >= 300 {
			return
		}
		if ulid, ok := AuthorULID(r.Context()); ok {
			s.analytics.Capture(ulid, "push_received", map[string]any{
				"repo": chi.URLParam(r, "ns") + "/" + chi.URLParam(r, "name"),
			})
		}
	}
}

// recoverer converts handler panics into 500 responses instead of
// killing the connection. The log.Error call routes through the
// analytics slog wrapper (when installed), so panics reach PostHog
// error tracking without a direct dependency here. http.ErrAbortHandler
// is re-panicked per the net/http contract. A browser page load or htmx
// request gets the UI's 500 response (the styled page, or its short text
// for htmx); API and git clients keep the JSON envelope.
func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			rv := recover()
			if rv == nil {
				return
			}
			if rv == http.ErrAbortHandler {
				panic(rv)
			}
			errcount.Add(errcount.Panic)
			log.ErrorContext(r.Context(), "panic recovered",
				"method", r.Method,
				"path", redactedPath(r),
				"err", fmt.Sprint(rv),
				"stack", string(debug.Stack()),
			)
			if s.serverErrorPage != nil && wantsUIError(r) {
				// The recoverer sits outside theme.Middleware, so the page
				// resolves the viewer's theme here.
				theme.Middleware(http.HandlerFunc(s.serverErrorPage)).ServeHTTP(w, r)
				return
			}
			writeErr(w, http.StatusInternalServerError, "internal", "internal error")
		}()
		next.ServeHTTP(w, r)
	})
}

// wantsUIError reports whether a failed request came from the web UI: an
// htmx request, or a browser asking for an HTML page.
func wantsUIError(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("HX-Request"), "true") ||
		strings.Contains(r.Header.Get("Accept"), "text/html")
}

// redactedPath returns r.URL.Path with secret-bearing segments scrubbed:
// /invite/<token> carries a raw, still-redeemable invite token that
// must never reach logs — the DB stores only its hash.
func redactedPath(r *http.Request) string {
	if strings.HasPrefix(r.URL.Path, "/invite/") {
		return "/invite/<redacted>"
	}
	return r.URL.Path
}

func (s *Server) requestLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw := &statusRecorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(rw, r)
		if rw.status >= 500 {
			errcount.Add(errcount.HTTP5xx)
		}
		path := redactedPath(r)
		attrs := []any{"method", r.Method, "path", path, "status", rw.status}
		if prefetch.Requested(r) {
			attrs = append(attrs, "prefetch", true)
		}
		log.InfoContext(r.Context(), fmt.Sprintf("%s %s %d", r.Method, path, rw.status), attrs...)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(c int) {
	r.status = c
	r.ResponseWriter.WriteHeader(c)
}

// Unwrap lets http.ResponseController reach the connection beneath, for
// per-request read deadlines (POST /commits).
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Flush forwards to the underlying writer's Flush so SSE handlers (which
// type-assert http.Flusher) keep working through the middleware wrap.
// Without this, embedding http.ResponseWriter hides Flush even when the
// underlying writer implements it.
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeErrDetails(w, status, code, msg, nil)
}

// writeInternalErr logs the underlying error server-side and returns a
// generic envelope. Internal detail (git stderr, paths, refs) must never
// reach API clients; the code field is the client-facing classifier.
//
// Review data the server cannot reach (store.ErrUnavailable: Postgres down,
// past its deadline, or misconfigured)
// is a 503 review_storage_unavailable instead, whatever the handler's
// code: it is transient, and the client should retry.
//
// It logs with ctx, the request's context, so the record (and the PostHog exception an
// Error record becomes) carries the request's ID and trace.
func writeInternalErr(ctx context.Context, w http.ResponseWriter, code string, err error) {
	if errors.Is(err, store.ErrUnavailable) {
		log.WarnContext(ctx, "review storage unavailable", "code", code, "err", err)
		writeReviewStorageUnavailable(w)
		return
	}
	log.ErrorContext(ctx, "internal error", "code", code, "err", err)
	writeErr(w, http.StatusInternalServerError, code, "internal error")
}

// writeReviewStorageUnavailable is the 503 for review data the server
// cannot reach (store.ErrUnavailable).
func writeReviewStorageUnavailable(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	writeErr(w, http.StatusServiceUnavailable, gitserver.CodeReviewStorageUnavailable, store.ErrUnavailable.Error())
}

// writeErrDetails emits the canonical error envelope with an optional
// structured `details` object. Pass nil to omit details. See
// docs/api/error-codes.md for the canonical code list. A 5xx envelope also
// carries the request's ID (the X-Request-Id header requestid.Middleware
// set on w), the reference a user quotes when reporting the failure.
func writeErrDetails(w http.ResponseWriter, status int, code, msg string, details map[string]any) {
	body := map[string]any{"code": code, "message": msg}
	if details != nil {
		body["details"] = details
	}
	if id := w.Header().Get(requestid.Header); status >= 500 && id != "" {
		body["request_id"] = id
	}
	writeJSON(w, status, map[string]any{"error": body})
}
