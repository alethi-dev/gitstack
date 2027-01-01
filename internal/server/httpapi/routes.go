package httpapi

import (
	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/marketing"
)

// Route registration, grouped by capability. registerRoutes is the single
// entry point called from New; each register* function below mounts one
// cohesive surface (marketing, GitHub auth, admin, repos/reviews, git
// transport, ...) onto the shared router.
func (s *Server) registerRoutes(r chi.Router) {
	s.registerMarketingRoutes(r)
	s.registerGitHubAuthRoutes(r)

	r.Route("/api/v1", func(r chi.Router) {
		// Advertise the server's version and its floor on gs, and refuse
		// a gs below the floor (requests that send X-GS-Client-Version;
		// others pass). The floor is the loaded config's, which is never
		// below buildinfo.MinClient; a server built without a config (a
		// test) uses the built-in floor.
		minClientVersion := buildinfo.MinClient
		if s.cfg != nil && s.cfg.MinClientVersion != "" {
			minClientVersion = s.cfg.MinClientVersion
		}
		r.Use(s.versionGate(minClientVersion))
		// Backstop request-body size for the JSON API. The largest legitimate
		// body is a submit bundle (~520KB); 4 MiB is comfortable headroom while
		// stopping an accidental multi-GB POST from being buffered. Git
		// smart-HTTP transport and the SSE stream are on other route trees, so
		// large pushes and long-lived event streams are unaffected. A route
		// with a larger cap of its own (POST .../commits) sets it with
		// ownBodyLimit.
		r.Use(limitBody(maxAPIBodyBytes))
		// Per-account rate limit for token-credentialed callers (the
		// half deferred from the sync-op wave). Mounted on the /api/v1 tree
		// only: the git transport lives on its own tree; the SSE events
		// route IS on this tree and is limited for token credentials (one
		// token per stream open; cookie sessions pass through untouched --
		// api_ratelimit.go).
		// The anonymous CLI-auth endpoints below keep their per-IP buckets.
		r.Use(s.apiRateLimit)

		s.registerHealthRoutes(r)
		s.registerAccountRoutes(r)
		s.registerAdminRoutes(r)
		s.registerRepoRoutes(r)
		s.registerCLIAuthRoutes(r)
	})

	s.registerWebhookRoutes(r)
	s.registerGitTransportRoutes(r)
}

// registerMarketingRoutes mounts the public marketing site's static files and
// the mailing-list subscribe endpoint (which lives outside /api/v1 on purpose
// — it is part of the anonymous marketing surface, not the versioned JSON
// API). Only the hosted service serves the site (config.Config.Hosted); a
// self-host keeps the favicon, the site's default share card and
// robots.txt, whose rules keep crawlers out of any server's crawl traps.
// Console pages name their own cards (ui/server/og_cards.go).
func (s *Server) registerMarketingRoutes(r chi.Router) {
	marketingHandler := marketing.Handler()
	r.Get("/favicon.svg", marketingHandler.ServeHTTP)
	r.Get("/og-default.png", marketingHandler.ServeHTTP)
	// The mark the emails show (email.LogoPath), from every server: a
	// self-host's emails link to it on their own public URL.
	r.Get("/assets/brand/gitstack-mark-80.png", marketingHandler.ServeHTTP)
	r.Get("/robots.txt", s.handleRobotsTxt)
	if !s.hosted() {
		return
	}
	// The site's pages (the homepage at /, /marketing and /logos, the docs,
	// the blog, /changelog and the legal pages) are templ pages on the ui
	// route tree (ui/server/site.go registerSiteRoutes); these are the files
	// it serves as-is.
	r.Get("/install.sh", marketingHandler.ServeHTTP)
	r.Get("/og/*", marketingHandler.ServeHTTP)
	r.Get("/assets/*", marketingHandler.ServeHTTP)
	r.Options("/api/subscribe", s.handleMarketingSubscribe)
	r.Post("/api/subscribe", s.handleMarketingSubscribe)
	r.Get("/sitemap.xml", s.handleSitemapXML)
}

// hosted reports whether this is the hosted service (GITSTACK_HOSTED).
func (s *Server) hosted() bool { return s.cfg != nil && s.cfg.Hosted }

// registerGitHubAuthRoutes mounts the browser GitHub OAuth flow (Phase D) and
// the GitHub App install/user-authorization flows. The OAuth start/callback
// pair bypasses the per-route auth gates via isLoginRoute (they ARE the auth
// path); the App flows require a signed-in user.
func (s *Server) registerGitHubAuthRoutes(r chi.Router) {
	// /login + /logout bypass the auth middleware (see isLoginRoute)
	// so they remain reachable for unauthenticated callers; the CSRF
	// middleware exempts them too. The handlers themselves are
	// registered onto the SAME router by ui/server.RegisterRoutes
	// from the httpserver graft node — one process, one router, two
	// route trees (JSON under /api/v1/*, HTML everywhere else).

	// OAuth initiation mints pending state without credentials, so it is
	// rate-limited per client IP. The callback is the endpoint that
	// actually upserts accounts and mints sessions, so it carries its own
	// bucket at the same tier — separate from start's so a normal
	// sign-in (one start followed by one callback) does not spend two
	// tokens from a single budget.
	r.Get("/auth/github/start", s.rateLimitByIP(s.oauthStartLimiter, s.handleGitHubStart))
	r.Get("/auth/github/callback", s.rateLimitByIP(s.oauthCallbackLimiter, s.handleGitHubCallback))
	// Invite redemption landing: anonymous by design (it IS an
	// admission path) and rate-limited per IP because each hit costs a
	// token lookup an unauthenticated caller could otherwise spam. Renders
	// the onboarding page; the claim itself happens in the callback.
	r.Get("/invite/{token}", s.rateLimitByIP(s.oauthStartLimiter, s.handleInviteLanding))
	// Signup (sign-in plan stack 5): the page, and its live handle check,
	// which answers only a visitor who may sign up and is limited at the
	// auth tier inside the handler (it answers "wait", not a 429).
	r.Get("/signup", s.handleSignupPage)
	r.Get("/signup/handle", s.handleSignupHandleCheck)
	// The handle picker after GitHub. The POST creates the account, so it
	// is limited per IP at the auth tier; it is anonymous, so cross-origin
	// protection stands in for the session CSRF token.
	r.Get("/signup/confirm", s.handleSignupConfirmPage)
	r.Post("/signup/confirm", s.rateLimitByIP(s.oauthCallbackLimiter, crossOriginProtected(s.handleSignupConfirm)))
	// Adding that GitHub account to an account the person has instead
	// (signup_link.go): the GET is the sign-in and the page naming both
	// accounts; its POST, with the session's CSRF token as a field, links.
	r.Get("/signup/link", s.handleSignupLink)
	r.Post("/signup/link", s.rateLimitByIP(s.oauthCallbackLimiter, crossOriginProtected(s.handleSignupLinkPost)))
	// Re-authentication (reauth.go): the re-authentication page's forms
	// POST here with the session's CSRF token as a field, and the method
	// sends the browser on or finishes at once.
	r.Post("/auth/reauth", s.rateLimitByIP(s.oauthStartLimiter, crossOriginProtected(s.handleReauth)))
	// Linking GitHub sign-in (github_link.go): Settings, Sign-in methods
	// POSTs here the same way, and the browser leaves for GitHub.
	r.Post("/auth/github/link", s.rateLimitByIP(s.oauthStartLimiter, crossOriginProtected(s.handleGitHubLink)))
	// Passkeys (passkeys.go). Sign-in and signup are anonymous, so they
	// sit behind cross-origin protection and the auth tier, begin on
	// start's bucket and finish on the callback's. Adding a passkey and
	// a re-authentication's begin are a signed-in session's, with its CSRF
	// header.
	r.Post("/auth/passkey/signin/begin", s.rateLimitByIP(s.oauthStartLimiter, crossOriginProtected(s.handlePasskeySignInBegin)))
	r.Post("/auth/passkey/signin/finish", s.rateLimitByIP(s.oauthCallbackLimiter, crossOriginProtected(s.handlePasskeySignInFinish)))
	r.Post("/auth/passkey/signup/begin", s.rateLimitByIP(s.oauthStartLimiter, crossOriginProtected(s.handlePasskeySignupBegin)))
	r.Post("/auth/passkey/signup/finish", s.rateLimitByIP(s.oauthCallbackLimiter, crossOriginProtected(s.handlePasskeySignupFinish)))
	// The setup wizard (setup.go): its page and token form, then the
	// admin account, by the same ceremony,
	// admitted by the setup token on a server with no users. The token
	// form is anonymous like the ceremony, so it is cross-origin protected
	// too.
	r.Get("/setup", s.handleSetupPage)
	r.Post("/setup", s.rateLimitByIP(s.oauthStartLimiter, crossOriginProtected(s.handleSetupToken)))
	r.Post("/auth/passkey/setup/begin", s.rateLimitByIP(s.oauthStartLimiter, crossOriginProtected(s.handleSetupAdminBegin)))
	r.Post("/auth/passkey/setup/finish", s.rateLimitByIP(s.oauthCallbackLimiter, crossOriginProtected(s.handleSetupAdminFinish)))
	r.With(s.requireAuth).Post("/auth/passkey/register/begin", s.rateLimitByIP(s.oauthStartLimiter, s.handlePasskeyRegisterBegin))
	r.With(s.requireAuth).Post("/auth/passkey/register/finish", s.rateLimitByIP(s.oauthCallbackLimiter, s.handlePasskeyRegisterFinish))
	r.With(s.requireAuth).Post("/auth/passkey/reauth/begin", s.rateLimitByIP(s.oauthStartLimiter, s.handlePasskeyReauthBegin))
	// OIDC (oidc_signin.go): sign-in starts anonymously like GitHub's;
	// linking POSTs from Settings like GitHub's link; every round trip
	// comes back to the one callback.
	r.Get("/auth/oidc/start", s.rateLimitByIP(s.oauthStartLimiter, s.handleOIDCStart))
	r.Get("/auth/oidc/callback", s.rateLimitByIP(s.oauthCallbackLimiter, s.handleOIDCCallback))
	r.Post("/auth/oidc/link", s.rateLimitByIP(s.oauthStartLimiter, crossOriginProtected(s.handleOIDCLink)))
	// The recovery link (recovery.go): the link page's Continue spends its
	// token and signs in to a recovery session. Anonymous, so it sits
	// behind cross-origin protection and the auth tier's callback bucket.
	r.Post("/auth/link", s.rateLimitByIP(s.oauthCallbackLimiter, crossOriginProtected(s.handleLoginLinkUse)))
	// A recovery code (recovery_codes.go) opens the same recovery session.
	// Anonymous like the link; its handler limits attempts per IP and per
	// handle, so a refusal reads on the page rather than as a bare 429.
	r.Post("/auth/recovery-code", crossOriginProtected(s.handleRecoveryCodeUse))
	r.With(s.requireAuth).Get("/github/install/start", s.handleGitHubAppInstallStart)
	r.With(s.requireAuth).Get("/github/install/callback", s.handleGitHubAppInstallCallback)
	r.With(s.requireAuth).Get("/github/app/user/start", s.handleGitHubAppUserStart)
	r.With(s.requireAuth).Get("/github/app/user/callback", s.handleGitHubAppUserCallback)
}

// registerHealthRoutes mounts the health and ready probes.
// They are intentionally ungated — health checks run without
// credentials. If a future operator wants them gated, wrap them
// with s.requireAuth here.
func (s *Server) registerHealthRoutes(r chi.Router) {
	r.Get("/health", s.handleHealth)
	r.Post("/health", s.handleHealth)
	r.Get("/ready", s.handleReady)
}

// registerAccountRoutes mounts the caller's own account surface: /me and the
// Phase F devices list/delete endpoints.
func (s *Server) registerAccountRoutes(r chi.Router) {
	r.With(s.requireAuth).Get("/me", s.handleMe)
	r.With(s.requireAuth).Put("/me/post-as-self", s.handleMePostAsSelf)
	r.With(s.requireAuth).Put("/me/issue-email", s.handleMeIssueEmail)
	r.With(s.requireAuth).Put("/me/reviewer-scope", s.handleMeReviewerScope)
	// The contribution chart's inferred time zone (time_zone_handler.go).
	r.With(s.requireAuth).Post("/me/time-zone", s.handleMeTimeZone)
	// The caller's own event stream, on the repos of their dashboard
	// (events_me.go), for its live rows.
	r.With(s.requireAuth).Get("/me/events", s.handleMeEvents)

	// Phase F devices JSON surface. /api/v1/devices is the
	// caller's own device list; /api/v1/devices/{ulid} is the
	// per-device DELETE (owner OR admin).
	r.With(s.requireAuth).Get("/devices", s.handleDevicesList)
	r.With(s.requireAuth).Delete("/devices/{ulid}", s.handleDeviceDelete)

	// Scoped tokens (tokens_api.go). requireAuth refuses a scoped token,
	// so one never makes, lists or revokes tokens; /tokens/self is the
	// one route that answers it.
	r.With(s.requireAuth).Post("/tokens", s.handleTokenCreate)
	r.With(s.requireAuth).Get("/tokens", s.handleTokensList)
	r.With(s.requireAuth).Delete("/tokens/{id}", s.handleTokenDelete)
	r.Get("/tokens/self", s.handleTokenSelf)

	// Comment editors' Preview tab: renders a draft through the posted-comment
	// markdown pipeline. Read-only, but authenticated so it isn't an open
	// rendering service.
	r.With(s.requireAuth).Post("/markdown/preview", s.handleMarkdownPreview)
}

// registerCLIAuthRoutes mounts the Phase F CLI browser handshake. Both routes
// are PUBLIC — no auth gate — because they ARE the auth path, so each carries
// a per-IP rate limit. Claim's budget is wider than begin's:
// `gs login` polls it every 2 seconds until the browser side completes. See
// internal/server/identity/clihandshake/handshake.go.
func (s *Server) registerCLIAuthRoutes(r chi.Router) {
	r.Post("/auth/cli/begin", s.rateLimitByIP(s.cliBeginLimiter, s.handleCLIBegin))
	r.Post("/auth/cli/claim", s.rateLimitByIP(s.cliClaimLimiter, s.handleCLIClaim))
}

// registerAdminRoutes mounts the admin-only surfaces: user administration,
// feedback export/mutation, and the read-only operator state endpoints that
// back gsadmin (plus plan + org-member mutation).
func (s *Server) registerAdminRoutes(r chi.Router) {
	// User admin (admin-only). requireAdmin also denies anonymous,
	// so requireAuth is redundant; left implicit.
	r.With(s.requireAdmin).Post("/users", s.handleUsersCreate)

	// Admin feedback export/mutation (admin-only).
	r.With(s.requireAdmin).Get("/admin/feedback", s.handleAdminFeedbackList)
	r.With(s.requireAdmin).Get("/admin/feedback/{id}", s.handleAdminFeedbackGet)
	r.With(s.requireAdmin).Patch("/admin/feedback/{id}", s.handleAdminFeedbackPatch)
	r.With(s.requireAdmin).Delete("/admin/feedback/{id}", s.handleAdminFeedbackDelete)

	// Admin operator state (admin-only, read-only) — backs gsadmin.
	r.With(s.requireAdmin).Get("/admin/status", s.handleAdminStatus)
	r.With(s.requireAdmin).Get("/admin/repos", s.handleAdminRepos)
	r.With(s.requireAdmin).Get("/admin/repos/{ns}/{name}", s.handleAdminRepoGet)
	r.With(s.requireAdmin).Get("/admin/users", s.handleAdminUsers)
	r.With(s.requireAdmin).Get("/admin/users/{handle}", s.handleAdminUserGet)
	r.With(s.requireAdmin).Patch("/admin/users/{handle}", s.handleAdminUserPatch)
	r.With(s.requireAdmin).Delete("/admin/users/{handle}", s.handleAdminUserDelete)
	r.With(s.requireAdmin).Post("/admin/users/{handle}/logout", s.handleAdminUserLogout)
	r.With(s.requireAdmin).Get("/admin/users/{handle}/invites", s.handleAdminUserInvites)
	r.With(s.requireAdmin).Get("/admin/invites/tree", s.handleAdminInvitesTree)
	r.With(s.requireAdmin).Get("/admin/audit", s.handleAdminAudit)
	// The guarded OIDC issuer rewrite (admin_oidc.go).
	r.With(s.requireAdmin).Post("/admin/oidc/rewrite-issuer", s.handleAdminOIDCRewriteIssuer)
	r.With(s.requireAdmin).Post("/admin/repos/{ns}/{name}/resync", s.handleAdminRepoResync)
	r.With(s.requireAdmin).Get("/admin/repos/{ns}/{name}/github-link", s.handleAdminRepoGetGitHubLink)
	r.With(s.requireAdmin).Put("/admin/repos/{ns}/{name}/github-link", s.handleAdminRepoSetGitHubLink)
	r.With(s.requireAdmin).Get("/admin/review-audit", s.handleAdminReviewAuditAll)
	r.With(s.requireAdmin).Post("/admin/review-summaries/check", s.handleAdminReviewSummaryCheck)
	r.With(s.requireAdmin).Get("/admin/repos/{ns}/{name}/review-audit", s.handleAdminReviewAudit)
	r.With(s.requireAdmin).Post("/admin/repos/{ns}/{name}/prune-invalid-reviews", s.handleAdminPruneInvalidReviews)
	r.With(s.requireAdmin).Post("/admin/repos/{ns}/{name}/skip-push", s.handleAdminSkipPush)
	r.With(s.requireAdmin).Post("/admin/repos/{ns}/{name}/remeasure", s.handleAdminRepoRemeasure)
	// The storage core (admin_storage.go).
	r.With(s.requireAdmin).Get("/admin/rewrites", s.handleAdminRewrites)
	r.With(s.requireAdmin).Post("/admin/rewrites/{action}", s.handleAdminRewriteAction)
	r.With(s.requireAdmin).Get("/admin/storage", s.handleAdminStorageStatus)
	r.With(s.requireAdmin).Post("/admin/storage/check", s.handleAdminStorageCheck)
	r.With(s.requireAdmin).Post("/admin/storage/maintain", s.handleAdminStorageMaintain)
	r.With(s.requireAdmin).Post("/admin/storage/pause-deletes", s.handleAdminStoragePauseDeletes)
	r.With(s.requireAdmin).Post("/admin/storage/resume-deletes", s.handleAdminStorageResumeDeletes)
	r.With(s.requireAdmin).Get("/admin/storage/pending-deletes", s.handleAdminStoragePendingDeletes)
	r.With(s.requireAdmin).Post("/admin/storage/bind", s.handleAdminStorageBind)
	// Read-only debugging views (admin_storage_inspect.go).
	r.With(s.requireAdmin).Get("/admin/storage/explain", s.handleAdminStorageExplain)
	r.With(s.requireAdmin).Get("/admin/storage/doctor", s.handleAdminStorageDoctor)
	r.With(s.requireAdmin).Get("/admin/storage/history", s.handleAdminStorageHistory)
	r.With(s.requireAdmin).Post("/admin/demo/reseed", s.handleAdminDemoReseed)
	r.With(s.requireAdmin).Post("/admin/activity/backfill", s.handleAdminActivityBackfill)
	r.With(s.requireAdmin).Post("/admin/activity/commits", s.handleAdminActivityCommits)
	r.With(s.requireAdmin).Get("/admin/namespaces/{ns}/plan", s.handleAdminGetPlan)
	r.With(s.requireAdmin).Put("/admin/namespaces/{ns}/plan", s.handleAdminSetPlan)
	r.With(s.requireAdmin).Delete("/admin/namespaces/{ns}/plan", s.handleAdminClearPlan)
	r.With(s.requireAdmin).Get("/admin/namespaces/{ns}/billing", s.handleAdminGetBilling)
	r.With(s.requireAdmin).Get("/admin/billing/events", s.handleAdminBillingEvents)
	r.With(s.requireAdmin).Post("/admin/billing/reconcile", s.handleAdminBillingReconcile)
	r.With(s.requireAdmin).Get("/admin/webhooks/stats", s.handleAdminWebhookStats)
	r.With(s.requireAdmin).Get("/admin/orgs/{org}/members", s.handleAdminOrgMembersList)
	r.With(s.requireAdmin).Post("/admin/orgs/{org}/members", s.handleAdminOrgMemberAdd)
	r.With(s.requireAdmin).Put("/admin/orgs/{org}/members/{handle}/role", s.handleAdminOrgMemberSetRole)
	r.With(s.requireAdmin).Delete("/admin/orgs/{org}/members/{handle}", s.handleAdminOrgMemberRemove)
}

// registerRepoRoutes mounts the repos surface: the top-level create/import/
// list endpoints and the per-repo subtree (management, reviews, branches +
// diffs, events, discussion, and issue write-back).
func (s *Server) registerRepoRoutes(r chi.Router) {
	// Repos top-level (no repoCtx). These endpoints require an
	// authenticated caller; the per-repo subtree below is gated by
	// repoCtx + requirePerm instead.
	r.With(s.requireAuth).Post("/repos", s.handleRepoCreate)
	r.With(s.requireAuth).Post("/repos/create/github", s.handleGitHubRepoCreate)
	r.With(s.requireAuth).Post("/repos/import/github", s.handleGitHubRepoImport)
	r.With(s.requireAuth).Get("/repos", s.handleRepoList)

	r.Route("/repos/{ns}/{name}", func(r chi.Router) {
		r.Use(s.repoCtx)
		s.registerRepoManagementRoutes(r)
		s.registerContentReadRoutes(r)
		s.registerReviewRoutes(r)
		s.registerBranchDiffRoutes(r)
		s.registerEventRoutes(r)
		s.registerDiscussionRoutes(r)
		s.registerModerationRoutes(r)
		s.registerCLARoutes(r)
		s.registerVouchRoutes(r)
		s.registerIssueRoutes(r)
		s.registerIntegrationRoutes(r)
		s.registerBuilderRoutes(r)
		s.registerFindingRoutes(r)
		s.registerTagRoutes(r)
		s.registerIntegrationCommentRoutes(r)
		s.registerChecksAPIRoutes(r)
	})
}

// registerRepoManagementRoutes mounts repo administration and content access
// on the per-repo subtree: the repo envelope, tree/blob reads,
// visibility/lifecycle mutations, mirror controls, collaborator grants, and
// reviewer candidates.
func (s *Server) registerRepoManagementRoutes(r chi.Router) {
	// Any reader gets the repo's name, owner, visibility and default
	// branch (gs repo seed, API clients that need the default branch);
	// only a repo admin also gets the management detail (the GitHub App
	// installation + the collaborator access list), which keeps that
	// detail off a public repo's anonymous surface (handleRepoGet).
	r.With(s.requirePerm(authz.PermRead)).Get("/", s.handleRepoGet)
	r.With(s.requirePerm(authz.PermRead)).Get("/tree/{rev}/*", s.handleTreeJSON)
	r.With(s.requirePerm(authz.PermRead)).Get("/blob/{rev}/*", s.handleBlobJSONOrRaw)
	r.With(s.requirePerm(authz.PermAdmin)).Delete("/", s.handleRepoDelete)
	r.With(s.requirePerm(authz.PermAdmin)).Patch("/", s.handleRepoPatch)
	r.With(s.requirePerm(authz.PermAdmin)).Post("/restore/main", s.handleRepoRestoreMain)
	r.With(s.requirePerm(authz.PermAdmin)).Post("/pull", s.handleRepoPull)
	r.With(s.requirePerm(authz.PermWrite)).Post("/prune-merged", s.handleRepoPruneMerged)
	r.With(s.requirePerm(authz.PermWrite)).Post("/mirror/retry", s.handleGitHubMirrorRetry)
	r.With(s.requirePerm(authz.PermWrite)).Get("/mirror/status", s.handleGitHubMirrorStatus)
	// Mirror a repo with no GitHub link to a new GitHub repository
	// (github_mirror_existing.go). Admin: it names where the code goes.
	r.With(s.requirePerm(authz.PermAdmin)).Post("/mirror/github", s.handleGitHubMirrorCreate)
	r.With(s.requirePerm(authz.PermAdmin)).Delete("/mirror/github", s.handleGitHubMirrorRemove)
	r.With(s.requirePerm(authz.PermAdmin)).Get("/mirror/github/removal", s.handleGitHubMirrorRemoval)

	s.registerRewriteRoutes(r)

	// Repo admins can grant explicit collaborator access. This includes
	// site admins, the namespace owner, and owner-collaborators.
	r.With(s.requirePerm(authz.PermAdmin)).Post("/collaborators", s.handleCollabAdd)
	r.With(s.requirePerm(authz.PermAdmin)).Delete("/collaborators/{ulid}", s.handleCollabRemove)
	// Who a reviewer picker offers: the users whose LGTM counts, for
	// anyone who may request a reviewer (POST .../reviewers is PermWrite).
	// Four identity fields each, never the grant roles above.
	r.With(s.requirePerm(authz.PermWrite)).Get("/reviewer-candidates", s.handleReviewerCandidates)
}

// registerContentReadRoutes mounts the repo content reads that let an
// agent or script work without a clone (alongside /tree and /blob): code
// search, history and compares. Each resolves its rev to one commit and
// reads only through the gitserver contract. POST /commits is the edit
// that goes with them.
func (s *Server) registerContentReadRoutes(r chi.Router) {
	r.With(s.requirePerm(authz.PermRead)).Get("/search", s.handleRepoSearch)
	r.With(s.requirePerm(authz.PermRead)).Get("/symbols", s.handleRepoSymbols)
	r.With(s.requirePerm(authz.PermRead)).Get("/references", s.handleRepoReferences)
	r.With(s.requirePerm(authz.PermRead)).Get("/log", s.handleRepoLog)
	r.With(s.requirePerm(authz.PermRead)).Get("/compare/*", s.handleRepoCompare)
	// Their write half: a commit built from file contents, with no clone.
	// A lane contributor commits into their own lane.
	// Its body has a cap of its own, over the /api/v1 tree's backstop.
	r.With(ownBodyLimit(maxCommitRequestBytes), s.requireWriteOrOwnLane(bodyStack("branch", false, maxCommitRequestBytes))).Post("/commits", s.handleRepoCommit)
}

// registerReviewRoutes mounts the reviews family on the per-repo subtree:
// list/create/stack operations plus the per-review lifecycle, diff, reviewer,
// and PR write-back endpoints.
func (s *Server) registerReviewRoutes(r chi.Router) {
	r.With(s.requirePerm(authz.PermRead)).Get("/reviews", s.handleReviewsList)
	r.With(s.requirePerm(authz.PermRead)).Get("/lanes", s.handleLanesList)
	// The stack operations a lane contributor may run on their own lane
	// (requireWriteOrOwnLane); a writer runs them anywhere.
	r.With(s.requireWriteOrOwnLane(bodyStack("branch", false, laneBodyLimit))).Post("/reviews", s.handleReviewsCreate)
	r.With(s.requireWriteOrOwnLane(bodyStack("lower_review_id", true, laneBodyLimit))).Post("/reviews/merge_adjacent", s.handleReviewsMergeAdjacent)
	r.With(s.requireWriteOrOwnLane(bodyStack("branch", false, laneBodyLimit))).Post("/reviews/reorder", s.handleReviewsReorder)
	r.With(s.requirePerm(authz.PermWrite)).Post("/reviews/land_stack", s.handleReviewsLandStack)

	r.Route("/reviews/{review_id}", func(r chi.Router) {
		r.With(s.requirePerm(authz.PermRead)).Get("/", s.handleReviewsGet)
		r.With(s.requirePerm(authz.PermRead)).Get("/diff", s.handleReviewDiff)
		// The review content reads for API clients (docs/api/review-content.md).
		r.With(s.requirePerm(authz.PermRead)).Get("/commits", s.handleReviewCommits)
		r.With(s.requirePerm(authz.PermRead)).Get("/patch", s.handleReviewPatch)
		// The submit bundle is the gs CLI's comment/LGTM/resolve path;
		// bounded like the per-op discussion routes.
		r.With(s.requireAuthPerm(authz.PermRead)).Post("/submit", s.boundedMutation(s.handleReviewsSubmit))
		// The caller's LGTM on every review of the stack they may LGTM.
		r.With(s.requirePerm(authz.PermWrite)).Post("/lgtm_stack", s.boundedMutation(s.handleReviewsLGTMStack))
		r.With(s.requirePerm(authz.PermWrite)).Post("/land", s.handleReviewsLand)
		// On a contributor's lane, a writer's approval of its CI; anyone else
		// gets lane_ci_approval (requireCIApprover).
		r.With(s.requireCIApprover).Post("/ci", s.handleReviewsCI)
		r.With(s.requirePerm(authz.PermWrite)).Post("/checks/run", s.handleReviewsChecksRun)
		r.With(s.requirePerm(authz.PermWrite)).Post("/checks/cancel", s.handleReviewsChecksCancel)
		// A policy.star check's request sent again: one check, or every
		// errored one. Whoever may push to the stack reruns.
		r.With(s.requireWriteOrOwnLane(reviewStack)).Post("/checks/rerun", s.handleReviewsCheckRerun)
		r.With(s.requireWriteOrOwnLane(reviewStack)).Post("/checks/{check}/rerun", s.handleReviewsCheckRerun)
		r.With(s.requirePerm(authz.PermWrite)).Post("/automerge", s.handleReviewsAutomerge)
		r.With(s.requireWriteOrOwnLane(reviewStack)).Post("/abandon", s.handleReviewsAbandon)
		r.With(s.requireWriteOrOwnLane(reviewStack)).Post("/abandon_stack", s.handleReviewsAbandonStack)
		r.With(s.requirePerm(authz.PermRead)).Get("/revert", s.handleReviewsRevertGet)
		r.With(s.requirePerm(authz.PermWrite)).Post("/revert", s.handleReviewsRevert)
		r.With(s.requireWriteOrOwnLane(reviewStack)).Post("/rebase", s.handleReviewsRebase)
		r.With(s.requireWriteOrOwnLane(reviewStack)).Post("/split", s.handleReviewsSplit)
		r.With(s.requireWriteOrOwnLane(reviewStack)).Post("/retitle", s.handleReviewsRetitle)
		// The stack's ready line: whoever may push to the stack moves it.
		r.With(s.requireWriteOrOwnLane(reviewStack)).Post("/ready", s.handleReviewsReady)
		// Reviewers: writers request them; removal is checked per review
		// (handleReviewsRemoveReviewer): repo admins, or the review's
		// author when its policy.star does not return reviewers().
		r.With(s.requirePerm(authz.PermWrite)).Post("/reviewers", s.handleReviewsAddReviewer)
		r.With(s.requirePerm(authz.PermWrite)).Delete("/reviewers/{reviewer_ulid}", s.handleReviewsRemoveReviewer)
		r.With(s.requirePerm(authz.PermWrite)).Delete("/reviewer-overrides", s.handleReviewsResetReviewers)
		r.With(s.requirePerm(authz.PermWrite)).Post("/pr/comment", s.handlePRComment)
		r.With(s.requirePerm(authz.PermWrite)).Post("/pr/reply", s.handlePRReply)
		r.With(s.requirePerm(authz.PermWrite)).Post("/pr/inline-comment", s.handlePRInlineComment)
		r.With(s.requirePerm(authz.PermWrite)).Post("/pr/review", s.handlePRReview)
		r.With(s.requirePerm(authz.PermWrite)).Post("/pr/merge", s.handlePRMerge)
		r.With(s.requirePerm(authz.PermWrite)).Post("/pr/close", s.handlePRClose)
		r.With(s.requirePerm(authz.PermWrite)).Post("/eject", s.handleReviewEject)
	})
}

// registerBranchDiffRoutes mounts branch metadata and diff computation on the
// per-repo subtree: the branch manifest/description, uncovered-commit diff,
// commit diff, and collapsed-context expansion.
func (s *Server) registerBranchDiffRoutes(r chi.Router) {
	r.With(s.requirePerm(authz.PermRead)).Get("/branches/{branch}/manifest", s.handleBranchesManifestGet)
	r.With(s.requireWriteOrOwnLane(urlBranchStack)).Post("/branches/{branch}/description", s.handleBranchesDescriptionSet)
	r.With(s.requirePerm(authz.PermRead)).Get("/branches/{branch}/uncovered/diff", s.handleBranchUncoveredDiff)
	r.With(s.requirePerm(authz.PermRead)).Get("/commit/{sha}/diff", s.handleCommitDiff)
	r.With(s.requirePerm(authz.PermRead)).Get("/commit/{sha}/review", s.handleCommitReview)
	r.With(s.requirePerm(authz.PermRead)).Get("/rewritten-commits", s.handleRewrittenCommits)
	// Collapsed-context expansion for the diff viewer: a line range
	// from a blob at an immutable commit SHA, highlighted like hunks.
	r.With(s.requirePerm(authz.PermRead)).Get("/diff-context", s.handleDiffContext)
}

// registerEventRoutes mounts the per-repo event stream (SSE). Subscribes the
// connected client to bus events for one review or branch on this repo and
// streams them out. Replaces daemon-side polling.
func (s *Server) registerEventRoutes(r chi.Router) {
	r.With(s.requirePerm(authz.PermRead)).Get("/events", s.handleEvents)
}

// registerDiscussionRoutes mounts comment/thread/LGTM mutations on the
// per-repo subtree. Every handler runs under boundedMutation so a
// discussion mutation either completes or fails loudly within the deadline
// instead of hanging silently under load.
func (s *Server) registerDiscussionRoutes(r chi.Router) {
	r.With(s.requireAuthPerm(authz.PermRead)).Post("/comments/{comment_id}/edit", s.boundedMutation(s.handleCommentEdit))
	r.With(s.requireAuthPerm(authz.PermRead)).Post("/comments/{comment_id}/delete", s.boundedMutation(s.handleCommentDelete))
	r.With(s.requireAuthPerm(authz.PermRead)).Post("/threads/{root_id}/reply", s.boundedMutation(s.handleThreadReply))
	r.With(s.requireAuthPerm(authz.PermRead)).Post("/threads/{root_id}/resolve", s.boundedMutation(s.handleThreadResolve))
	r.With(s.requireAuthPerm(authz.PermRead)).Post("/threads/{root_id}/unresolve", s.boundedMutation(s.handleThreadUnresolve))
	// A reader may LGTM (shown, never counted), so they may withdraw it.
	r.With(s.requireAuthPerm(authz.PermRead)).Post("/lgtms/withdraw", s.boundedMutation(s.handleLGTMWithdraw))
	r.With(s.requirePerm(authz.PermWrite)).Post("/lgtms/request_re_review", s.boundedMutation(s.handleRequestReReview))
}

// registerWebhookRoutes mounts the GitHub and Stripe webhook endpoints.
// Neither is authenticated by session — GitHub by HMAC, Stripe by its own
// signature scheme — so both are exempt from session auth (isLoginRoute)
// and CSRF middleware. Mounting under /hooks/ also picks up the deny-all CSP
// automatically via machineRoute (securityheaders.go).
func (s *Server) registerWebhookRoutes(r chi.Router) {
	r.Post("/hooks/github", s.handleGitHubWebhook)
	r.Post("/hooks/stripe", s.handleStripeWebhook)
	// Each CI connector's deliveries, verified by the connector with the
	// integration's own signing secret (ci_connectors.go).
	r.Post("/hooks/{kind}/{integration}", s.handleCIWebhook)
}

// registerGitTransportRoutes mounts git smart HTTP, namespaced.
func (s *Server) registerGitTransportRoutes(r chi.Router) {
	r.Route("/{ns}/{name}.git", func(r chi.Router) {
		// The clone URL itself, pasted into a browser. git never asks for
		// it, so it can go to the repo page, ahead of the git auth below.
		r.Get("/", redirectCloneURLToRepo)
		r.Group(func(r chi.Router) {
			r.Use(s.gitRepoCtx)
			r.With(s.requirePerm(authz.PermRead), s.withGoMirrorFetch).Get("/info/refs", s.handleInfoRefs)
			r.With(s.requirePerm(authz.PermRead)).Post("/git-upload-pack", s.handleRPC("git-upload-pack"))
			// PermLanePush (requirePush): a writer, or a signed-in user pushing
			// into their own lane on a public repo. Pre-receive refuses a
			// non-writer any ref beyond their lane (gitcallbacks.AuthorizePush).
			r.With(s.requirePush).Post("/git-receive-pack", s.withPushEvent(s.handleRPC("git-receive-pack")))
		})
	})
}
