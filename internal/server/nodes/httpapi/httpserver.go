// Package httpapinode wires the GitStack public HTTP httpapi.
package httpapinode

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/account/storage"
	"github.com/alethi-dev/gitstack/internal/server/account/syncmeter"
	"github.com/alethi-dev/gitstack/internal/server/adminhealth"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/automerge"
	"github.com/alethi-dev/gitstack/internal/server/autorevert"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/buildkite"
	"github.com/alethi-dev/gitstack/internal/server/connect/buildkite/fakebuildkite"
	"github.com/alethi-dev/gitstack/internal/server/connect/githubissues"
	"github.com/alethi-dev/gitstack/internal/server/connect/gitstackissues"
	"github.com/alethi-dev/gitstack/internal/server/connect/httptracker"
	"github.com/alethi-dev/gitstack/internal/server/connect/webhook"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/email"
	"github.com/alethi-dev/gitstack/internal/server/errcount"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/findings"
	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/httpapi"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/clihandshake"
	"github.com/alethi-dev/gitstack/internal/server/identity/contactemail"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth/fakegithub"
	"github.com/alethi-dev/gitstack/internal/server/identity/invites"
	"github.com/alethi-dev/gitstack/internal/server/identity/oidc"
	"github.com/alethi-dev/gitstack/internal/server/identity/passkeys"
	"github.com/alethi-dev/gitstack/internal/server/identity/scopedtokens"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/importbatch"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	activitynode "github.com/alethi-dev/gitstack/internal/server/nodes/activity"
	analyticsnode "github.com/alethi-dev/gitstack/internal/server/nodes/analytics"
	serverconfig "github.com/alethi-dev/gitstack/internal/server/nodes/config"
	dbnode "github.com/alethi-dev/gitstack/internal/server/nodes/db"
	eventbusnode "github.com/alethi-dev/gitstack/internal/server/nodes/eventbus"
	githubappnode "github.com/alethi-dev/gitstack/internal/server/nodes/githubapp"
	githubinboundnode "github.com/alethi-dev/gitstack/internal/server/nodes/githubinbound"
	gitservernode "github.com/alethi-dev/gitstack/internal/server/nodes/gitserver"
	jobsnode "github.com/alethi-dev/gitstack/internal/server/nodes/jobs"
	readynode "github.com/alethi-dev/gitstack/internal/server/nodes/ready"
	registrystore "github.com/alethi-dev/gitstack/internal/server/nodes/registrystore"
	reposizesnode "github.com/alethi-dev/gitstack/internal/server/nodes/reposizes"
	reviewdatanode "github.com/alethi-dev/gitstack/internal/server/nodes/reviewdata"
	settingsnode "github.com/alethi-dev/gitstack/internal/server/nodes/settings"
	storagenode "github.com/alethi-dev/gitstack/internal/server/nodes/storagenode"
	telemetrynode "github.com/alethi-dev/gitstack/internal/server/nodes/telemetry"
	"github.com/alethi-dev/gitstack/internal/server/notices"
	"github.com/alethi-dev/gitstack/internal/server/pins"
	"github.com/alethi-dev/gitstack/internal/server/policyevals"
	"github.com/alethi-dev/gitstack/internal/server/pushpolicy"
	"github.com/alethi-dev/gitstack/internal/server/queuemutes"
	"github.com/alethi-dev/gitstack/internal/server/release"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/settings"
	"github.com/alethi-dev/gitstack/internal/server/setup"
	"github.com/alethi-dev/gitstack/internal/server/usageping"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/marketing"
	"github.com/alethi-dev/gitstack/ui"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

const ID graft.ID = "httpserver"

type Output struct {
	Server *http.Server
	// API is the httpapi server behind Server, surfaced so serveAction can
	// drain in-flight git subprocesses (BeginDrain / DrainGit) before the
	// HTTP shutdown.
	API *httpapi.Server
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		DependsOn: []graft.ID{serverconfig.ID, dbnode.ID, eventbusnode.ID, registrystore.ID, githubappnode.ID, analyticsnode.ID, githubinboundnode.ID, telemetrynode.ID, gitservernode.ID, reposizesnode.ID, jobsnode.ID, activitynode.ID, storagenode.ID, reviewdatanode.ID, readynode.ID, settingsnode.ID},
		Run:       run,
	})
}

func run(ctx context.Context) (Output, error) {
	cfg, err := graft.Dep[serverconfig.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	dbn, err := graft.Dep[dbnode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	bus, err := graft.Dep[eventbusnode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	rg, err := graft.Dep[readynode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	// The boot work below that reads the database runs behind the ready
	// gate (rg.Gate.Boot), once the database is migrated and before any
	// request or job: the node itself must not read it.
	// The user, org member and plan reads are memoized per request
	// (reqmemo) and kept across requests in the cache of app entities, as
	// the repo store's are (registrystore).
	us := users.Memoized(users.Cached(users.NewPostgresStoreRW(dbn.Read, dbn.DB), dbn.Cache))
	// Bootstrap-admin sweep (GITSTACK_ADMIN_ACCOUNTS): promote already-
	// existing users at boot; sign-in paths handle users created later.
	rg.Gate.Boot("bootstrap admins", func(ctx context.Context) error {
		promoted, err := users.BootstrapAdmins(ctx, us, users.AdminAccounts{
			GitHubIDs: cfg.Config.Auth.AdminGitHubIDs,
			ULIDs:     cfg.Config.Auth.AdminULIDs,
		})
		if err != nil {
			return fmt.Errorf("bootstrap admins: %w", err)
		}
		for _, handle := range promoted {
			log.InfoContext(ctx, "bootstrap admin promoted", "handle", handle)
		}
		return nil
	})
	reg, err := graft.Dep[registrystore.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	orgNS := registry.CachedOrgNamespaces(registry.NewOrgNamespacePostgresStoreRW(dbn.Read, dbn.DB), dbn.Cache)
	orgMembers := registry.MemoizedOrgMembers(registry.CachedOrgMembers(registry.NewOrgMemberPostgresStoreRW(dbn.Read, dbn.DB), dbn.Cache))
	ghApp, err := graft.Dep[githubappnode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	serverSettings, err := graft.Dep[settingsnode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	ghIn, err := graft.Dep[githubinboundnode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	an, err := graft.Dep[analyticsnode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	tel, err := graft.Dep[telemetrynode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	sizes, err := graft.Dep[reposizesnode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	gs, err := graft.Dep[gitservernode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	jb, err := graft.Dep[jobsnode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	act, err := graft.Dep[activitynode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	st, err := graft.Dep[storagenode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	rd, err := graft.Dep[reviewdatanode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	ds := devices.NewPostgresStoreRW(dbn.Read, dbn.DB)
	fs := feedback.NewPostgresStoreRW(dbn.Read, dbn.DB)
	sess := dbn.Sessions
	sess.StartSweep(ctx, jb.Runner)
	srv, err := httpapi.New(cfg.Config, cfg.Token, us, reg.Store, sess, ds, bus.Bus)
	if err != nil {
		return Output{}, err
	}
	// The storage core's view, handed over before any Start* below: the
	// server_health emitter reads it from its first tick, and graft has
	// opened it by now (storagenode is a dependency), so the field is set
	// once before anything reads it.
	srv.WithReadyGate(rg.Gate)
	srv.WithStorage(st.Storage)
	if st.Core != nil {
		srv.WithStorageCache(st.Core.CacheHealth)
		srv.WithStorageBucket(st.Core.BucketHealth)
	}
	srv.WithReviewDataProblem(rd.Problem)
	srv.WithReviewCatchupGauge(rd.CatchupFailing)
	srv.WithReviewRoundTrip(rd.RoundTrip)
	srv.WithReviewSummaryCheck(rd.CheckSummaries)
	// Every Start* below runs its job on the process-wide runner.
	srv.WithJobs(jb.Runner)
	srv.WithGitReads(gs.Reads)
	srv.WithGitDiffs(gs.Diffs)
	srv.WithGitHistory(gs.History)
	srv.WithRewrites(gs.Rewrites)
	srv.WithGitSearch(gs.Search)
	srv.WithGitTransport(gs.Transport)
	srv.WithReviewReads(gs.Reviews)
	srv.WithReviewWrites(gs.ReviewWrites)
	srv.WithGitOps(gs.GitHub, gs.Lifecycle, gs.Settings)
	amStore := automerge.NewStoreRW(dbn.Read, dbn.DB)
	checkStore := checks.NewStoreRW(dbn.Read, dbn.DB)
	intStore := integrations.NewStore(dbn.Read, dbn.DB, cfg.Token)
	// The repos' issue trackers: GitStack's own, over the app database, and
	// GitHub's, over the inbound projection and its write-back. Pushes link
	// stacks to issues through them, lands queue their closes, and the
	// issue-close job delivers them.
	issueSvc := issues.New(dbn.Read, dbn.DB, intStore, issueTrackers(cfg.Config, ghIn, gitstackissues.New(dbn.Read, dbn.DB, us, cfg.Config.PublicURL)))
	srv.WithIssues(issueSvc)
	arStore := autorevert.NewStoreRW(dbn.Read, dbn.DB)
	planStore := plans.New(dbn.DB)
	billingClient := billing.NewClient(cfg.Config.Stripe)
	billingStore := billing.NewStore(dbn.DB)
	inviteSvc := invites.NewServiceRW(dbn.Read, dbn.DB)
	// Startup-only sweep: any 'pending' delivery row is a send
	// goroutine that died with the previous process; mark it failed so the
	// settings UI offers re-send. Must run before any sends fire, which the
	// gate ensures: sends come from requests.
	rg.Gate.Boot("interrupted invite deliveries", func(ctx context.Context) error {
		n, err := inviteSvc.FailInterruptedDeliveries(ctx)
		if err != nil {
			return fmt.Errorf("invite delivery sweep: %w", err)
		}
		if n > 0 {
			log.InfoContext(ctx, "interrupted invite deliveries marked failed", "count", n)
		}
		return nil
	})
	// Outbound email. One client per process; with no API key it is
	// a valid log-only client, so invite flows keep working in dev — the
	// rendered email lands in the log instead of an inbox. The warning is
	// deliberately once-at-startup, not per-send.
	emailClient := email.New(cfg.Config.Email.ResendAPIKey, cfg.Config.Email.From, email.WithReplyTo(cfg.Config.Email.ReplyTo))
	if !emailClient.Enabled() {
		log.Warn("outbound email disabled: GITSTACK_RESEND_API_KEY unset - emails will be logged, not sent")
	}
	// Account emails (docs/design/2026-11-21-transactional-email.md): each
	// user's contact email, and the security and billing notices queued
	// for it in the email outbox, which one cluster job sends.
	contactEmails := contactemail.New(dbn.DB, us)
	outbox := notices.NewOutbox(dbn.DB, emailClient)
	outbox.Start(ctx, jb.Runner)
	// The server's errors by the hour, for the usage ping's errors group
	// (internal/server/errcount): counted in memory, the error lines of
	// background jobs among them, and added to the database every minute
	// and once more at shutdown.
	log.OnError(func(ctx context.Context) {
		if name, ok := jobs.InJob(ctx); ok {
			errcount.AddJob(name)
		}
	})
	jb.Runner.Start(ctx, jobs.Job{
		Name:     "error-counts-flush",
		Scope:    jobs.PerServer,
		Interval: errcount.FlushEvery,
		Run: func(ctx context.Context) {
			if err := errcount.Flush(ctx, dbn.DB); err != nil {
				log.WarnContext(ctx, "error counts: flush", "err", err)
			}
		},
	})
	context.AfterFunc(ctx, func() {
		fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = errcount.Flush(fctx, dbn.DB)
	})
	// The usage ping (internal/server/usageping): off until the admin
	// turns it on, then one ping a day from whichever server holds the
	// job's lease. The admin page shows the payload from the same source.
	usageReaders := usageping.Readers{DB: dbn.Read, ObjStore: cfg.Config.Storage.ObjStore, ReviewActivity: rd.ReviewActivity}
	usageSource := usageping.Source{
		InstanceID:  func() string { return serverSettings.Store.Value(settings.InstanceID) },
		Users:       db.New(dbn.Read).CountUsers,
		Repos:       db.New(dbn.Read).CountRepos,
		Clients:     usageReaders.Clients,
		Errors:      usageReaders.Errors,
		Environment: usageReaders.Environment,
		Activity:    usageReaders.Activity,
		Upgrade:     usageReaders.Upgrade,
	}
	pinger := usageping.New(dbn.DB, usageping.Options{
		URL: cfg.Config.UsagePingURL,
		On: func(ctx context.Context) (bool, error) {
			v, _, err := serverSettings.Store.Current(ctx, settings.UsagePing)
			return usageping.Enabled(v), err
		},
		Source: usageSource,
	})
	pinger.Start(ctx, jb.Runner)
	notifier := notices.NewNotifier(outbox, contactEmails, cfg.Config.PublicURL).WithSupport(cfg.Config.Email.Support)
	srv.WithNotices(notifier)
	srv.WithOrgNamespaces(orgNS)
	srv.WithOrgMembers(orgMembers)
	srv.WithFeedback(fs)
	srv.WithAnalytics(an.Client)
	srv.WithTelemetry(tel.Telemetry)
	srv.WithAdminDB(dbn.DB)
	srv.WithReadDB(dbn.Read)
	// Sign-in state is shared by every server, so a sign-in, signup or gs
	// login that starts on one server finishes on another (a deploy runs
	// two at once). One cluster job sweeps every shared store.
	srv.WithSharedState(dbn.Shared)
	dbn.Shared.StartSweep(ctx, jb.Runner, time.Minute)
	srv.WithEntityCache(dbn.Cache)
	srv.WithAutomerge(amStore)
	srv.WithAutorevert(arStore)
	srv.WithPlans(planStore)
	meter := syncmeter.New(dbn.DB)
	srv.WithSyncMeter(meter)
	srv.WithActivity(act.Recorder)
	srv.WithCommitIndex(act.Commits)
	srv.WithBilling(billingClient)
	// One read of the plan state a namespace, grace included.
	resolver := billing.NewResolver(billingStore, true).WithTrials(billingStore, serverSettings.Store.PrivateTrialOn).Cached(dbn.Cache).Memoized()
	srv.WithBillingResolver(resolver)
	srv.WithBillingStore(billingStore)
	srv.WithBillingApplier(billing.NewApplier(billingStore, planStore, srv.RecordAuditAs, billingClient.GetSubscription).
		WithCapture(an.Client.Capture).
		WithPlanChanged(srv.InvalidatePlanEntitlements))
	srv.WithInvites(inviteSvc)
	// Cheap cached total-account count backing the signup user cap and
	// the admin overview's signups-open flag.
	srv.WithUserCount(db.New(dbn.Read).CountUsers)
	srv.StartAutomergeSweep(ctx)
	srv.StartAutorevertSweep(ctx)

	// Phase D GitHub OAuth wiring. The PendingStore's janitor job runs
	// for the lifetime of the process, until ctx done propagates from
	// graft.
	// localGitHub is the sandbox's stand-in for GitHub, when it runs.
	var localGitHub *fakegithub.GitHub
	ghCfg := githuboauth.Config{
		ClientID:     cfg.Config.GitHubOAuth.ClientID,
		ClientSecret: cfg.Config.GitHubOAuth.ClientSecret,
		CallbackURL:  cfg.Config.GitHubOAuth.CallbackURL,
	}
	if ghCfg.ClientID != "" {
		if err := ghCfg.Validate(); err != nil {
			return Output{}, fmt.Errorf("github_oauth config: %w", err)
		}
		ghStates := githuboauth.NewSharedPendingStore(dbn.Shared, time.Now)
		ghStates.StartSweep(ctx, jb.Runner, time.Minute)
		if cfg.Config.GitHubOAuth.Local() {
			// The sandbox's stand-in for GitHub: anyone who reaches it
			// signs in as any GitHub account they type, so it is dev
			// login's sibling and never runs without it.
			if !cfg.Config.Auth.DevAuth {
				return Output{}, fmt.Errorf("GITSTACK_GH_OAUTH_MODE=local requires GITSTACK_DEV_AUTH=true")
			}
			if localGitHub, err = srv.UseLocalGitHubOAuth(ghCfg, fakegithub.DefaultAccounts, ghStates); err != nil {
				return Output{}, fmt.Errorf("github_oauth local: %w", err)
			}
			log.Warn("GitHub sign-in uses the local stand-in (GITSTACK_GH_OAUTH_MODE=local); anyone can sign in as any GitHub account. Never run this in production.")
		} else {
			srv.WithGitHubOAuth(ghCfg, githuboauth.NewClient(ghCfg), ghStates)
		}
	} else {
		// No sign-in client in env: the pending sign-ins are still held, for
		// the one a GitHub App the setup wizard stores brings (below).
		ghStates := githuboauth.NewSharedPendingStore(dbn.Shared, time.Now)
		ghStates.StartSweep(ctx, jb.Runner, time.Minute)
		srv.WithGitHubOAuth(ghCfg, nil, ghStates)
	}
	srv.WithServerSettings(serverSettings.Store)
	// The setup wizard, on a self-host only: the first visitor holding the
	// token makes the admin account.
	if !cfg.Config.Hosted {
		tok, err := setup.NewToken(cfg.Config.SetupToken)
		if err != nil {
			return Output{}, fmt.Errorf("setup token: %w", err)
		}
		countUsers := db.New(dbn.Read).CountUsers
		srv.WithSetup(setup.New(tok, countUsers))
		rg.Gate.Boot("setup token", func(ctx context.Context) error {
			if n, err := countUsers(ctx); err != nil || n > 0 {
				return err
			}
			if tok.Refused != "" {
				log.Error("This server has no users yet, and its setup is refused until GITSTACK_SETUP_TOKEN is fixed: " + tok.Refused + ". Then restart and open " + cfg.Config.PublicURL + "/setup.")
			} else if tok.FromEnv {
				log.Warn("This server has no users yet. Open " + cfg.Config.PublicURL + "/setup and enter the token in GITSTACK_SETUP_TOKEN.")
			} else {
				log.Warn("This server has no users yet. Open " + cfg.Config.PublicURL + "/setup and enter this setup token: " + tok.Value)
			}
			return nil
		})
	}
	if cfg.Config.GitHubApp.Mode == "" {
		// Env configures no GitHub App, so the one the setup wizard stores
		// is the server's: installed when the settings load and whenever it
		// changes, without a restart.
		serverSettings.Store.OnChange(func(names []settings.Name) {
			if slices.ContainsFunc(names, func(n settings.Name) bool { return slices.Contains(settings.GitHubNames, n) }) {
				applyStoredGitHub(cfg.Config, serverSettings.Store, ghApp.Swap, srv, ghCfg)
			}
		})
	}
	// The pending signups GitHub and the OIDC provider come back to
	// (/signup/confirm) are swept whichever is configured: a server
	// without GitHub still holds OIDC's.
	srv.StartSignupSweep(ctx, jb.Runner)
	// Passkeys need a relying party, which only an operator's public URL
	// on a domain gives (https, or http on localhost): GITSTACK_PUBLIC_URL,
	// never the localhost fallback or a request's Host.
	passkeysOn := false
	if rp, err := passkeys.NewShared(dbn.Shared, cfg.Config.CanonicalPublicURL, "GitStack", nil); err == nil {
		passkeysOn = true
		srv.WithPasskeys(rp, cfg.Config.Auth.PasskeySignup)
		srv.StartPasskeySweep(ctx, jb.Runner)
		// The mode env sets is known now; one Admin > Server stored is
		// read behind the ready gate, and may change while the server runs.
		st := serverSettings.Store
		if _, src := st.SignupMode(); src == settings.Env {
			if w := st.PasskeySignupWarning(cfg.Config.Auth); w != "" {
				log.Warn(w)
			}
		}
		st.OnChange(func(names []settings.Name) {
			if slices.Contains(names, settings.SignupMode) {
				if w := st.PasskeySignupWarning(cfg.Config.Auth); w != "" {
					log.Warn(w)
				}
			}
		})
	} else {
		log.Info("passkeys are off", "reason", err.Error())
		if cfg.Config.Auth.PasskeySignup {
			log.Warn("GITSTACK_PASSKEY_SIGNUP is on, but this server cannot offer passkeys", "reason", err.Error())
		}
	}
	// The OIDC provider (GITSTACK_OIDC_*): a malformed setting refuses to
	// boot, as GitHub's does; a provider that cannot be reached at boot
	// only leaves its sign-in unavailable until it answers.
	if o := cfg.Config.OIDC; o.Enabled() {
		if err := srv.WithOIDC(ctx, oidc.Config{
			Issuer: o.Issuer, ClientID: o.ClientID, ClientSecret: o.ClientSecret,
			Name: o.Name, Scopes: o.Scopes, PublicURL: cfg.Config.CanonicalPublicURL,
		}, o.TrustEmails, oidc.Options{}); err != nil {
			return Output{}, fmt.Errorf("oidc config: %w", err)
		}
		srv.StartOIDCSweep(ctx, jb.Runner)
	}
	// Emails from an OIDC provider count only while it is this server's
	// and trusted for them (GITSTACK_OIDC_TRUST_EMAILS).
	rg.Gate.Boot("prune oidc emails", srv.PruneOIDCEmails)
	srv.WithGitHubApp(ghApp.Provider, ghApp.States, ghApp.Mirror)
	// The git side's stack operations, shared by the API and the UI. Their
	// callbacks reach this server's land gate and the same mirror. An API
	// commit (CommitFiles) is a push, so they also carry what the hook
	// socket's do for one: the plan gate, live updates, the sync meter and
	// the contribution chart.
	// Stacks whose reviews change are evaluated again in the background,
	// and their checks planned (policy-eval).
	evals := policyevals.NewStore(dbn.Read, dbn.DB)
	srv.WithPolicyEvals(evals)
	stacksCB := gitcallbacks.New(cfg.Config, gitcallbacks.Deps{
		Repos: reg.Store,
		Users: us,
		// An org member writes their org's repos: their stack operations
		// and API commits are a writer's, as on the HTTP side.
		OrgMembers: orgMembers,
		Resolver:   resolver,
		Bus:        bus.Bus,
		Meter:      meter,
		Activity:   act.Recorder,
		Measure:    storage.GitMeasurer{Git: gs.Lifecycle, Repos: reg.Store},
		Mirror:     ghApp.Mirror,
		Lands:      srv,
		Tickets:    srv.MirrorTickets(),
		Provider:   ghApp.Provider,
		Sizes:      sizes.Store,
		AdmitFetch: srv.AdmitLandFetch,
		Commits:    act.Commits,
		// An API commit into a lane is a lane push: the same block list
		// and new-account caps apply.
		NewAccounts:  srv.NewAccounts(),
		Moderation:   srv.Blocks(),
		Automerge:    amStore,
		PushPolicy:   srv,
		Integrations: intStore,
		Audit:        adminstate.NewAuditWriter(dbn.DB),
		Issues:       issueSvc,
		// An API commit into a lane passes the vouch gate, as a push does.
		Vouch:       srv.Vouch(),
		PolicyEvals: evals,
	})
	stacks := local.NewStacks(cfg.Config.RepoRoot, local.StacksConfig{Commit: cfg.Config.Commit, Limits: cfg.Config.Limits}, stacksCB)
	srv.WithStacks(stacks)
	// The git side's other repo-locked operations (review edits, CI
	// requests, GitHub syncs, PR materialize) catch their branch up first
	// too; what they record publishes where a stack operation's does.
	routeCatchUps(stacksCB, gs.CatchUps, ghIn.PRCatchUps)
	srv.WithRepoSizes(sizes.Store)
	srv.WithGitHubInbound(ghIn.Store, ghIn.WriteBack, ghIn.Poller, ghIn.Secret)
	srv.WithChecks(checkStore)
	srv.WithIntegrations(intStore)
	scopedTokens := scopedtokens.NewStore(dbn.Read, dbn.DB)
	srv.WithScopedTokens(scopedTokens)
	srv.WithCIRequests(cirequests.NewStore(dbn.Read, dbn.DB))
	srv.WithPushPolicy(pushpolicy.NewStore(dbn.Read, dbn.DB))
	srv.WithFindingDismissals(findings.NewStore(dbn.Read, dbn.DB))
	srv.WithGitHubMaterializer(ghIn.PullRequests, ghIn.PRCallbacks)
	srv.WithWebhookQueue(ghIn.WebhookQueue)
	srv.StartWebhookWorker(ctx)
	srv.StartWebhookRetention(ctx)
	srv.StartReconcilePoll(ctx)
	srv.WithCIConnectors(ciConnectors(cfg.Config, srv))
	srv.StartCIPoll(ctx)
	srv.StartCIDelivery(ctx)
	srv.StartCheckDeadlines(ctx)
	srv.StartPolicyEvals(ctx)
	srv.StartPushPolicy(ctx)
	srv.StartIssueCloses(ctx)
	srv.StartIssueEmail(ctx, dbn.DB)
	srv.StartHealthEmit(ctx)
	srv.StartBillingSweep(ctx)
	srv.StartSeatSync(ctx)
	srv.StartGitHubOrgMemberSweep(ctx)
	srv.StartBillingReconcile(ctx)
	// The review catch-up is the git side's own background job over the
	// repos the registry holds: it records a push whose post-receive did
	// not; its events go where a stack operation's do. Its first pass fills
	// a new server's repo caches, so the ready check waits for it.
	local.StartReviewCatchUp(ctx, jb.Runner, cfg.Config.RepoRoot, registeredRepos(ctx, reg.Store), stacksCB,
		rg.Gate.WarmUp("repo caches"))
	jb.Runner.Start(ctx, gs.RewriteJob)
	srv.StartSizeBackfill(ctx)
	srv.StartReviewSummaryCheck(ctx)
	srv.StartCommitIndex(ctx)
	// Batch GitHub imports from the import page: the worker requeues what a
	// restart interrupted, then runs items through ImportGitHubRepo.
	importBatches := importbatch.NewStore(dbn.Read, dbn.DB)
	importWorker := importbatch.NewWorker(importBatches, srv.ImportBatchImporter())
	rg.Gate.Boot("import batch recovery", importWorker.Recover)
	importWorker.Start(ctx, jb.Runner)

	relChecker := release.New(release.Options{
		Repo:     cfg.Config.UpdateCheck.Repo,
		Interval: cfg.Config.UpdateCheck.Interval,
		Disabled: cfg.Config.UpdateCheck.Disabled,
	})
	srv.WithRelease(relChecker)
	relChecker.StartRefresh(ctx, jb.Runner)
	// The docs' {{release}} names the newest published release, so a bump
	// deployed before its release is out never links to a missing
	// download; until the check answers, or with it off, buildinfo.Release.
	marketing.SetRelease(relChecker.Newest)

	// Phase E dev_auth wiring. Conditionally mounts POST /auth/dev/login.
	// The boot validator in cmd/gitstack-server/main.go enforces the
	// production-refusal + WARN banner; this graft node just toggles the
	// route.
	srv.WithDevAuth(cfg.Config.Auth.DevAuth)

	// Phase F CLI handshake: shared by every server, swept by the shared
	// backend's cluster job, which also deletes an expired approved
	// handshake's device.
	cliStore := clihandshake.NewSharedStore(dbn.Shared, time.Now, ds)
	cliStore.StartSweep(ctx, jb.Runner, time.Minute)
	srv.WithCLIHandshake(cliStore)

	// The settings billing pages need a nil-safe StartPortal function value:
	// billing is disabled (no Stripe secret key configured) on plenty of
	// self-hosted deployments, and starting a portal session always calls
	// through to Stripe, so it must stay nil'd unless a client is
	// configured. BillingState is different: it never calls Stripe at all
	// (it only reads resolver/plan/store state), so it's wired
	// unconditionally -- otherwise a self-hosted operator running
	// manual-only (gsadmin) grants would see "Billing is not enabled" on
	// their own settings page instead of their real tier.
	var startPortalFn func(ctx context.Context, ns, returnURL string) (string, error)
	if billingClient.Enabled() {
		startPortalFn = srv.StartPortal
	}
	billingStateFn := srv.BillingState

	// Mount the ui/server HTML routes onto the same chi.Router that
	// already serves /api/v1/* (and the cookie-auth+csrf middleware).
	// One process, one router. The old loopback UI proxy is gone with
	// the 2026-05-22 UI rebuild.
	// StartCheckout is nil when billing is disabled (no Stripe secret key),
	// so the /buy page renders its disabled copy and POST /buy/checkout 404s.
	var startCheckout func(ctx context.Context, ns, actorULID, actorEmail, interval string, seats int64) (string, error)
	if billingClient.Enabled() {
		startCheckout = srv.StartCheckout
	}
	// AdminBilling and AdminBillingList are nil when billing is disabled,
	// same convention as StartCheckout above -- the admin console then
	// omits the billing check, Paying cell and billing page entirely rather
	// than showing always-zero ones.
	var adminBilling func(ctx context.Context) (*adminhealth.Billing, error)
	var adminBillingList func(ctx context.Context) (*adminstate.BillingList, error)
	if billingClient.Enabled() {
		adminBilling = srv.AdminBillingFacts
		adminBillingList = srv.AdminBillingList
	}
	// The base and review stylesheets are build artifacts embedded at compile
	// time (ui/static/css/{app,review}.css, see ui/static.go). An empty embed
	// means the build skipped `bun run build:css`, so the UI would render
	// unstyled. Warn always; in a real deployment (dev-auth off) refuse to
	// start so a broken image fails the healthcheck instead of being promoted.
	// Dev and integration runs (dev-auth on) only warn — watch:css may lag and
	// the suites do not assert styling.
	if ui.AppCSS() == "" || ui.ReviewCSS() == "" {
		log.Warn("embedded app.css or review.css is empty; run `mage ui build` (build:css) or the UI renders unstyled")
		if !cfg.Config.Auth.DevAuth {
			return Output{}, fmt.Errorf("embedded app.css or review.css is empty; the build must run `bun run build:css` before `go build` (see ui/static.go)")
		}
	}
	// The public site's dev mode (mage sandbox sets GITSTACK_SITE_DEV_ROOT to
	// the checkout): docs and blog read from the checkout's files on every
	// change, drafts included, and tagged with their source file and lines
	// for an editor overlay. Dev-auth runs only, so a deployment can never
	// serve drafts.
	if root := os.Getenv("GITSTACK_SITE_DEV_ROOT"); root != "" {
		if cfg.Config.Auth.DevAuth {
			marketing.ServeFromDisk(root)
			log.Info("site content served from disk (dev mode)", "root", root)
		} else {
			log.Warn("GITSTACK_SITE_DEV_ROOT is ignored without dev auth: the site serves its embedded content")
		}
	}
	// GitHubSyncNow is nil when github inbound is not configured, so the repo
	// page hides its "Sync GitHub" button — the StartCheckout convention.
	var githubSyncNow func(ctx context.Context, ns, name string) error
	if ghIn.Poller != nil {
		githubSyncNow = srv.SyncGitHubNow
	}
	agreeCLA := func(ctx context.Context, rec *registry.Repo, base, userULID, blob, reviewID string) error {
		_, err := srv.AgreeCLA(ctx, rec, base, userULID, blob, reviewID)
		if errors.Is(err, httpapi.ErrCLAChanged) {
			return uiserver.ErrCLAChanged
		}
		return err
	}
	if err := uiserver.RegisterRoutes(srv.Router(), uiserver.Options{
		Hosted:             cfg.Config.Hosted,
		TrialAvailable:     cfg.Config.Hosted && cfg.Config.Plans.Enforce,
		Users:              us,
		Activity:           act.Recorder,
		Repos:              reg.Store,
		RepoRoot:           cfg.Config.RepoRoot,
		Git:                gs.Reads,
		History:            gs.History,
		Rewrites:           gs.Rewrites,
		StorageDeletes:     cfg.Config.Storage.Deletes,
		Diffs:              gs.Diffs,
		Search:             gs.Search,
		Reviews:            gs.Reviews,
		ReviewWrites:       gs.ReviewWrites,
		Stacks:             stacks,
		Settings:           gs.Settings,
		Sessions:           sess,
		Bus:                bus.Bus,
		Devices:            ds,
		RevokeScopedTokens: scopedTokens.DeleteByUser,
		Feedback:           fs,
		Analytics:          an.Client,
		AhrefsAnalyticsKey: cfg.Config.AhrefsAnalyticsKey,
		DevAuth:            cfg.Config.Auth.DevAuth,
		GitHubOAuthEnabled: cfg.Config.GitHubOAuth.ClientID != "",
		SignupOpen:         srv.SignupOpen,
		SetupOpen:          srv.SetupOpen,
		ServerSettings:     serverSettings.Store,
		PasskeySignupOpen:  passkeysOn && cfg.Config.Auth.PasskeySignupWarning("open", true) != "",
		GitHubManifest:     githubManifestFlow(cfg.Config, localGitHub),
		UsagePayload: func(ctx context.Context) (string, error) {
			p, err := usageping.Build(ctx, usageSource)
			return p.JSON(), err
		},
		UsagePingURL:        pinger.URL(),
		InviteSignupMethods: srv.InviteSignupMethods,
		GitHubAppEnabled:    cfg.Config.GitHubApp.Mode != "",
		GitHubAppMode:       cfg.Config.GitHubApp.Mode,
		GitHubLive: func() uiserver.GitHubLiveState {
			signIn, mode := srv.GitHubNow()
			return uiserver.GitHubLiveState{SignIn: signIn, AppMode: mode}
		},
		GitHubAppProvider:       ghApp.Provider,
		GitHubSecretKey:         cfg.Token,
		Mirror:                  ghApp.Mirror,
		DevDistURL:              os.Getenv("GS_UI_DEV_DIST"),
		Issues:                  ghIn.Store,
		IssueTrackers:           issueSvc,
		IssueSettings:           issueSvc,
		IssueStacks:             uiserver.NewIssueStacks(reg.Store, issueSvc, gs.Reviews),
		Checks:                  checkStore,
		PolicyBroken:            srv.PushPolicyStore(),
		Builders:                srv.BuildersService(),
		ReviewAggregate:         srv.LiveReviewAggregate,
		ScriptChecks:            srv.ScriptCheckReader,
		Moderation:              uiModeration{srv},
		ScopedTokens:            uiScopedTokens{srv},
		Vouch:                   uiVouch{srv},
		ContributedRepos:        contributedRepos(rd.LaneRepos),
		AgreeCLA:                agreeCLA,
		Automerge:               amStore,
		Pins:                    pins.NewStoreRW(dbn.Read, dbn.DB),
		QueueMutes:              queuemutes.NewStoreRW(dbn.Read, dbn.DB),
		Reverts:                 arStore,
		GitHubSyncNow:           githubSyncNow,
		OrgNamespaces:           orgNS,
		OrgMembers:              orgMembers,
		ImportGitHubRepo:        srv.ImportGitHubRepo,
		CreateGitHubRepo:        srv.CreateGitHubRepo,
		MirrorRepoToGitHub:      srv.MirrorRepoToGitHub,
		GitHubMirrorRemoval:     srv.GitHubMirrorRemoval,
		RemoveGitHubMirror:      srv.RemoveGitHubMirror,
		CreateRepo:              srv.CreateRepo,
		GitHubImportListing:     srv.GitHubImportListing,
		ImportBatches:           importBatches,
		ImportWorker:            importWorker,
		CollabQuotaExceeded:     srv.CollabQuotaExceededFunc(),
		SeatQuotaExceeded:       srv.SeatQuotaExceededFunc(),
		NamespaceReadOnlyReason: srv.NamespaceReadOnlyReasonFunc(),
		RepoReadOnlyReason:      srv.RepoReadOnlyReasonFunc(),
		TrialEnding:             srv.TrialEndingFunc(),
		Audit:                   srv.RecordAuditAs,
		CLILogins:               &cliLoginsAdapter{devices: ds, store: cliStore},
		ReauthMethods:           srv.ReauthMethods,
		SignInMethods:           srv.SignInMethods,
		RecoveryCodes:           srv.RecoveryCodes(),
		Plans:                   planStore,
		BillingState:            billingStateFn,
		NamespaceGrace:          srv.NamespaceGrace,
		NamespaceStorage:        srv.NamespaceStorage,
		NamespaceCounts:         srv.NamespaceCounts,
		StartPortal:             startPortalFn,
		Invites:                 inviteSvc,
		PublicURL:               uiServerPublicURL(cfg),
		NoreplyHost:             cfg.Config.NoreplyHost(),
		InviteEmail:             emailClient,
		ContactEmails:           contactEmails,
		Notices:                 notifier,
		Mailer:                  emailClient,
		StartCheckout:           startCheckout,
		AdminStatus:             srv.AdminHealthStatus,
		AdminActivity:           srv.AdminActivity,
		AdminSignup:             srv.AdminSignupCapacityFacts,
		AdminBilling:            adminBilling,
		AdminUsage:              usageSource.Recent,
		AdminAudit:              srv.AdminRecentAudit,
		AdminBillingList:        adminBillingList,
		Releases:                relChecker,
		AdminEnvironment:        os.Getenv("RAILWAY_ENVIRONMENT_NAME"),
		AdminDeployCommit:       os.Getenv("RAILWAY_GIT_COMMIT_SHA"),
		AdminPostHogProjectURL:  cfg.Config.PostHog.ProjectURL,
		AdminUsers:              srv.AdminListUsers,
		AdminUserDetail:         srv.AdminUserDetail,
		AdminSetUserAccess:      srv.AdminSetUserAccess,
		AdminSignOutUser:        srv.AdminSignOutUser,
		AdminUserInvites:        srv.AdminUserInvites,
		AdminRepoDetail:         srv.AdminRepoDetail,
		AdminRepoListings:       srv.AdminRepoListings,
		AdminNamespaces:         srv.AdminNamespaceFacts,
		AdminStorageReport:      srv.AdminStorageReport,
		AdminStorageExplain:     srv.AdminStorageExplain,
		InstallServerErrorPage:  srv.WithServerErrorPage,
		InstallDashboardRepos:   srv.WithDashboardRepos,
		InstallBrowserErrorPage: srv.WithBrowserErrorPage,
		WarmSite:                cfg.Config.Hosted,
	}); err != nil {
		return Output{}, fmt.Errorf("ui register routes: %w", err)
	}

	// ReadHeaderTimeout bounds the slow-header (Slowloris) window. ReadTimeout
	// and WriteTimeout are deliberately left unset: the SSE event stream and
	// large git pushes are long-lived and would be killed by a write deadline.
	httpSrv := &http.Server{
		Addr:              cfg.Config.Listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 30 * time.Second,
	}
	httpSrv.RegisterOnShutdown(srv.BeginShutdown)
	return Output{Server: httpSrv, API: srv}, nil
}

// uiServerPublicURL is the production trust-boundary adapter. The UI may use
// request hosts only for loopback development, so it receives the canonical
// operator/platform origin rather than Config.PublicURL's synthesized
// localhost fallback.
func uiServerPublicURL(cfg serverconfig.Output) string {
	return cfg.Config.CanonicalPublicURL
}

// cliLoginsAdapter implements uiserver.CLILogins over the handshake and
// devices stores: the gs login confirm page's approve and deny.
type cliLoginsAdapter struct {
	devices devices.Store
	store   *clihandshake.Store
}

// Lookup implements uiserver.CLILogins.
func (a *cliLoginsAdapter) Lookup(ctx context.Context, handshakeID string) (clihandshake.Pending, bool, error) {
	return a.store.Lookup(ctx, handshakeID)
}

// Deny implements uiserver.CLILogins.
func (a *cliLoginsAdapter) Deny(ctx context.Context, handshakeID string) error {
	return a.store.Cancel(ctx, handshakeID)
}

// Approve implements uiserver.CLILogins: the signed-in person approved
// the login on the confirm page, typing code.
//
//  0. Check code against the login's user code (clihandshake.CheckCode),
//     which counts a wrong one and locks the login at the limit. Nothing
//     is minted for a wrong code. A code-optional login (begun by a gs
//     too old to print the code, before a gs that prints it was
//     published; clihandshake.Pending.CodeOptional) skips the check.
//  1. Mint a fresh plaintext token via auth.NewToken.
//  2. Create a devices.Device row owning the token hash, named as the
//     CLI named itself at begin, an agent's when the login asked for one
//     (clihandshake.Pending.Agent).
//  3. Call clihandshake.MarkReady so the polling CLI's Claim returns the
//     token.
//
// A handshake that is gone or no longer pending is refused before a
// device is made. If it stops being pending in between (another approval
// or a deny won the race), MarkReady refuses and the new device is
// deleted, so a handshake never leaves more than one device.
func (a *cliLoginsAdapter) Approve(ctx context.Context, handshakeID, code string, user *users.User) (string, error) {
	p, ok, err := a.store.Lookup(ctx, handshakeID)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", clihandshake.ErrNotFound
	}
	if p.Status != clihandshake.StatusPending {
		return "", clihandshake.ErrNotPending
	}
	if !p.CodeOptional {
		if err := a.store.CheckCode(ctx, handshakeID, code); err != nil {
			return "", err
		}
	}
	plaintext, err := auth.NewDeviceToken()
	if err != nil {
		return "", fmt.Errorf("mint token: %w", err)
	}
	devULID, err := ulid.New()
	if err != nil {
		return "", fmt.Errorf("mint device ulid: %w", err)
	}
	if err := a.devices.Create(ctx, devices.Device{
		ULID: devULID, UserULID: user.ULID,
		Name:      p.DeviceName,
		TokenHash: auth.HashToken(plaintext),
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Agent:     p.Agent,
	}); err != nil {
		return "", fmt.Errorf("create device: %w", err)
	}
	if err := a.store.MarkReady(ctx, handshakeID, user.ULID, devULID, plaintext); err != nil {
		if delErr := a.devices.Delete(ctx, devULID); delErr != nil {
			log.ErrorContext(ctx, "gs login: delete device of a refused approval",
				"device", devULID, "err", delErr)
		}
		return "", fmt.Errorf("mark handshake ready: %w", err)
	}
	return devULID, nil
}

// registeredRepos lists the repos the registry holds, for the git side's
// background jobs.
func registeredRepos(ctx context.Context, store registry.Store) func() []gitserver.RepoID {
	return func() []gitserver.RepoID {
		rows := store.List(ctx)
		out := make([]gitserver.RepoID, len(rows))
		for i, r := range rows {
			out[i] = r.RepoID()
		}
		return out
	}
}

// routeCatchUps sends the events of what the sinks' catch-ups record to
// cb, the stack operations' callbacks: live updates on the bus and the CI
// sweep, as a push's post-receive gets. Each sink keeps its own publisher
// for its own events, so nothing else it publishes changes; only a repo
// whose review data is in Postgres catches up, so on git cb receives
// nothing new. A nil sink (GitHub inbound not wired) is skipped.
func routeCatchUps(cb local.Publisher, sinks ...local.CatchUpEvents) {
	for _, sink := range sinks {
		if sink != nil {
			sink.PublishCatchUpsTo(cb)
		}
	}
}

// contributedLookback is how long after a lane's review lands its repo
// stays among the contributor's repos.
const contributedLookback = 30 * 24 * time.Hour

// contributedRepos is uiserver.Options.ContributedRepos over the review
// data's LaneRepos; nil when the review data is not served.
func contributedRepos(laneRepos func(context.Context, string, time.Time) ([]string, error)) func(context.Context, string) ([]string, error) {
	if laneRepos == nil {
		return nil
	}
	return func(ctx context.Context, userULID string) ([]string, error) {
		return laneRepos(ctx, userULID, time.Now().Add(-contributedLookback))
	}
}

// applyStoredGitHub installs the GitHub App the setup wizard stored (or,
// once it is removed, env's, which configures none): the provider every
// consumer holds through swap, and GitHub sign-in through the App's OAuth
// client unless env names one. A stored App that does not build is
// logged and leaves the running one in place.
func applyStoredGitHub(cfg *config.Config, st *settings.Store, swap *githubapp.Swap, srv *httpapi.Server, envOAuth githuboauth.Config) {
	app, oauth := st.GitHub(cfg.GitHubApp, cfg.GitHubOAuth)
	p, err := githubapp.NewProvider(app)
	if err != nil {
		log.Error("stored GitHub App not installed", "err", err)
		return
	}
	swap.Set(p)
	ghCfg := envOAuth
	ghCfg.ClientID, ghCfg.ClientSecret = oauth.ClientID, oauth.ClientSecret
	var client githuboauth.Client
	if ghCfg.ClientID != "" && ghCfg.ClientSecret != "" {
		client = githuboauth.NewClient(ghCfg)
	}
	srv.SetGitHub(httpapi.GitHubLive{
		OAuth: ghCfg, OAuthClient: client,
		WebhookSecret: app.WebhookSecret, AppMode: app.Mode, AppSlug: app.Slug,
	})
	log.Info("GitHub App installed from the stored settings", "app_id", app.AppID, "slug", app.Slug, "sign_in", client != nil)
}

// githubManifestFlow is where /admin/server's Connect GitHub registers an
// App: github.com, or the stand-in for GitHub on a dev server that runs
// it. It is off while env configures the App, and while the public URL is
// one GitHub could not send webhooks and sign-ins back to: localhost, an
// IP address, or none set.
func githubManifestFlow(cfg *config.Config, local *fakegithub.GitHub) uiserver.GitHubManifestFlow {
	if cfg.GitHubApp.Mode != "" {
		return uiserver.GitHubManifestFlow{EnvApp: true}
	}
	if local != nil {
		return uiserver.GitHubManifestFlow{
			WebBase: local.ManifestWebBase(), APIBase: local.ManifestAPIBase(),
			Client: &http.Client{Transport: local.Transport()},
		}
	}
	flow := uiserver.GitHubManifestFlow{WebBase: "https://github.com", APIBase: "https://api.github.com"}
	if !publicToGitHub(cfg.CanonicalPublicURL) {
		flow.Off = "GitHub can only reach this server at a public address. Set GITSTACK_PUBLIC_URL to it and restart."
	}
	return flow
}

// publicToGitHub reports whether GitHub could reach u: a URL on a domain
// other than localhost.
func publicToGitHub(u string) bool {
	parsed, err := url.Parse(u)
	if err != nil || parsed.Hostname() == "" {
		return false
	}
	host := parsed.Hostname()
	return host != "localhost" && !strings.HasSuffix(host, ".localhost") && net.ParseIP(host) == nil
}

// ciConnectors is the CI services the server calls directly: Buildkite,
// on api.buildkite.com, or on the sandbox's stand-in under
// GITSTACK_BUILDKITE_MODE=local (which config allows only with dev login).
func ciConnectors(cfg *config.Config, srv *httpapi.Server) connect.Registry {
	bk := buildkite.CI{}
	if cfg.CI.BuildkiteMode == config.BuildkiteLocal && cfg.Auth.DevAuth {
		_, bk = srv.UseLocalBuildkite()
		log.Info("buildkite: using the sandbox's stand-in", "path", fakebuildkite.Path)
	}
	hook := webhook.CI{PublicURL: cfg.PublicURL, AllowPrivate: cfg.CI.WebhookAllowPrivate, AllowLoopback: cfg.CI.WebhookAllowLoopback}
	return connect.Registry{bk.Kind(): bk, hook.Kind(): hook}
}

// issueTrackers is the issue trackers a server runs: GitStack's own,
// GitHub's over the inbound projection and its write-back, and the HTTP
// kind, which calls its adapters under the CI webhook kind's address
// rules (GITSTACK_CI_WEBHOOK_ALLOW_PRIVATE).
func issueTrackers(cfg *config.Config, ghIn githubinboundnode.Output, own *gitstackissues.Tracker) connect.Trackers {
	gh := githubissues.New(ghIn.Store, ghIn.WriteBack)
	ht := httptracker.New(cfg.PublicURL, cfg.CI.WebhookAllowPrivate, cfg.CI.WebhookAllowLoopback)
	return connect.Trackers{gh.Kind(): gh, own.Kind(): own, ht.Kind(): ht}
}
