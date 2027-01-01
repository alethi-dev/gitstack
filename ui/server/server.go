// Package server is the HTTP layer of the new gitstack UI. It
// registers templ-rendered HTML page routes onto a chi.Router owned
// by the existing internal/server/httpapi.Server — one process, one
// router, two route trees (JSON under /api/v1/*, HTML everywhere
// else).
//
// Options carries direct in-process dependencies — data access in
// ui/server is direct Go imports. No runtime DI wrapper. Tests
// construct an Options with real-ish in-process stores via
// ui/server/testutil. Add a field here when a downstream plan needs a
// new dependency.
package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/changelog"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/activity"
	"github.com/alethi-dev/gitstack/internal/server/adminhealth"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/analytics"
	"github.com/alethi-dev/gitstack/internal/server/autorevert"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/identity/contactemail"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/invites"
	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/recoverycodes"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/importbatch"
	"github.com/alethi-dev/gitstack/internal/server/notices"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/settings"
	"github.com/alethi-dev/gitstack/internal/server/usageping"
	"github.com/alethi-dev/gitstack/ui/ogcard"
	"github.com/alethi-dev/gitstack/ui/views"
)

// adminHealthPrimeTimeout bounds the admin health snapshot's first load,
// which the server makes as it starts.
const adminHealthPrimeTimeout = 10 * time.Second

// Options is the dependency bundle RegisterRoutes consumes. Users, Repos,
// RepoRoot, Sessions, Bus, Devices and Feedback are required
// (RegisterRoutes returns an error when one is missing); the rest are
// optional as each documents.
type Options struct {
	// Users is the token and identity store, the app database's store.
	Users users.Store

	// Repos is the repo metadata store, the app database's store.
	Repos registry.Store

	// RepoRoot is the absolute directory under which bare repos live,
	// each placed by its stable id.
	RepoRoot string

	// Git is the git side's read operations, which code browse and the
	// repo home use instead of opening repos under RepoRoot. Nil reads
	// RepoRoot in-process (gitserver/local), as tests do.
	Git gitserver.Reads
	// History, Diffs and Search are the git side's history reads (History
	// pages, commit page, navbar commit lookup), diff reads (review,
	// commit and uncovered diffs, the branch-delta preview) and code
	// search. Nil reads RepoRoot in-process (gitserver/local), as tests
	// do; a test that observes the code search engine passes a local
	// server built WithCodeSearch.
	History gitserver.History
	Diffs   gitserver.Diffs
	Search  gitserver.Search
	// Rewrites is the git side's history rewrites: the owner's pages, and
	// following commit ids from before one. Nil has neither.
	Rewrites gitserver.Rewrites
	// StorageDeletes is whether this server deletes files its storage no
	// longer needs (GITSTACK_STORAGE_DELETES).
	StorageDeletes bool

	// Reviews is the git side's review reads: review pages, the dashboard
	// and queue, search, history and stack views read review state through
	// it. Nil reads RepoRoot in-process (gitserver/local), as tests do.
	Reviews gitserver.ReviewReads
	// ReviewWrites is the git side's review writes; the stack description
	// form goes through it. Nil writes RepoRoot in-process.
	ReviewWrites gitserver.Reviews
	// Stacks is the git side's stack operations; the web forms that open a
	// review go through it. Nil builds an in-process one over RepoRoot with
	// no app callbacks, enough for CreateReview, which asks the app
	// nothing.
	Stacks gitserver.Stacks

	// Settings proposes repo-settings edits and reads the .gitstack files.
	// Nil runs them over RepoRoot in-process (gitserver/local), as tests do.
	Settings gitserver.Settings

	// Sessions is the cookie-session store. Used by the auth middleware
	// and by the login/logout handlers.
	Sessions *sessions.Store

	// Bus is the in-process event bus. SSE pages subscribe through it.
	Bus *events.Bus

	// Devices is the per-device token store; the /settings/devices page
	// renders the caller's device rows from it. Interface so tests can
	// inject an in-memory fake.
	Devices devices.Store

	// RevokeScopedTokens deletes every scoped token a user made and
	// returns how many went (scopedtokens.Store.DeleteByUser); removing a
	// sign-in method with "Sign out every device and token" ticked calls
	// it. Optional: nil revokes none.
	RevokeScopedTokens func(ctx context.Context, userULID string) (int64, error)

	// Feedback is the site-wide bug report / feature request store.
	// Required — RegisterRoutes returns an error if nil, matching the
	// behaviour of all other store fields.
	Feedback feedback.Store

	// Analytics is the PostHog client. Optional — the nil/disabled
	// client renders no browser snippet, mounts no /_ingest proxy, and
	// captures nothing. Tests omit it.
	Analytics *analytics.Client
	// AhrefsAnalyticsKey loads Ahrefs Web Analytics on the public site
	// pages. Optional — empty renders no script.
	AhrefsAnalyticsKey string

	// DevAuth mirrors cfg.Auth.DevAuth. When true, /login renders a
	// stub dev-login form that POSTs to /auth/dev/login (the route
	// itself is mounted by internal/server/httpapi's WithDevAuth). The
	// flag is intentionally NOT required at newServer — false is a
	// valid production default.
	DevAuth bool

	// GitHubOAuthEnabled is true iff cfg.GitHubOAuth.ClientID is set,
	// which is the condition under which /auth/github/start is mounted
	// (see internal/server/nodes/httpapi/httpserver.go). When false the
	// /login page hides the "Sign in with GitHub" button so users don't
	// click a link that 404s. Optional; defaults to false.
	GitHubOAuthEnabled bool

	// SignupOpen reports whether the visitor could create an account now
	// (signup open to anyone, or a live invite in the browser); /login
	// then links to /signup. Optional; nil never links.
	SignupOpen func(*http.Request) bool

	// InviteSignupMethods names the ways an invited person can create an
	// account on this server, for the Invites section ("GitHub", "a
	// passkey", the OIDC provider's name). Optional; nil names none.
	InviteSignupMethods func() []string

	// GitHubAppEnabled is true when repository import/mirroring is configured.
	// GitHubAppProvider is the same provider used by the JSON API; the SSR
	// namespace import form uses it to provide a browser-native import path.
	GitHubAppEnabled  bool
	GitHubAppMode     string
	GitHubAppProvider githubapp.Provider
	// SetupOpen reports whether the server has no users yet, so / and
	// /login send every visitor to the setup wizard (/setup). Optional;
	// nil never sends.
	SetupOpen func(*http.Request) bool

	// ServerSettings are the settings an admin changes on /admin/server
	// (internal/server/settings). Optional; nil answers that page 404.
	ServerSettings *settings.Store
	// GitHubManifest is Connect GitHub's manifest flow on /admin/server.
	GitHubManifest GitHubManifestFlow
	// PasskeySignupOpen is whether passkey signup admits anyone while
	// sign-up is open to anyone: the server offers passkeys,
	// GITSTACK_PASSKEY_SIGNUP is on and the hosted rule is off
	// (config.AuthConfig.PasskeySignupWarning). /admin/server then warns
	// under its Anyone choice.
	PasskeySignupOpen bool
	// UsagePayload is the usage ping's payload as JSON, shown on
	// /admin/server. Optional.
	UsagePayload func(context.Context) (string, error)
	// UsagePingURL is where the usage ping goes, named on /admin/server.
	UsagePingURL string

	// GitHubLive, when set, decides GitHubOAuthEnabled, GitHubAppEnabled
	// and GitHubAppMode on each request: a GitHub App the setup wizard
	// stores turns them on without a restart. Nil keeps the fields.
	GitHubLive      func() GitHubLiveState
	GitHubSecretKey string

	// Mirror is the same GitHub mirror push queue the JSON API uses. SSR
	// handlers that move branch refs entirely server-side (the landing
	// policy proposal flow) enqueue the move through it so a linked GitHub repo does
	// not serve a stale tip. Optional — nil skips mirroring, and
	// Enqueue is itself nil-safe.
	Mirror *githubapp.Mirror

	// DevDistURL, if non-empty, switches /static/dist/* serving from
	// the embedded FS to a reverse proxy at this URL (vite-dev with
	// HMR). Set via the GS_UI_DEV_DIST env var by `mage ui dev`.
	// Parsed and validated at newServer time so a misconfigured env
	// var fails at startup, not on the first asset request.
	DevDistURL string

	// Issues is the read-only interface to the GitHub inbound store.
	// Provides ListIssues, GetIssue, ListComments and CountIssues.
	// Populated by the httpserver graft node from
	// githubinboundnode.Output.Store. Optional — nil
	// is valid when the GitHub inbound feature is not configured.
	Issues githubinbound.Reader
	// IssueStacks says which stacks name a repo's issues (NewIssueStacks).
	// Nil hides the issues pages' Linked review column, rail section and
	// In a stack tab; see IssueStackLinks.
	IssueStacks IssueStackLinks
	// IssueTrackers is the repos' issue trackers (package issues); the
	// repo home lists a repo's open GitHub issues through its GitHub
	// tracker. Nil shows none.
	IssueTrackers IssueTrackers
	// IssueSettings configures repos' trackers on the settings page (an
	// issues.Service); nil hides the Issues section.
	IssueSettings IssueSettings
	// Checks is the neutral CI results the stack and dashboard views read
	// (every connector's, GitHub's included); nil reads as none reported.
	Checks checks.Reader
	// PolicyBroken reads which base branches' push(p) failed, for the
	// repo home's and the dashboard's "policy broken"; nil reads as none.
	PolicyBroken PolicyBrokenReader
	// Builders manages repos' builders on the settings page; nil hides
	// the Builders section.
	Builders BuildersService

	// ReviewAggregate builds a review aggregate exactly as the JSON API's
	// GET /api/v1/repos/{ns}/{name}/reviews/{id} serves it (live check and CI
	// state included) and returns its response ETag and the review's own
	// required-check result. The review page renders from it and seeds its
	// islands' shared store with that ETag, so their first revalidation is a
	// 304 instead of a full refetch. Wired from
	// httpapi.Server.LiveReviewAggregate. Optional: nil renders the git
	// aggregate undecorated and seeds no ETag.
	ReviewAggregate func(
		ctx context.Context, ns, name, reviewID, viewPatchset, filter, callerULID string,
	) (*aggregate.Aggregate, string, checkpolicy.Result, error)

	// ScriptChecks reads a review's per-review check results for
	// policy.star's r.checks, so the dashboards judge each review on the
	// same input the land gate does. Wired from
	// httpapi.Server.ScriptCheckReader. Optional: nil reads none.
	ScriptChecks func(ctx context.Context, rec *registry.Repo, rev *store.Review) reviewpolicy.CheckReader

	// AgreeCLA records userULID agreeing to rec's CLA as base has it for
	// review reviewID's land, blob being the file they read: the review
	// page's Agree, the same record
	// POST /api/v1/repos/{ns}/{name}/cla/agree makes. Wired from
	// httpapi.Server.AgreeCLA. Optional: nil shows the strip without
	// Agree.
	AgreeCLA func(ctx context.Context, rec *registry.Repo, base, userULID, blob, reviewID string) error

	// ContributedRepos are the ids of the repos where userULID's lane has
	// a review they would still look for (an open one, or one landed in
	// the last 30 days), from the review data. Optional: nil lists none.
	ContributedRepos func(ctx context.Context, userULID string) ([]string, error)

	// Moderation blocks users on a public repo from its settings page:
	// the same block the JSON API's /blocks routes make, which also drops
	// the user's lanes. Wired from httpapi.Server. Optional: nil hides the
	// settings page's Blocked section.
	Moderation RepoModeration

	// ScopedTokens makes, lists and revokes scoped tokens: /settings'
	// Tokens section and a repo's settings' Tokens section. Wired from
	// httpapi.Server. Optional: nil hides both.
	ScopedTokens ScopedTokens

	// Vouch reads and edits a repo's trust list: the review page's vouch
	// strip and the settings page's Vouch section. Wired from
	// httpapi.Server. Optional: nil hides both.
	Vouch RepoVouch

	// Automerge reads the per-branch automerge flag so the review page can
	// render the action-panel checkbox in its current state. Populated by the
	// httpserver graft node. Optional — nil renders the checkbox off.
	Automerge AutomergeReader

	// Pins keeps each namespace's pinned repositories (pins.Store): the
	// tiles on a user's dashboard and their home. Optional: nil shows no
	// pinned section anywhere.
	Pins PinStore

	// QueueMutes keeps the repos each person leaves out of their queue
	// (queuemutes.Store). Optional: nil mutes nothing and leaves the
	// setting off the settings page.
	QueueMutes QueueMuteStore

	// Reverts reads how the auto-revert watcher reverted a landed review,
	// for the review page's Reverted strip. Optional: nil shows none.
	Reverts RevertedReader

	// GitHubSyncNow runs one synchronous inbound GitHub sync for a linked repo
	// (issues, pull requests, and the advance-only branch fast-forward) — the
	// seam behind the repo home page's "Sync GitHub" button. Wired from
	// httpapi.Server.SyncGitHubNow when github inbound is configured.
	// Optional — nil hides the button and 404s the route.
	GitHubSyncNow func(ctx context.Context, ns, name string) error

	// OrgNamespaces is the org-scoped namespace store for GitHub org repo
	// import. Wired in production (see nodes/httpapi) and in test setup
	// (see testutil); the org-namespace handlers assume it is non-nil.
	OrgNamespaces registry.OrgNamespaceStore

	// OrgMembers is the org membership store: EnsureOrg seeds the creating
	// user as owner and the installation-refresh sync upserts member rows.
	// Wired in production and testutil; the org-import handler assumes it is
	// non-nil, the membership sync no-ops when it is nil.
	OrgMembers registry.OrgMemberStore

	// CLILogins backs the gs login confirm page (/login/cli). Wired by the
	// serve graft node over the handshake and devices stores. Optional:
	// nil answers the page with 404.
	CLILogins CLILogins

	// ReauthMethods lists the sign-in methods an account can
	// re-authenticate with, for /login/reauth. Wired from
	// httpapi.Server.ReauthMethods. Optional: nil lists none.
	ReauthMethods ReauthMethods
	// SignInMethods is the sign-in methods this server offers
	// (httpapi.Server.SignInMethods). The settings page's Sign-in methods
	// section labels the viewer's identities by them, and lets one go only
	// while another works here. Optional: nil offers none, so no identity
	// works and none can be removed.
	SignInMethods func() methods.Set
	// RecoveryCodes is the account recovery code store
	// (httpapi.Server.RecoveryCodes): the Settings row, and the page that
	// makes and shows a set. Optional: nil leaves both off.
	RecoveryCodes *recoverycodes.Store

	// Audit records a privileged mutation (org member management) in the
	// admin audit log, attributed to actorULID. Wired from
	// httpapi.Server.RecordAuditAs so SSR-initiated privilege changes land in
	// the same trail as the admin API's. Optional - nil skips recording.
	Audit func(ctx context.Context, actorULID, action, targetType, targetID string, args map[string]any)

	// ImportGitHubRepo imports a GitHub repository: the same import gs repo
	// import runs, with every guard it carries (repo and storage quotas, the
	// operator size cap, low-disk read-only mode, the create/import
	// admission pool). The import form owns only its own authorization and
	// how a refusal reads in the card. Wired from
	// httpapi.Server.ImportGitHubRepo. Optional: nil answers the form with
	// "not configured".
	ImportGitHubRepo func(ctx context.Context, req GitHubImportRequest) (registry.Repo, error)

	// CreateGitHubRepo creates a GitHub repository and the GitStack repo
	// mirroring it: the same create gs repo create --github runs, inside the
	// same create/import admission pool. It reports whether mirroring still
	// waits on the GitHub App being installed on the new repository. Wired
	// from httpapi.Server.CreateGitHubRepo. Optional: nil answers the form
	// with "not configured".
	CreateGitHubRepo func(ctx context.Context, req GitHubCreateRequest) (rec registry.Repo, pendingInstall bool, err error)

	// MirrorRepoToGitHub creates a GitHub repository for an existing repo,
	// links it as the repo's mirror and starts pushing every branch: the
	// same mirror gs repo mirror-github sets up, with every guard it
	// carries. The settings form owns only its own authorization and how a
	// refusal reads. A refusal is a *GitHubRepoError. Wired from
	// httpapi.Server.MirrorRepoToGitHub. Optional: nil answers the form
	// with "not configured".
	MirrorRepoToGitHub func(ctx context.Context, req GitHubMirrorRequest) (GitHubMirrorResult, error)

	// GitHubMirrorRemoval reads what removing a repo's GitHub mirror would
	// meet, and RemoveGitHubMirror removes it unless something blocks it
	// (removed false, with the blockers). Wired from httpapi.Server's
	// methods of the same names. Optional: nil leaves the Settings
	// section without the removal.
	GitHubMirrorRemoval func(ctx context.Context, rec *registry.Repo) (GitHubMirrorRemoval, error)
	RemoveGitHubMirror  func(ctx context.Context, actor *users.User, rec *registry.Repo) (GitHubMirrorRemoval, bool, error)

	// CreateRepo creates a GitStack-hosted repo with no GitHub repository:
	// the create gs repo create runs (POST /api/v1/repos), with its owner
	// check, plan limit and admission pool. The create card's GitStack-only
	// create calls it. Wired from httpapi.Server.CreateRepo. Optional: nil
	// leaves the card without it.
	CreateRepo func(ctx context.Context, req RepoCreateRequest) (registry.Repo, error)

	// GitHubImportListing lists the GitHub accounts and repositories the
	// import page (/-/import/github) offers the viewer, with each account's
	// state and each repository's preflight facts. Wired from
	// httpapi.Server.GitHubImportListing. Optional: nil shows the page as
	// not configured.
	GitHubImportListing func(ctx context.Context, req GitHubImportListingRequest) (GitHubImportListing, error)

	// ImportBatches stores the import page's batches and ImportWorker runs
	// them (internal/server/importbatch). Optional: nil leaves the page
	// unable to start an import.
	ImportBatches *importbatch.Store
	ImportWorker  *importbatch.Worker

	// NamespaceReadOnlyReason names the plan limit that currently freezes ns,
	// or nil when ns may accept writes. The namespace home and repo home
	// pages use it to show the read-only banner with upgrade/export/
	// delete guidance to viewers who can act, and the banner quotes the
	// returned reason so it names the same limit and overage the git
	// transport 403 does.
	//
	// IN PRACTICE THAT LIMIT IS ALWAYS THE STORAGE POOL, because storage is the
	// only one that freezes a namespace (see views.CountUsage). A count ceiling
	// produces no reason and no banner; its passive surface is the settings
	// usage rows instead, fed by NamespaceCounts below -- deliberately
	// not this banner, which may only ever speak for a real freeze. The banner
	// still renders whatever clause it is handed rather than assuming storage:
	// the wording is single-sourced in billing.ReadOnlyReason, and a reason
	// recorded before its limit was identified must still read. Wired from
	// httpapi.Server.NamespaceReadOnlyReasonFunc, the reason-carrying form of
	// the NamespaceWritable seam git receive-pack and the JSON API consult.
	// Optional — nil means always writable, matching that seam's own
	// fail-open default when enforcement is off or no resolver is wired.
	NamespaceReadOnlyReason func(ctx context.Context, ns string) *billing.ReadOnlyReason

	// RepoReadOnlyReason is NamespaceReadOnlyReason for one repo: it also
	// names an ended trial of private repos (billing/trial.go), which the
	// repo page shows as its trial banner. Wired from
	// httpapi.Server.RepoReadOnlyReasonFunc. Optional: nil shows none.
	RepoReadOnlyReason func(ctx context.Context, rec *registry.Repo) *billing.ReadOnlyReason

	// TrialEnding is when a private repo's namespace's trial ends, and
	// whether the repo page warns about it now (its last days on the free
	// plan). Wired from httpapi.Server.TrialEndingFunc. Optional: nil
	// never warns.
	TrialEnding func(ctx context.Context, rec *registry.Repo) (time.Time, bool)

	// CollabQuotaExceeded reports whether granting user ulid access to rec
	// would push the NAMESPACE past its plan's member cap (Free 3, Pro 10,
	// Enterprise unlimited). The count is namespace-wide, so granting a second
	// private repo to someone who already has one consumes no slot; the repo
	// access-settings page refuses the add only when it returns true. Wired
	// from httpapi.Server.CollabQuotaExceededFunc
	// so the SSR page applies the same SKU gate as the JSON API. Optional —
	// nil means no gating, matching the API's behavior when plan enforcement
	// is off.
	CollabQuotaExceeded func(ctx context.Context, rec *registry.Repo, ulid string) bool

	// SeatQuotaExceeded reports whether an org namespace is at/over its plan's
	// member cap counted as org members (Free 3, Pro 10, Enterprise unlimited); the
	// org settings add-member form refuses the add when it returns true. Wired
	// from httpapi.Server.SeatQuotaExceededFunc. Optional — nil means no
	// gating, matching the API's behavior when plan enforcement is off.
	SeatQuotaExceeded func(ctx context.Context, ns string) bool

	// Activity is the contribution chart's rollup: user homes read their
	// chart from it. Optional; nil renders no chart.
	Activity *activity.Recorder

	// Plans reads a namespace's stored billing tier so the org settings page
	// can display it. Satisfied by *plans.Store. Optional — nil renders org
	// plans as the free tier (the same default an absent plan row has).
	Plans PlanReader

	// BillingState reads a namespace's billing lifecycle state (tier, who
	// manages it, seats, grace/renewal) for the settings billing pages.
	// Wired from httpapi.Server.BillingState. Nil when billing is disabled
	// (no Stripe secret key configured) -- the pages then render "Billing is
	// not enabled on this server."
	BillingState func(ctx context.Context, ns string) (views.BillingState, error)

	// NamespaceGrace is the grace banner's two fields of BillingState
	// (in grace, and the end date as BillingState formats it), read without
	// the rest of the settings page's state. Wired from
	// httpapi.Server.NamespaceGrace; nil reads as no grace.
	NamespaceGrace func(ctx context.Context, ns string) (inGrace bool, ends string)

	// NamespaceStorage reports ns's storage pool consumption against its
	// plan's cap, for the storage row on the personal and org settings pages.
	// Wired from httpapi.Server.NamespaceStorage, which measures with
	// the SAME account/storage.Counter the read-only gate consults -- a
	// second estimate would be a number the user could not act on. An error
	// means the measurement could not be completed; callers log it and render
	// no storage row rather than showing a partial total. Optional -- nil
	// renders no storage row either.
	NamespaceStorage func(ctx context.Context, ns string) (views.StorageUsage, error)

	// NamespaceCounts reports ns's repo, private-repo-member, org-seat, and
	// monthly sync-operation counts against its plan's ceilings, for the
	// count rows on the personal and org settings pages. Wired from
	// httpapi.Server.NamespaceCounts, which counts with the SAME expressions
	// the repo, collaborator, and seat gates compare -- a figure the gate did
	// not agree with would send a user to delete the wrong thing.
	//
	// It returns no error: each row carries its own Known and an unreadable
	// count renders as an absent row rather than blanking its siblings.
	// Optional -- nil renders no count rows at all, which is also what the
	// page looked like before count rows existed.
	NamespaceCounts func(ctx context.Context, ns string) views.NamespaceCounts

	// StartPortal opens a Stripe Billing Portal session for ns and returns
	// its URL. Wired from httpapi.Server.StartPortal. Nil when billing is
	// disabled. Called only by the settings billing POST handlers -- never
	// on a GET render.
	StartPortal func(ctx context.Context, ns, returnURL string) (string, error)

	// Invites is the user-to-user invite service backing the
	// /settings/invites page. Optional — nil makes the invites settings
	// routes 404, matching a deployment without the invites table.
	Invites *invites.Service

	// PublicURL is the trusted canonical external base URL supplied by the
	// operator or deployment platform, used to build external links. It must
	// not contain a synthesized localhost fallback. When empty, only localhost
	// and loopback request hosts may be used as a development fallback.
	PublicURL string

	// NoreplyHost is the host of GitStack's noreply commit addresses
	// (config.Config.NoreplyHost), for the Commit identity section's
	// choices. "" reads as "localhost", as NoreplyHost answers for a server
	// with no public host.
	NoreplyHost string

	// InviteEmail delivers invite emails asynchronously; satisfied
	// by *email.Client (which is log-only when GITSTACK_RESEND_API_KEY is
	// unset). Optional — nil disables delivery entirely: invites stay
	// link-copy only and the re-send route 404s.
	InviteEmail InviteSender

	// ContactEmails keeps the address each user's account emails go to,
	// and the links that confirm a new one
	// (docs/design/2026-11-21-transactional-email.md). Optional: nil
	// leaves the Contact email rows off Settings and its routes 404.
	ContactEmails *contactemail.Store

	// Notices queues the security notices a Settings change sends (a
	// sign-in method removed, new recovery codes, a new contact email).
	// Optional: nil sends none.
	Notices *notices.Notifier

	// Mailer sends the contact email confirm link, which is emailed at
	// once rather than queued: it carries the link's token. Satisfied by
	// *email.Client. Optional: nil turns Add email off.
	Mailer Mailer

	// StartCheckout creates/reuses the billing customer for ns and returns
	// the Stripe Checkout URL. Wired from httpapi.Server.StartCheckout, but
	// only when the billing client is enabled (see nodes/httpapi). Nil when
	// billing is disabled: /buy renders its disabled copy and POST
	// /buy/checkout 404s.
	StartCheckout func(ctx context.Context, ns, actorULID, actorEmail, interval string, seats int64) (string, error)

	// AdminStatus / AdminActivity / AdminSignup / AdminBilling feed the
	// /admin overview and its health roll-up (internal/server/adminhealth),
	// which also drives the admin top-bar status dot. Wired from the
	// matching httpapi.Server providers, which read through the same
	// assemblies the JSON admin API serves. Each is optional: a nil provider
	// or a failed read (logged) omits the checks and cards built from it.
	// AdminBilling is wired only when the billing client is enabled (see
	// nodes/httpapi), matching StartCheckout's convention, so a server with
	// no Stripe key shows no billing check or Paying cell at all.
	AdminStatus   func(ctx context.Context) (*adminhealth.Status, error)
	AdminActivity func(ctx context.Context) (adminstate.ActivityReport, error)
	AdminSignup   func(ctx context.Context) adminhealth.Signup
	AdminBilling  func(ctx context.Context) (*adminhealth.Billing, error)

	// AdminUsage is the overview's Usage and Last 24 hours data: the usage
	// ping's Errors and Activity groups, read from the same source the
	// /admin/server payload shows (usageping.Source.Recent), whether or
	// not the ping is on, and never sending one. A group it could not read
	// is nil, with the error returned beside what it did read. Cheap
	// enough per overview load. Optional: nil hides both sections.
	AdminUsage func(ctx context.Context) (*usageping.Recent, error)

	// AdminAudit is the newest limit rows of the audit log, newest first,
	// actors as handles (httpapi.Server.AdminRecentAudit over
	// adminstate.ListAudit, the rows `gsadmin audit` prints), for the
	// overview's Admin actions and the Server page's audit log. The rows
	// include sign-in events (auth.*) as well as admin changes. Cheap
	// enough per page load. Optional: nil hides both.
	AdminAudit func(ctx context.Context, limit int) ([]adminstate.AuditEntry, error)

	// AdminBillingList is the billing page's lists: paying namespaces
	// (tier, status, seats used of seats paid, Stripe dashboard link),
	// the past-due ones with their grace end, and the comped ones
	// (httpapi.Server.AdminBillingList, by the same rule AdminBilling
	// counts with). Cheap enough per page load at today's size. Wired
	// only when the billing client is enabled, like AdminBilling.
	// Optional: nil hides the billing page.
	AdminBillingList func(ctx context.Context) (*adminstate.BillingList, error)

	// Releases is the release check (internal/server/release): the newest
	// verified release and the newest this server supports, for the admin
	// header's upgrade notice. Optional -- nil hides it.
	Releases ReleaseInfo

	// AdminEnvironment names the deployment environment for the admin
	// header chip (RAILWAY_ENVIRONMENT_NAME). Optional -- empty hides it.
	AdminEnvironment string
	// AdminDeployCommit is the deployed commit SHA the platform reports
	// (RAILWAY_GIT_COMMIT_SHA at runtime). The admin header prefers the
	// binary's build ID (buildinfo, stamped by the Dockerfile) or its VCS
	// revision, and falls back to this only for an unstamped container
	// build, which carries no .git. Optional.
	AdminDeployCommit string

	// AdminPostHogProjectURL is the PostHog project's browser base URL
	// (cfg.PostHog.ProjectURL), the Overview's PostHog button beside the
	// last 24 hours' errors. Optional -- empty shows no button.
	AdminPostHogProjectURL string

	// AdminUsers / AdminUserDetail back the /admin/users pages;
	// AdminRepoDetail backs /admin/repos/{ns}/{name}. Wired from the matching
	// httpapi.Server providers over the adminstate core, the same source the
	// JSON admin API and gsadmin read. All optional -- a nil provider
	// renders the pages' "admin data unavailable" empty state, matching a
	// server wired without the admin DB.
	AdminUsers      func(ctx context.Context) ([]adminstate.UserSummary, error)
	AdminUserDetail func(ctx context.Context, handle string) (*adminstate.UserReport, error)
	AdminRepoDetail func(ctx context.Context, ns, name string) (*adminstate.RepoReport, error)

	// AdminSetUserAccess and AdminSignOutUser are the user page's writes:
	// an admin's change to an account's admin flag or disabled state, and
	// signing it out of every session and device (keepSession, when not
	// "", stays signed in). Wired from httpapi.Server's methods of the
	// same names, the JSON admin API's own writes with their guards and
	// audit rows. Optional -- nil leaves the page's actions off.
	AdminSetUserAccess func(ctx context.Context, actorULID, handle string, c users.AccessChange) (*users.User, error)
	AdminSignOutUser   func(ctx context.Context, actorULID, handle, keepSession string) error

	// AdminRepoListings backs the /admin/repos table: every repo with its
	// disk size, open-review counts, and mirror timing. It is expensive (a
	// walk and a review scan per repo), so the server caches it (see
	// adminRepoListingCache). AdminNamespaces adds per-namespace plan tier,
	// repo count, and org flag to both tables. Wired from the matching
	// httpapi.Server providers. Optional -- a nil AdminRepoListings renders
	// the repos page's unavailable state, a nil AdminNamespaces shows every
	// user as Free with no repos and every owner as a user.
	AdminRepoListings func(ctx context.Context) ([]adminstate.RepoListing, error)
	AdminNamespaces   func(ctx context.Context) (map[string]adminstate.NamespaceFacts, error)

	// AdminStorageReport / AdminStorageExplain back the /admin/storage
	// pages: the storage core's status of every repo, and one repo
	// explained (adminstate.ErrRepoNotFound for an unknown one; nil and no
	// error on a server without the storage view). Wired from the matching httpapi.Server
	// providers, the same views `gsadmin storage status` and `explain`
	// read. Optional -- nil renders the pages' unavailable state.
	AdminStorageReport  func(ctx context.Context) (*gitserver.StorageReport, error)
	AdminStorageExplain func(ctx context.Context, ns, name string, verbose bool) (*gitserver.StorageExplain, error)

	// AdminUserInvites reads a user's invite posture for the user detail
	// page, from httpapi.Server.AdminUserInvites (the same assembly the
	// JSON admin API serves). Optional -- nil hides the invites section,
	// matching a deployment without the invites service.
	AdminUserInvites func(ctx context.Context, handle string) (*views.AdminUserInvites, error)

	// Changelog is the release notes the help menu's unread dot, the What's
	// new panel, and the launch card read, newest first. Nil uses the
	// entries embedded in the binary (changelog.All); tests pass their own.
	Changelog []changelog.Entry
	// ChangelogNow is the clock the changelog's dates are judged against
	// (week groups, the launch card's two-week window). Nil uses time.Now.
	ChangelogNow func() time.Time
	// HistoryNow is the clock the History pages render against (the
	// activity bar's day window, relative day labels). Nil uses time.Now.
	HistoryNow func() time.Time
	// Hosted is the hosted service (GITSTACK_HOSTED): only it serves the
	// public site (registerSiteRoutes). A self-host's / goes to sign-in or
	// the dashboard, and its console links to the docs, the changelog and
	// pricing open on views.SiteOrigin (withSiteBase).
	Hosted bool
	// TrialAvailable is the hosted service with plan enforcement on, where
	// the trial of private repos can apply: Admin > Server shows its
	// switch (settings.PrivateTrial).
	TrialAvailable bool

	// WarmSite renders the docs, blog and changelog in the background at
	// startup, so the first visitor to a site page does not wait seconds
	// for the highlighting. Only the hosted service sets it, since a
	// self-host serves none of them. Tests leave it off and render on first
	// use.
	WarmSite bool

	// InstallServerErrorPage, when set, receives the UI's 500 responder at
	// route registration, so the HTTP server's panic recoverer (which sits
	// outside these routes) can answer a browser with the styled 500 page.
	// Wired to httpapi.Server.WithServerErrorPage.
	InstallServerErrorPage func(func(http.ResponseWriter, *http.Request))

	// InstallDashboardRepos, when set, receives at route registration the
	// list of the repos whose stacks a viewer's dashboard shows
	// (Server.dashboardStreamRepos), the repos the viewer's own event
	// stream follows for the dashboard's live rows. Wired to
	// httpapi.Server.WithDashboardRepos.
	InstallDashboardRepos func(func(ctx context.Context, viewer *users.User) []registry.Repo)

	// InstallBrowserErrorPage, when set, receives the UI's HTML error page
	// at route registration, so the HTTP server can answer a browser
	// navigation that met a JSON error envelope (a native form post the
	// CSRF check refused, an OAuth callback's error) with a page instead.
	// Wired to httpapi.Server.WithBrowserErrorPage.
	InstallBrowserErrorPage func(func(w http.ResponseWriter, r *http.Request, status int, code string))
}

// PlanReader is the read slice of the plans store the org settings page and
// /buy need: the tier stored under an account key (a user or org handle), and
// for /buy also who manages it, since a staff-managed (manual) row refuses
// self-serve checkout at any tier. Satisfied by *plans.Store.
type PlanReader interface {
	Tier(ctx context.Context, key string) (plans.Tier, error)
	Info(ctx context.Context, key string) (tier plans.Tier, managedBy string, exists bool, err error)
}

// AutomergeReader is the read surface the review page needs for the automerge
// checkbox: the current per-branch flag value. Satisfied by *automerge.Store.
type AutomergeReader interface {
	Enabled(ctx context.Context, ns, name, branch string) (bool, error)
}

// RevertedReader reads the reviews the auto-revert watcher reverted
// (*autorevert.Store).
type RevertedReader interface {
	RevertedReview(ctx context.Context, ns, name, reviewID string) (autorevert.Reverted, bool, error)
}

// Server holds the loaded vite manifest + the Options. One instance
// per process, built inside RegisterRoutes.
type Server struct {
	opts     Options
	manifest *manifest // populated by loadManifest(); nil in dev mode or when missing
	devProxy *url.URL  // pre-parsed Options.DevDistURL; nil in prod

	loginNextProbe func(*http.Request) int

	// adminHealth holds the admin health roll-up (see loadAdminFacts),
	// which a job refreshes. It backs the /admin overview, the header and
	// every page's admin dot, which read it without loading.
	adminHealth *adminhealth.Cache
	// ghManifests are the Connect GitHub steps under way (admin_server.go).
	ghManifests manifestStates
	// adminRepoListings caches the /admin/repos listing (see
	// adminRepoListingCache); nil when Options.AdminRepoListings is unwired.
	adminRepoListings *adminRepoListingCache
	// navQueue remembers each viewer's evaluated queue briefly, so the top
	// bar's queue badge does not re-walk their repos on every page view.
	navQueue navQueueCache
	// protectionRefresh marks the GitHub branch protection reads running in
	// the background (refreshProtection), one per repo branch.
	protectionRefresh sync.Map //nolint:forbidigo // in-flight dedupe for this process's own goroutines
	// changelogBodyHTML is each changelog entry's body rendered for the
	// /changelog page, by slug, filled once (changelogBodies).
	changelogBodiesOnce sync.Once
	changelogBodyHTML   map[string]string
	// anonSearch bounds the bar search's signed-out traffic (the demo
	// repo's), see anon_search.go.
	anonSearch anonSearchGate
	// ogCards keeps the recently drawn share cards (og_cards.go).
	ogCards *ogcard.Cache
}

func newServer(opts Options) (*Server, error) {
	if opts.Users == nil {
		return nil, fmt.Errorf("ui/server: Options.Users is required")
	}
	if opts.Repos == nil {
		return nil, fmt.Errorf("ui/server: Options.Repos is required")
	}
	if opts.RepoRoot == "" {
		return nil, fmt.Errorf("ui/server: Options.RepoRoot is required")
	}
	if opts.Sessions == nil {
		return nil, fmt.Errorf("ui/server: Options.Sessions is required")
	}
	if opts.Bus == nil {
		return nil, fmt.Errorf("ui/server: Options.Bus is required")
	}
	if opts.Devices == nil {
		return nil, fmt.Errorf("ui/server: Options.Devices is required")
	}
	if opts.Feedback == nil {
		return nil, fmt.Errorf("ui/server: Options.Feedback is required")
	}
	if opts.Changelog == nil {
		opts.Changelog = changelog.All()
	}
	if opts.ChangelogNow == nil {
		opts.ChangelogNow = time.Now
	}
	if opts.HistoryNow == nil {
		opts.HistoryNow = time.Now
	}
	if opts.Git == nil {
		opts.Git = local.New(opts.RepoRoot)
	}
	if opts.History == nil {
		opts.History = local.New(opts.RepoRoot)
	}
	if opts.Diffs == nil {
		opts.Diffs = local.New(opts.RepoRoot)
	}
	if opts.Search == nil {
		opts.Search = local.New(opts.RepoRoot)
	}
	if opts.Reviews == nil {
		opts.Reviews = local.New(opts.RepoRoot)
	}
	if opts.ReviewWrites == nil {
		opts.ReviewWrites = local.New(opts.RepoRoot)
	}
	if opts.Stacks == nil {
		opts.Stacks = local.NewStacks(opts.RepoRoot, local.StacksConfig{}, nil)
	}
	if opts.Settings == nil {
		opts.Settings = local.New(opts.RepoRoot)
	}
	s := &Server{opts: opts, ogCards: ogcard.NewCache(ogCardCacheSize)}
	s.adminHealth = adminhealth.NewCache(s.loadAdminFacts)
	// The first snapshot loads here, outside any request, so an admin's
	// first page has one; later ones refresh as pages read them.
	primeCtx, cancelPrime := context.WithTimeout(context.Background(), adminHealthPrimeTimeout)
	s.adminHealth.Prime(primeCtx)
	cancelPrime()
	if opts.AdminRepoListings != nil {
		s.adminRepoListings = newAdminRepoListingCache(adminRepoListingTTL, opts.AdminRepoListings)
	}
	if opts.DevDistURL != "" {
		u, err := url.Parse(opts.DevDistURL)
		if err != nil {
			return nil, fmt.Errorf("ui/server: invalid Options.DevDistURL %q: %w", opts.DevDistURL, err)
		}
		s.devProxy = u
	} else {
		// Production: read the manifest once at startup. A missing
		// manifest is non-fatal: widgetSrc returns a 404-style path until
		// a page mounts a widget.
		s.manifest = loadManifest()
	}
	s.registerComposedAssets()
	return s, nil
}

// refuseReservedNamespace answers 404 for a /{ns}/... page whose
// namespace is one of the server's own routes (registry.IsReservedNamespace),
// held by a repo or account from before it was reserved. chi reaches such a
// page only when no fixed route claims the path, and the auth and CSRF
// middleware decide by path, so some of them (/og/..., /hooks/<a>/<b>) were
// skipped for it: nothing of the namespace is served on the web until it is
// renamed. It runs after routing, so it reads the matched pattern; /admin
// and /og pages that take a namespace as a parameter are unaffected.
func (s *Server) refuseReservedNamespace(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rc := chi.RouteContext(r.Context()); rc != nil && strings.HasPrefix(rc.RoutePattern(), "/{ns}") &&
			registry.IsReservedNamespace(chi.URLParam(r, "ns")) {
			s.renderNotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// withLaneOwners lets every UI route's views name a lane's owner by handle
// (views.StackLabel).
func (s *Server) withLaneOwners(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		next.ServeHTTP(w, r.WithContext(views.WithLaneOwners(ctx, func(ulid string) string { return s.laneOwnerHandle(ctx, ulid) })))
	})
}

// laneOwnerHandle is a lane owner's handle; "" for an account that is gone.
func (s *Server) laneOwnerHandle(ctx context.Context, ulid string) string {
	if u, ok := s.opts.Users.ByULID(ctx, ulid); ok && u != nil {
		return u.Handle
	}
	return ""
}
