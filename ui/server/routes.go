package server

import (
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/analytics"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/ui/views"
)

// RegisterRoutes mounts all HTML page routes (and the /static/dist/*
// asset handler) onto r. Call this AFTER the JSON routes have been
// registered on the same router. Per spec §Routes the HTML tree
// lives at the root of the host except that / is the marketing page and
// /dashboard is a compatibility route that redirects signed-in users to their
// /<handle> namespace page. Reserved top-level segments
// (/login, /logout, /api, /assets, /static, /health, /admin, /dashboard,
// /logos, /settings, /_, anything starting with "_") are enforced by
// the namespace validator.
//
// Returns an error if Options is misconfigured (nil dependency).
// Errors surface at startup, not on first request.
func RegisterRoutes(r chi.Router, opts Options) error {
	s, err := newServer(opts)
	if err != nil {
		return err
	}
	root := r
	r = r.With(s.refuseReservedNamespace, s.withLaneOwners, s.withSiteBase)
	s.enableLoginNextProbe(r)
	if opts.InstallServerErrorPage != nil {
		opts.InstallServerErrorPage(s.writeServerError)
	}
	if opts.InstallDashboardRepos != nil {
		opts.InstallDashboardRepos(s.dashboardStreamRepos)
	}
	if opts.InstallBrowserErrorPage != nil {
		opts.InstallBrowserErrorPage(s.writeBrowserError)
	}
	if opts.WarmSite {
		go func() {
			loadSiteContent()
			s.changelogBodies()
		}()
	}

	r.Get("/dashboard", s.page(s.handleRepos))
	r.Get("/login", s.page(s.handleLogin))
	r.Get("/login/continue", s.handleLoginContinue)
	// The gs login confirm page (handlers_cli_login.go).
	r.Get(cliLoginPath, s.page(s.handleCLILogin))
	r.Post(cliLoginPath+"/approve", s.handleCLILoginApprove)
	r.Post(cliLoginPath+"/deny", s.handleCLILoginDeny)
	// The re-authentication page (handlers_reauth.go).
	r.Get(reauthPath, s.page(s.handleReauthPage))
	// The recovery link's page and the recovery page (handlers_recovery.go):
	// no analytics on either, so not s.page.
	r.Get(loginLinkPath, s.handleLoginLinkPage)
	r.Get(recoverPath, s.handleRecoverPage)
	r.Post(recoverPath+"/devices", s.handleRecoverDevices)
	// Recovery codes (handlers_recovery_codes.go): the page that takes a
	// code, and the page that makes and shows a set. No analytics on
	// either, so not s.page.
	r.Get(recoveryCodePath, s.handleRecoveryCodePage)
	r.Get(recoveryCodesPath, s.handleRecoveryCodesPage)
	r.Post(recoveryCodesPath, s.handleRecoveryCodesMake)
	r.Post(recoveryCodesPath+"/done", s.handleRecoveryCodesDone)
	r.Post("/logout", s.handleLogout)

	r.Get("/settings", s.page(s.handleSettings))
	r.Get("/settings/github", settingsSectionRedirect("account"))
	r.Get("/settings/devices", settingsSectionRedirect("devices"))
	r.Post("/settings/queue", s.handleSettingsQueue)
	r.Post("/settings/queue/mute", s.handleSettingsQueueMute)
	r.Post("/settings/queue/unmute", s.handleSettingsQueueUnmute)
	r.Post("/settings/profile", s.handleSettingsProfile)
	r.Post("/settings/commit-identity", s.handleSettingsCommitIdentity)
	r.Post(contactPath, s.handleSettingsContactChoose)
	r.Post(contactAddPath, s.handleSettingsContactAdd)
	// The confirm link's page carries its token in the URL: no analytics
	// on it, so not s.page.
	r.Get(contactConfirmPath, s.handleContactConfirmPage)
	r.Post(contactConfirmPath, s.handleContactConfirm)
	r.Post("/settings/devices/revoke-idle", s.handleSettingsDevicesRevokeIdle)
	r.Post("/settings/devices/{id}/revoke", s.handleSettingsDeviceRevoke)
	r.Get("/settings/tokens", settingsSectionRedirect("tokens"))
	r.Post("/settings/tokens", s.handleSettingsTokenCreate)
	r.Post("/settings/tokens/{id}/revoke", s.handleSettingsTokenRevoke)
	r.Post("/settings/sign-in/remove", s.handleSettingsSignInRemove)
	r.Post("/settings/sign-in/rename", s.handleSettingsSignInRename)
	r.Get("/settings/invites", settingsSectionRedirect("invites"))
	r.Post("/settings/invites", s.handleSettingsInviteCreate)
	r.Post("/settings/invites/{id}/revoke", s.handleSettingsInviteRevoke)
	r.Post("/settings/invites/{id}/resend", s.handleSettingsInviteResend)
	r.Get("/settings/billing", settingsSectionRedirect("billing"))
	r.Post("/settings/billing/portal", s.handleSettingsBillingPortal)
	r.Get("/settings/feedback", s.handleSettingsFeedback)

	r.Get("/buy", s.page(s.handleBuy))
	r.Post("/buy/checkout", s.handleBuyCheckout)
	r.Get("/buy/success", s.page(s.handleBuySuccess))

	r.Get("/admin", s.page(s.handleAdminOverview))
	r.Get("/admin/users", s.page(s.handleAdminUsers))
	r.Get("/admin/users/{handle}", s.page(s.handleAdminUserDetail))
	r.Post("/admin/users/{handle}/{action}", s.handleAdminUserAction)
	r.Get("/admin/repos", s.page(s.handleAdminRepos))
	r.Get("/admin/repos/{ns}/{name}", s.page(s.handleAdminRepoDetail))
	r.Get("/admin/billing", s.page(s.handleAdminBilling))
	r.Get("/admin/storage", s.page(s.handleAdminStorage))
	r.Get("/admin/storage/{ns}/{name}", s.page(s.handleAdminStorageRepo))
	r.Get("/admin/client-ip", s.page(s.handleAdminClientIP))
	s.registerAdminServerRoutes(r)
	r.Get("/admin/feedback", s.page(s.handleAdminFeedback))
	r.Post("/admin/feedback/{id}/respond", s.handleAdminFeedbackRespond)
	r.Post("/admin/feedback/{id}/resolve", s.handleAdminFeedbackResolve)
	r.Post("/admin/feedback/{id}/reopen", s.handleAdminFeedbackReopen)
	r.Post("/admin/feedback/{id}/archive", s.handleAdminFeedbackArchive)
	r.Post("/admin/feedback/{id}/restore", s.handleAdminFeedbackRestore)

	r.Get("/_feedback", s.page(s.handleFeedbackPage))
	r.Get("/_feedback/panel", s.handleFeedbackPanel)
	r.Get("/_feedback/board", s.page(s.handleFeedbackBoard))
	r.Get("/_feedback/features", feedbackBoardRedirect(feedback.KindFeature))
	r.Get("/_feedback/bugs", feedbackBoardRedirect(feedback.KindBug))
	r.Get("/_feedback/mine", settingsSectionRedirect("feedback"))
	r.Get("/_feedback/{id}/screenshot", s.handleFeedbackScreenshot)
	r.Post("/_feedback", s.handleFeedbackCreate)
	r.Post("/_feedback/{id}/upvote", s.handleFeedbackUpvote)
	r.Post("/_feedback/{id}/unvote", s.handleFeedbackUnvote)
	r.Post("/_feedback/{id}/delete", s.handleFeedbackDelete)

	// Create a GitStack org namespace linked to a GitHub org the viewer has the
	// App installed on. A static "/-/" top-level path: it never routes through
	// the {ns} validator, so it cannot collide with a user/org namespace.
	r.Get("/-/orgs/new", s.handleOrgCreateForm)
	r.Post("/-/orgs/create", s.handleOrgCreate)
	// Import from GitHub (github_import_page.go): pick repositories from
	// every GitHub account the app can see and import them as a batch.
	r.Get("/-/import/github", s.page(s.handleImportConnect))
	r.Get("/-/import/github/choose", s.page(s.handleImportChoose))
	r.Get("/-/import/github/review", s.page(s.handleImportReview))
	r.Get("/-/import/github/review/landing", s.handleImportReviewLanding)
	r.Post("/-/import/github/batches", s.handleImportStart)
	r.Get("/-/import/github/batches/{batch}", s.page(s.handleImportBatch))
	r.Post("/-/import/github/batches/{batch}/cancel", s.handleImportBatchAction("cancel"))
	r.Post("/-/import/github/batches/{batch}/retry", s.handleImportBatchAction("retry"))
	r.Post("/-/import/github/batches/{batch}/items/{item}/cancel", s.handleImportBatchAction("cancel-item"))
	r.Post("/-/import/github/batches/{batch}/items/{item}/retry", s.handleImportBatchAction("retry-item"))
	// The console top bar's lazily loaded menu bodies (see nav_menus.go).
	// Static "/-/" paths like the org routes above, so they never route
	// through the {ns} validator.
	r.Get("/-/nav/namespaces", s.handleNavNamespaces)
	r.Get("/-/nav/repos", s.handleNavRepos)
	r.Get("/-/nav/queue", s.handleNavQueue)
	r.Get("/-/nav/queue/count", s.handleNavQueueCount)
	r.Get("/-/nav/search", s.anonSearchLimited(s.handleNavSearch))
	r.Get("/-/nav/code", s.anonSearchLimited(s.handleNavCode))
	r.Get("/-/nav/code/preview", s.anonSearchLimited(s.handleNavCodePreview))
	r.Get("/-/nav/whats-new", s.handleNavWhatsNew)
	// The dashboard Reviews view's stack cards, across repos
	// (dashboard_cards.go).
	r.Get("/-/dashboard/stack-cards", s.handleDashboardStackCards)
	r.Get(views.DashboardReviewRowsPath, s.handleDashboardReviewRows)
	r.Get(views.DashboardRepoRowsPath, s.handleDashboardRepoRows)
	// Marks the changelog read for the viewer (changelog.go).
	r.Post("/-/changelog/seen", s.handleChangelogSeen)

	// The public site's templ pages (site.go): static paths, so they beat
	// the /{ns} and /{ns}/{name} patterns below.
	s.registerSiteRoutes(r)

	// Repo, profile and console share cards (og_cards.go). More specific
	// than the committed cards' /og/* file route, so chi prefers them; HEAD
	// too, since some link-preview crawlers probe with it first.
	r.Get("/og/console.png", s.handleConsoleCard)
	r.Head("/og/console.png", s.handleConsoleCard)
	r.Get("/og/repo/{ns}/{file}", s.handleRepoCard)
	r.Head("/og/repo/{ns}/{file}", s.handleRepoCard)
	r.Get("/og/ns/{file}", s.handleNamespaceCard)
	r.Head("/og/ns/{file}", s.handleNamespaceCard)

	r.Get("/{ns}", s.page(s.handleNamespaceHome))
	r.Post("/{ns}/create/github", s.handleNamespaceGitHubCreate)
	// The create card's GitStack-only create (repo_create_handler.go). The
	// "-" segment can never collide with a repo name (see the org settings
	// routes below).
	r.Post("/{ns}/-/create", s.handleNamespaceRepoCreate)
	r.Post("/{ns}/import/github", s.handleNamespaceGitHubImport)
	// The owner's pinned repositories, saved from the dashboard's Customize
	// popover (pins_handler.go).
	r.Post("/{ns}/-/pins", s.handleNamespacePins)
	// Org settings (member management, seats, plan tier) live under the
	// "/-/" separator, GitLab-style: repo names must start alphanumeric
	// (registry.nameRe), so the "-" segment can never collide with a repo
	// and needs no reservation list.
	// Every org member, searchable and paged (org_members_handler.go).
	r.Get("/{ns}/-/members", s.page(s.handleOrgMembers))
	r.Post("/{ns}/-/members/leave", s.handleOrgMembersLeave)
	r.Get("/{ns}/-/settings", s.page(s.handleOrgSettings))
	r.Post("/{ns}/-/settings/members", s.handleOrgMemberAdd)
	r.Post("/{ns}/-/settings/members/{handle}/role", s.handleOrgMemberSetRole)
	r.Post("/{ns}/-/settings/members/{handle}/remove", s.handleOrgMemberRemove)
	r.Post("/{ns}/-/settings/billing/portal", s.handleOrgSettingsBillingPortal)
	// Every repo route, under the archive guard: an archived repo's pages
	// take no write but its settings' (archivedPages).
	r.Group(func(r chi.Router) {
		r.Use(s.archivedPages)
		r.Get("/{ns}/{name}", s.page(s.demoFrameable(s.handleRepoHome)))
		// Repo settings (collaborators, landing policy) for repo admins. The
		// static "settings" segment can never collide with a branch or file
		// page — those live under /branches/, /tree/, and /blob/.
		r.Get("/{ns}/{name}/settings", s.page(s.handleRepoSettings))
		r.Post("/{ns}/{name}/settings/tagline", s.handleRepoTagline)
		r.Post("/{ns}/{name}/settings/icon", s.handleRepoIcon)
		r.Post("/{ns}/{name}/settings/icon/remove", s.handleRepoIconRemove)
		r.Post("/{ns}/{name}/settings/collaborators", s.handleRepoCollabAdd)
		r.Post("/{ns}/{name}/settings/collaborators/{handle}/role", s.handleRepoCollabSetRole)
		r.Post("/{ns}/{name}/settings/collaborators/{handle}/remove", s.handleRepoCollabRemove)
		r.Post("/{ns}/{name}/settings/blocks", s.handleRepoBlock)
		r.Post("/{ns}/{name}/settings/vouch", s.handleRepoVouch)
		r.Post("/{ns}/{name}/settings/vouch/on", s.handleRepoVouchOn)
		r.Post("/{ns}/{name}/settings/github/mirror", s.handleRepoGitHubMirror)
		r.Post("/{ns}/{name}/settings/github/remove", s.handleRepoGitHubRemove)
		r.Get("/{ns}/{name}/settings/rewrites/{id}", s.page(s.handleRepoRewrite))
		r.Get("/{ns}/{name}/settings/rewrites/{id}/status", s.page(s.handleRepoRewriteStatus))
		r.Get("/{ns}/{name}/settings/rewrites/{id}/commits", s.page(s.handleRepoRewriteCommits))
		r.Get("/{ns}/{name}/settings/rewrites/{id}/diff", s.handleRepoRewriteDiff)
		r.Post("/{ns}/{name}/settings/rewrites/{id}/apply", s.handleRepoRewriteApply)
		r.Post("/{ns}/{name}/settings/rewrites/{id}/cancel", s.handleRepoRewriteCancel)
		r.Post("/{ns}/{name}/settings/rewrites/{id}/retry", s.handleRepoRewriteRetry)
		r.Get("/{ns}/{name}/settings/removed-file", s.page(s.handleRepoRemovedFiles))
		r.Post("/{ns}/{name}/settings/removed-file", s.handleRepoRemovedFilesAllow)
		r.Post("/{ns}/{name}/settings/policy/starter", s.handleRepoPolicyStarter)
		r.Post("/{ns}/{name}/settings/builders", s.handleRepoBuilderAdd)
		r.Post("/{ns}/{name}/settings/builders/{builder}/update", s.handleRepoBuilderUpdate)
		r.Post("/{ns}/{name}/settings/builders/{builder}/delete", s.handleRepoBuilderDelete)
		r.Post("/{ns}/{name}/settings/builders/{builder}/test", s.handleRepoBuilderTest)
		r.Post("/{ns}/{name}/settings/builders/{builder}/token", s.handleRepoBuilderToken)
		r.Post("/{ns}/{name}/settings/builders/{builder}/secret", s.handleRepoBuilderSecret)
		r.Post("/{ns}/{name}/settings/blocks/{handle}/unblock", s.handleRepoUnblock)
		r.Post("/{ns}/{name}/settings/tokens/{id}/revoke", s.handleRepoTokenRevoke)
		r.Post("/{ns}/{name}/settings/issues/on", s.handleRepoIssuesOn)
		r.Post("/{ns}/{name}/settings/issues/connect", s.handleRepoIssuesConnect)
		r.Post("/{ns}/{name}/settings/issues/{id}/remove", s.handleRepoIssuesRemove)
		r.Post("/{ns}/{name}/settings/issues/{id}/check", s.handleRepoIssuesCheck)
		r.Post("/{ns}/{name}/settings/issues/{id}", s.handleRepoIssuesConfigure)
		r.Post("/{ns}/{name}/settings/issues/{id}/off", s.handleRepoIssuesOff)
		r.Post("/{ns}/{name}/settings/issues/{id}/labels", s.handleRepoIssuesLabelColor)
		// The repo's icon (repo_settings_profile.go). Static "icon" segment,
		// same collision-free reasoning as "settings" above.
		r.Get("/{ns}/{name}/icon", s.handleRepoIconImage)
		// Manual inbound GitHub sync (the repo home "Sync GitHub" button). Static
		// "github" segment, same collision-free reasoning as "settings" above.
		r.Post("/{ns}/{name}/github/sync", s.handleRepoGitHubSync)
		// Every stack in the repo, searchable and paged (stacks_handler.go).
		r.Get("/{ns}/{name}/stacks", s.page(s.handleRepoStacks))
		r.Get("/{ns}/{name}/issues", s.page(s.handleIssuesList))
		r.Get("/{ns}/{name}/issues/new", s.page(s.handleIssueNew))
		r.Get("/{ns}/{name}/issues/similar", s.handleIssuesSimilar)
		r.Get("/{ns}/{name}/issues/suggest", s.handleIssuesSuggest)
		r.Get("/{ns}/{name}/issues/{ref}", s.page(s.handleIssueDetail))
		r.Get("/{ns}/{name}/branches/{branch}/uncovered", s.page(s.handleUncoveredDiffView))
		r.Post("/{ns}/{name}/branches/{branch}/uncovered/reviews", s.handleUncoveredReviewCreate)
		r.Post("/{ns}/{name}/branches/{branch}/description", s.handleBranchDescriptionUpdate)
		r.Post("/{ns}/{name}/reviews/from-branches", s.handleBranchDeltaReviewCreate)
		r.Get("/{ns}/{name}/reviews/from-branches/preview", s.handleBranchDeltaPreview)
		r.Get("/{ns}/{name}/branches/{branch}", s.page(s.frameAncestorsSelf(s.handleStackOverview)))
		// History: landed reviews and commits of a branch. The old merged-reviews
		// list redirects to the Reviews tab. Static "merged" beats the {reviewId}
		// param (chi matches static segments first regardless of order).
		r.Get("/{ns}/{name}/history", s.page(s.handleHistoryReviews))
		r.Get("/{ns}/{name}/reviews/merged", redirectToHistory(views.HistoryTabReviews))
		r.Get("/{ns}/{name}/history/commits", s.page(s.handleHistoryCommits))
		r.Get("/{ns}/{name}/history/approvers", s.handleHistoryApprovers)
		r.Get("/{ns}/{name}/history/paths", s.handleHistoryPaths)
		r.Get("/{ns}/{name}/commits", redirectToHistory(views.HistoryTabCommits))
		r.Get("/{ns}/{name}/commit/{sha}", s.page(s.handleCommitDetail))
		// The bare review URL shows the latest patchset; the {patchset} form pins one.
		r.Get("/{ns}/{name}/reviews/{reviewId}", s.page(s.frameAncestorsSelf(s.handleReviewLatest)))
		// Static "pr-comments" is registered before the {patchset} param so the
		// precedence is self-evident (chi matches static segments first regardless).
		r.Get("/{ns}/{name}/reviews/{reviewId}/pr-comments", s.handleReviewPRComments)
		r.Post("/{ns}/{name}/reviews/{reviewId}/cla", s.handleReviewCLAAgree)
		r.Post("/{ns}/{name}/reviews/{reviewId}/vouch", s.handleReviewVouch)
		r.Get("/{ns}/{name}/reviews/{reviewId}/{patchset}", s.page(s.frameAncestorsSelf(s.handleReviewView)))
		// The review page rail's refresh fragment (handleReviewRail).
		r.Get("/{ns}/{name}/reviews/{reviewId}/{patchset}/rail", s.handleReviewRail)
		// A tree root's URL ends in a slash, /tree/{rev}/; without it, it is
		// redirected there (trailing_slash.go).
		r.Get("/{ns}/{name}/tree/{rev}", s.handleTreeRootRedirect)
		r.Get("/{ns}/{name}/tree/{rev}/*", s.page(s.demoFrameable(s.handleTreePage)))
		r.Get("/{ns}/{name}/blob/{rev}/*", s.page(s.demoFrameable(s.handleBlobPage)))
		// Code search JSON for the code browser and the navbar search (see
		// handlers_codesearch.go). The "-" segment cannot collide with a
		// repo page: those live under static segments like /tree/ and /blob/.
		r.Get("/{ns}/{name}/-/references", s.handleReferences)
		r.Get("/{ns}/{name}/-/line-map", s.handleLineMap)
		r.Get("/{ns}/{name}/-/code-search", s.handleCodeSearch)
		// The repo home's lazy fragments: the branch switcher's full list and
		// the Open stacks cards (see repo_home_lazy.go).
		r.Get("/{ns}/{name}/-/repo-branch-menu", s.handleRepoBranchMenu)
		r.Get("/{ns}/{name}/-/stack-cards", s.handleRepoStackCards)
		// The blob page's "last changed" tooltip, loaded on first hover.
		r.Get("/{ns}/{name}/-/last-change", s.handleLastChange)
		// The code browser's branch switcher list, loaded when it first opens.
		r.Get("/{ns}/{name}/-/branch-menu", s.handleCodeBrowseBranchMenu)
	})

	for _, name := range []string{
		"app.css", "review.css", "shell.js", "github-cards.js",
		"settings.js", "codebrowse.js", "admin-nav.js",
		"admin-lists.js", "admin-server.js", "history.js", "stacks.js", "debug-info.js",
		"server-error.js", "vendor/htmx.min.js", "theme.js", "site.js",
		"changelog.js", "home.js", "home-factory.js", "site.css", "site-docs.js",
		"dashboard-cards.js", "dashboard-fit.js", "dashboard-live.js",
		"import-github.js", "rewrite.js", "pinned.js", "login.js", "subscribe.js", "passkeys.js", "login-link.js",
		"recovery-codes.js", "issues.js", "review-reviewers.js",
	} {
		r.Get("/static/"+name, s.staticAsset(name))
		r.Head("/static/"+name, s.staticAsset(name))
	}
	r.Mount("/static/dist/", s.assetsHandler())
	fonts := func(w http.ResponseWriter, r *http.Request) {
		s.staticAsset("fonts/"+chi.URLParam(r, "file"))(w, r)
	}
	r.Get("/static/fonts/{file}", fonts)
	r.Head("/static/fonts/{file}", fonts)

	if opts.Analytics.Enabled() {
		proxy, err := analytics.IngestProxy(
			opts.Analytics.Host(), analytics.AssetsHostFor(opts.Analytics.Host()),
			opts.Analytics.Key())
		if err != nil {
			return fmt.Errorf("analytics ingest proxy: %w", err)
		}
		r.Handle("/_ingest/*", http.StripPrefix("/_ingest", proxy))
	}

	// Fallback for paths no route claims: the styled 404 page for browsers,
	// plain text for everything else (handleNotFound content-negotiates).
	// chi propagates this into subrouters mounted before this call — the
	// /api/v1 and git transport trees included — which is exactly why the
	// negotiation lives in the handler rather than here. A GET for a path
	// that only misses by a trailing slash is redirected to the path
	// without it first (trailing_slash.go); root holds every route, the
	// JSON ones included.
	r.NotFound(trailingSlashRedirect(root, s.page(s.handleNotFound)))

	return nil
}
