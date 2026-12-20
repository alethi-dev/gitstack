package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/redact"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
	"github.com/alethi-dev/gitstack/ui/prefetch"
	"github.com/alethi-dev/gitstack/ui/views"
)

// handleRepoHome serves GET /:ns/:name — the repo home page. Authentication
// and read-permission are enforced by resolveReadableRepo (same as the
// tree/blob pages); missing private paths keep the same anonymous redirect
// behavior as the rest of the repo-scoped UI.
func (s *Server) handleRepoHome(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	rec, _ := s.opts.Repos.Get(r.Context(), ns, name)
	user, csrf, ok := s.gateRepoRead(w, r, rec)
	if !ok {
		return
	}
	if err := gsrepo.Validate(ns, name); err != nil {
		s.renderNotFound(w, r)
		return
	}
	// Each step of the page gets a repohome.<step> span, so a slow load's
	// trace shows which one it waited on, with the git and SQLite spans of
	// that step under it.
	ctx := r.Context()
	reqSpan := trace.SpanFromContext(ctx)
	pctx, endSpan := tracing.Start(ctx, "repohome.open_reviews")
	agg, err := LoadOpenReviewsByBranch(pctx, s.reviews(), rec.RepoID())
	endSpan()
	if err != nil {
		s.serverError(w, r, "load open reviews failed", err)
		return
	}
	reqSpan.SetAttributes(attribute.Int("repohome.open_reviews", totalOpenReviews(agg)))
	requestedBranch := strings.TrimSpace(r.URL.Query().Get("branch"))
	data, head, err := loadRepoHomeData(ctx, s.opts.Git, rec.RepoID(), string(rec.Visibility), csrf, requestedBranch, r.URL.Query().Get("doc"), rec.BaseBranch(), agg,
		s.loadRepoHomeReviews(ctx, rec, agg))
	data.Archived = rec.Archived()
	if err != nil {
		if errors.Is(err, errUnknownRepoBranch) {
			// The ?branch= in the URL no longer exists (e.g. it was deleted on
			// another client). Redirect to the repo's default-branch view rather
			// than 404 so a stale branch link lands on main instead of an error.
			http.Redirect(w, r, "/"+ns+"/"+name, http.StatusSeeOther)
			return
		}
		s.serverError(w, r, "load repo home failed", err)
		return
	}
	reqSpan.SetAttributes(attribute.Int("repohome.branches", len(data.Branches)))
	data.CanCreateReview = authz.CanWrite(user, rec)
	data.Contribute = !data.CanCreateReview && rec.Visibility == registry.VisibilityPublic
	if data.CanCreateReview && rec.Visibility == registry.VisibilityPublic {
		data.Lanes = s.repoHomeLanes(ctx, rec, agg)
	}
	perms := repoPerms(user, rec)
	data.CanDelete = perms.Delete
	data.CanManageAccess = perms.ManageAccess
	data.DemoMode = demoseed.IsDemo(ns, name)
	_, endSpan = tracing.Start(ctx, "repohome.mirror")
	// An archived repo pushes nothing to GitHub (githubapp's mirror skips
	// it), so a failure recorded before the archive would never clear, and
	// there is nothing to fix until it is unarchived.
	if data.CanCreateReview && !rec.Archived() {
		refs, lerr := s.opts.Repos.ListGitHubMirrorRefStatus(ctx, ns, name)
		if lerr != nil {
			// The banner quietly disappearing on a status-read failure would
			// mask the failure again — make the read failure observable.
			log.WarnContext(r.Context(), "mirror ref status read failed", "repo", ns+"/"+name, "err", lerr)
		}
		data.MirrorAlert = mirrorAlert(rec.GitHubLink, rec.BaseBranch(), refs)
		if data.MirrorAlert == nil {
			// Nothing has failed yet; warn when GitHub's rules will refuse
			// the next land's push.
			data.MirrorAlert = s.protectionAlert(rec)
		}
		if data.MirrorAlert != nil && data.MirrorAlert.Protected && data.CanManageAccess {
			data.MirrorAlert.FixURL = "/" + ns + "/" + name + "/settings#github"
		}
	}
	endSpan()
	data.IconURL = views.RepoIconURL(rec.Namespace, rec.Name, rec.IconVersion)
	data.Tagline = rec.Tagline
	data.GitHubURL = githubRepoWebURL(rec.GitHubLink)
	data.GitHubStars = githubRepoStars(rec.GitHubLink)
	data.CanSyncGitHub = data.CanCreateReview && s.opts.GitHubSyncNow != nil && rec.GitHubLink.Configured()
	if data.CanSyncGitHub {
		// Set only from the manual-sync redirect, and only to the two known
		// outcomes so an arbitrary query value can't inject notice states.
		switch r.URL.Query().Get("github_sync") {
		case "ok":
			data.GitHubSyncNotice = "ok"
		case "failed":
			data.GitHubSyncNotice = "failed"
		}
	}
	pctx, endSpan = tracing.Start(ctx, "repohome.issues")
	if s.opts.IssueTrackers != nil {
		s.repoHomeIssues(pctx, *rec, issueViewerOf(user, rec), &data)
	}
	endSpan()
	pctx, endSpan = tracing.Start(ctx, "repohome.checks")
	s.applyRepoHomeStackChecks(pctx, rec, ns, name, data.BranchGroups)
	data.BranchChecks = s.repoHomeBranchChecks(pctx, rec, data.PrimaryCommit.SHA, r.URL.Query().Get(branchChecksOpen) == "open")
	data.PolicyBroken = s.repoHomePolicyBroken(pctx, rec)
	// The ref bar shows the base branch at the commit whose push(p) failed:
	// nothing ran on it, so it reads "Policy broken" instead of red or green.
	if b := data.PolicyBroken; b != nil && data.PrimaryBranch == data.DefaultBase && b.SHA == data.PrimaryCommit.SHA {
		data.BranchChecks.PolicyBroken = b
		data.BranchChecks.Open = r.URL.Query().Get(branchChecksOpen) == "open"
	}
	endSpan()
	data.HistoryURL = historyURL(ns, name, views.HistoryTabReviews, nil)
	pctx, endSpan = tracing.Start(ctx, "repohome.landed")
	now := time.Now()
	landed, err := repoLanded(pctx, s.reviews(), rec.RepoID(), head, now)
	endSpan()
	// The landed reviews read: the card's and today's, not the history.
	reqSpan.SetAttributes(attribute.Int("repohome.landed_reviews", len(landed)))
	if err == nil {
		data.RecentlyLanded, data.LandedToday = repoRecentlyLanded(ctx, ns, name, landed, newHistoryPeople(s.opts.Users), now)
	} else {
		log.WarnContext(r.Context(), "recently landed read failed", "repo", ns+"/"+name, "err", err)
	}
	scheme := "http"
	if isSecureRequest(r) {
		scheme = "https"
	}
	data.CloneURL = scheme + "://" + r.Host + "/" + ns + "/" + name + ".git"
	// The read-only banner's export command reuses CloneURL verbatim (rather
	// than re-deriving scheme+host) so it never disagrees with the clone
	// menu's own https command shown elsewhere on this same page.
	pctx, endSpan = tracing.Start(ctx, "repohome.billing")
	data.ReadOnlyBanner, data.GraceBanner = s.billingBanners(pctx, user, ns, "git clone --mirror "+data.CloneURL, nil)
	if data.ReadOnlyBanner == nil {
		data.TrialBanner = s.trialBanner(pctx, user, rec)
	}
	if data.ReadOnlyBanner == nil && data.TrialBanner == nil {
		data.TrialWarning = s.trialWarning(pctx, user, rec)
	}
	endSpan()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// The Open stacks panel is live state that actions elsewhere change: after
	// creating a review from an uncovered-commits row and pressing Back, the
	// browser would otherwise re-render its cached copy, still offering the
	// commits. no-store makes history navigation refetch. A prefetch keeps
	// the short lifetime ui/prefetch gives it: only the click's htmx request
	// can reuse that copy, never a history navigation.
	if !prefetch.Requested(r) {
		w.Header().Set("Cache-Control", "no-store")
	}
	pctx, endSpan = tracing.Start(ctx, "repohome.render")
	defer endSpan()
	if rec.Tagline != "" {
		pctx = views.WithPageDescription(pctx, rec.Tagline)
	} else {
		pctx = views.WithPageDescription(pctx, repoHomeDescription(ns, name, data.OpenReviewCount, data.DefaultBase))
	}
	_ = views.RepoHome(data).Render(pctx, w)
}

// applyRepoHomeStackChecks colors each stack's top review with its CI state
// (applyStackTopChecks), from every integration's reports. Best-effort: a read failure leaves the
// stacks uncolored.
func (s *Server) applyRepoHomeStackChecks(ctx context.Context, rec *registry.Repo, ns, name string, groups []views.RepoHomeBranchGroup) {
	if s.opts.Checks == nil {
		return
	}
	if tips := stackTopTips(groups); len(tips) > 0 {
		if byCommit, err := s.opts.Checks.ChecksForCommits(ctx, ns, name, tips); err == nil {
			applyStackTopChecks(groups, byCommit)
		}
	}
}

// stackTopTips lists the tip of every stack's top review: the only commits
// whose CI the Open stacks card shows (see applyStackTopChecks).
func stackTopTips(groups []views.RepoHomeBranchGroup) []string {
	var tips []string
	for _, g := range groups {
		if n := len(g.Reviews); n > 0 && g.Reviews[n-1].TipSHA != "" {
			tips = append(tips, g.Reviews[n-1].TipSHA)
		}
	}
	return tips
}

// applyStackTopChecks sets each stack's top review CheckState from byCommit
// and leaves every lower review without one. CI runs on whatever was the top
// of the stack when it was pushed, so a lower review's own tip carries stale
// results from when it was the top, and landing checks only the batch
// boundary. Coloring lower reviews from those runs painted whole stacks red
// for one failing top review.
func applyStackTopChecks(groups []views.RepoHomeBranchGroup, byCommit map[string][]checks.Check) {
	for gi := range groups {
		reviews := groups[gi].Reviews
		for ri := range reviews {
			reviews[ri].CheckState = ""
		}
		if n := len(reviews); n > 0 {
			if cs, ok := byCommit[reviews[n-1].TipSHA]; ok {
				reviews[n-1].CheckState = string(checks.RollUp(cs))
			}
		}
	}
}

// mirrorAlert builds the repo-home banner from the per-ref mirror statuses:
// it fires when ANY branch's last mirror push failed and clears only when
// that ref succeeds — the repo-level last_mirror_* slot is last-write-wins
// across refs, so a success on an unrelated branch used to hide a wedged main.
// When several refs fail, the default branch's failure is shown.
// Returns nil when mirroring is off or every ref is healthy. The stored error
// is always run through redact so a token that predates the log-scrubbing fix
// can never surface on the page.
func mirrorAlert(link registry.GitHubLink, baseBranch string, refs []registry.MirrorRefStatus) *views.RepoMirrorAlert {
	if !link.Configured() || !link.MirrorEnabled {
		return nil
	}
	var failing []registry.MirrorRefStatus
	for _, st := range refs {
		// A pull request's branch is never mirrored, so a failure left
		// from before that rule would never clear.
		if strings.TrimSpace(st.Error) != "" && !githubapp.IsPRRef(st.Ref) {
			failing = append(failing, st)
		}
	}
	if len(failing) == 0 {
		return nil
	}
	pick := failing[0]
	for _, st := range failing {
		if st.Ref == "refs/heads/"+baseBranch {
			pick = st
			break
		}
	}
	when := pick.At
	if ts, err := time.Parse(time.RFC3339, pick.At); err == nil {
		when = relativeTimeShort(ts)
	}
	label := strings.TrimPrefix(pick.Ref, "refs/heads/")
	detail := mirrorAlertDetail(redact.URLCreds(pick.Error), label)
	if githubapp.IsTagRef(pick.Ref) && githubapp.IsTagConflict(pick.Error) {
		tag := strings.TrimPrefix(pick.Ref, "refs/tags/")
		label, detail = "tag "+tag, githubapp.TagConflictHint(tag)
	}
	protected := githubapp.IsProtectedBranchRejection(pick.Error)
	if len(failing) > 1 {
		detail += fmt.Sprintf(" (%d branches failing; see `gs repo mirror-status`)", len(failing))
	}
	return &views.RepoMirrorAlert{
		Headline:  "GitHub mirror is failing (" + label + ")",
		Detail:    detail,
		When:      when,
		Protected: protected,
	}
}

// protectionAlert warns, before any push has failed, that GitHub's rules on
// the base branch will refuse GitStack's pushes. The page never waits on
// GitHub: it shows the provider's cached reading and, when that is missing
// or older than githubapp.ProtectionTTL, refreshes it in the background for
// the next view.
func (s *Server) protectionAlert(rec *registry.Repo) *views.RepoMirrorAlert {
	p, link := s.opts.GitHubAppProvider, rec.GitHubLink
	if p == nil || !link.Configured() || !link.MirrorEnabled {
		return nil
	}
	branch := rec.BaseBranch()
	bp, ok := p.PeekBranchProtection(link, branch)
	if !ok || time.Since(bp.CheckedAt) > githubapp.ProtectionTTL {
		s.refreshProtection(link, branch)
	}
	reasons := bp.BlockingReasons()
	if !ok || reasons == "" {
		return nil
	}
	return &views.RepoMirrorAlert{
		Headline:  "GitHub will refuse GitStack's pushes to " + branch,
		Detail:    strings.ToUpper(reasons[:1]) + reasons[1:] + ". " + githubapp.ProtectionFix,
		Protected: true,
	}
}

// protectionRefreshTimeout bounds one background branch protection read.
const protectionRefreshTimeout = 10 * time.Second

// refreshProtection reads branch's GitHub rules in the background, at most
// one read per repo branch at a time.
func (s *Server) refreshProtection(link registry.GitHubLink, branch string) {
	key := link.Owner + "/" + link.Repo + "\x00" + branch
	if _, busy := s.protectionRefresh.LoadOrStore(key, true); busy {
		return
	}
	go func() {
		defer s.protectionRefresh.Delete(key)
		ctx, cancel := context.WithTimeout(context.Background(), protectionRefreshTimeout)
		defer cancel()
		if _, err := s.opts.GitHubAppProvider.BranchProtection(ctx, link, branch); err != nil {
			log.WarnContext(ctx, "github branch protection refresh", "repo", link.Owner+"/"+link.Repo, "err", err)
		}
	}()
}

// recheckProtectionTimeout bounds the GitHub read a manual sync waits for
// before redirecting; past it the repo home falls back to its background
// refresh.
const recheckProtectionTimeout = 4 * time.Second

// recheckProtection re-reads the base branch's GitHub rules now, skipping the
// cache, so the page a manual sync redirects to shows the current protection
// banner rather than one up to githubapp.ProtectionTTL old.
func (s *Server) recheckProtection(ctx context.Context, rec *registry.Repo) {
	p, link := s.opts.GitHubAppProvider, rec.GitHubLink
	if p == nil || !link.Configured() || !link.MirrorEnabled {
		return
	}
	p.ForgetBranchProtection(link.InstallationID, link.Owner, link.Repo)
	ctx, cancel := context.WithTimeout(ctx, recheckProtectionTimeout)
	defer cancel()
	if _, err := p.BranchProtection(ctx, link, rec.BaseBranch()); err != nil {
		log.WarnContext(ctx, "github branch protection recheck", "repo", link.Owner+"/"+link.Repo, "err", err)
	}
}

// mirrorAlertDetail turns a raw git push error on branch into a one-line,
// actionable explanation for the failure modes we've seen, falling back to a
// truncated form of the (already-redacted) error. A protected-branch
// rejection comes first: GitHub's text for it can mention permissions.
func mirrorAlertDetail(errText, branch string) string {
	low := strings.ToLower(errText)
	switch {
	case githubapp.IsProtectedBranchRejection(errText):
		return githubapp.ProtectedBranchHint(branch)
	case strings.Contains(low, "workflow") && strings.Contains(low, "permission"):
		return "The GitHub App is missing the Workflows permission. Grant it in the App's settings and accept the update; the mirror then retries automatically."
	case strings.Contains(low, "stale info"):
		return "GitHub's " + branch + " was changed outside GitStack, so GitStack stopped pushing to it. Compare with `gs repo mirror-status`, then pick a side: keep GitHub's version with `gs repo pull-github --force " + branch + "`, or GitStack's with `gs repo resync-github --force " + branch + "`."
	case strings.Contains(low, "permission") || strings.Contains(low, "forbidden"):
		return "The GitHub App lacks a permission needed to push. Review the App's repository permissions."
	default:
		one := strings.TrimSpace(strings.ReplaceAll(errText, "\n", " "))
		if len(one) > 200 {
			one = one[:200] + "…"
		}
		return "Last mirror push failed: " + one
	}
}

// relativeTimeShort renders a compact "time ago" label (e.g. "5m", "3h", "2d")
// for the Recently landed card and commit pages, falling back to an absolute
// date past 30 days.
func relativeTimeShort(t time.Time) string {
	return relativeTimeShortAt(t, time.Now())
}

// relativeTimeShortAt is relativeTimeShort measured from now.
func relativeTimeShortAt(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d.Hours())) + "h"
	case d < 30*24*time.Hour:
		return strconv.Itoa(int(d.Hours()/24)) + "d"
	default:
		return t.Format("Jan 2")
	}
}

// repoHomeIssues fills the repo home's issues card from every tracker
// the viewer sees: the open count and the newest five open issues.
func (s *Server) repoHomeIssues(ctx context.Context, rec registry.Repo, v issueViewer, data *views.RepoHomeData) {
	srcs, err := visibleIssueSources(ctx, s.issuePageDeps(), rec, v)
	if err != nil || len(srcs) == 0 {
		return
	}
	page, err := issues.ListSources(ctx, srcs, issues.ListQuery{State: connect.StateOpen})
	if err != nil {
		return
	}
	data.HasIssues = true
	data.OpenIssueCount = page.Counts.Open
	for i, it := range page.Items {
		if i == 5 {
			break
		}
		ref := it.Source.Ref(it.Issue.Key)
		data.RecentIssues = append(data.RecentIssues, views.RepoHomeIssue{
			Ref: ref, Title: it.Issue.Title, State: string(it.Issue.State), URL: issues.IssuePath(rec, ref),
		})
	}
}
