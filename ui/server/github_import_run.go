package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/importbatch"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The Review and Import steps of the Import from GitHub page: Review
// preflights the selection, its form starts a batch, and the batch page
// follows the batch from the database, so it survives a reload or a
// restart.

const importBatchesPath = importPath + "/batches"

// Why a selected repository is left out of the import.
const (
	importOverRepos   = "over_repos"
	importOverPool    = "over_pool"
	importUnavailable = "unavailable"
)

// importLandingTimeout bounds the branch-rule reads Review waits for; a
// slow GitHub costs the Landing column, never the page.
const importLandingTimeout = 8 * time.Second

// importLandingParallel is how many branch-rule reads run at once.
const importLandingParallel = 4

// importPlanItem is one selected repository and whether it imports.
type importPlanItem struct {
	repo GitHubImportRepo
	// left is why it is left out: a GitHubImportRepoBlock, importOverRepos
	// or importOverPool; "" when it imports.
	left string
}

// importPlanGroup is one destination's share of the selection.
type importPlanGroup struct {
	account GitHubImportAccount
	items   []importPlanItem
	okCount int
	okBytes int64
}

// importPlan is the selection checked against the listing: per
// destination, in the listing's order, what imports and what is left out.
type importPlan struct {
	groups []importPlanGroup
	// missing are selected repositories no ready account offers any more.
	missing []string
}

// planImport checks selected against each ready account the way the
// import will: blocked repositories stay out, then each destination takes
// repositories in order while its plan has room for another repository and
// for its reported size in the storage pool.
func planImport(l GitHubImportListing, selected map[string]bool) importPlan {
	var p importPlan
	found := map[string]bool{}
	for _, a := range l.Accounts {
		if a.State != ImportAccountReady {
			continue
		}
		g := importPlanGroup{account: a}
		for _, r := range a.Repos {
			key := strings.ToLower(r.FullName())
			if !selected[key] {
				continue
			}
			found[key] = true
			it := importPlanItem{repo: r, left: string(r.Blocked)}
			if it.left == "" {
				switch {
				case a.Plan.MaxRepos > 0 && a.Plan.Repos+g.okCount >= a.Plan.MaxRepos:
					it.left = importOverRepos
				case a.Plan.PoolBytes > 0 && a.Plan.UsedBytes+g.okBytes+r.SizeBytes > a.Plan.PoolBytes:
					it.left = importOverPool
				default:
					g.okCount++
					g.okBytes += r.SizeBytes
				}
			}
			g.items = append(g.items, it)
		}
		if len(g.items) > 0 {
			p.groups = append(p.groups, g)
		}
	}
	for key := range selected {
		if !found[key] {
			p.missing = append(p.missing, key)
		}
	}
	sort.Strings(p.missing)
	return p
}

func (p importPlan) okCount() (n int, size int64) {
	for _, g := range p.groups {
		n += g.okCount
		size += g.okBytes
	}
	return n, size
}

// importSelectionQuery is the selection as a query string, for links
// back to Choose and Review.
func importSelectionQuery(selected map[string]bool) string {
	keys := make([]string, 0, len(selected))
	for k := range selected {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	q := url.Values{}
	for _, k := range keys {
		q.Add("repo", k)
	}
	if len(q) == 0 {
		return ""
	}
	return "?" + q.Encode()
}

func (s *Server) handleImportReview(w http.ResponseWriter, r *http.Request) {
	viewer, csrf, ok := s.importViewer(w, r)
	if !ok {
		return
	}
	res := s.importListing(r.Context(), viewer, false)
	if res.listing.Reconnect || (!res.unconfigured && res.err == "" && len(res.listing.Accounts) == 0) {
		http.Redirect(w, r, importPath, http.StatusSeeOther)
		return
	}
	selected := importSelection(r.URL.Query())
	if len(selected) == 0 && !res.unconfigured && res.err == "" {
		http.Redirect(w, r, importChoosePath, http.StatusSeeOther)
		return
	}
	// Everything but GitHub's branch rules is local and renders now; the
	// Landing cells load from importReviewLandingPath once the page is up.
	plan := planImport(res.listing, selected)
	d := buildImportReview(plan, nil, viewer)
	if d.Pending {
		d.LandingURL = importReviewLandingPath + importSelectionQuery(selected)
	}
	d.ImportChrome = views.ImportChrome{
		CSRF: csrf, Namespace: viewer.Handle, Title: "Import from GitHub", Intro: importIntro,
		Rail: importReviewRail(res, selected, d.Warnings, d.Pending),
	}
	d.Unconfigured = res.unconfigured
	d.Error = res.err
	d.BackURL = importChoosePath + importSelectionQuery(selected)
	d.ChangeURL = d.BackURL
	d.SubmitURL = importBatchesPath
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.ImportReviewPage(d).Render(r.Context(), w)
}

// importReviewLandingPath serves Review's deferred branch-rule checks.
const importReviewLandingPath = importReviewPath + "/landing"

// importReviewRail is the rail on Review: the selection on Choose, and the
// branch-rule checks' outcome (or that they are still running).
func importReviewRail(res importListingResult, selected map[string]bool, warnings int, pending bool) []views.ImportRailStep {
	statuses := importRailStatuses(res)
	choose := statuses[views.ImportStepChoose]
	choose.Status = pluralCount(len(selected), "selected", "selected")
	choose.Href = importChoosePath + importSelectionQuery(selected)
	choose.Tone = views.ToneBlue
	statuses[views.ImportStepChoose] = choose
	review := views.ImportRailStep{Status: "No warnings", Tone: views.ToneGreen}
	switch {
	case pending:
		review = views.ImportRailStep{Status: "Checking GitHub rules", Tone: views.ToneBlue}
	case warnings > 0:
		review = views.ImportRailStep{Status: pluralCount(warnings, "warning", "warnings"), Tone: views.ToneAmber}
	}
	statuses[views.ImportStepReview] = review
	return views.ImportStepsRail(views.ImportStepReview, statuses)
}

// handleImportReviewLanding serves GET /-/import/github/review/landing:
// the branch-rule checks Review renders without, for the same selection.
// One request covers the whole page, so the checks keep their server-side
// limits (importLandingParallel at a time, importLandingTimeout overall)
// and the provider's cache answers a second visit at once. The answer is
// out-of-band swaps only: each importing row's Landing cell and detail
// row, the footer's warning count, and the rail.
func (s *Server) handleImportReviewLanding(w http.ResponseWriter, r *http.Request) {
	viewer, _, ok := s.currentUser(r)
	if !ok {
		http.Error(w, "sign in required", http.StatusUnauthorized)
		return
	}
	res := s.importListing(r.Context(), viewer, false)
	selected := importSelection(r.URL.Query())
	plan := planImport(res.listing, selected)
	d := buildImportReview(plan, s.importLandingChecks(r.Context(), plan), viewer)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.ImportLandingFragment(d, importReviewRail(res, selected, d.Warnings, false)).Render(r.Context(), w)
}

// importLanding is one repository's branch-rule preflight.
type importLanding struct {
	check    views.ImportCheck
	detail   string
	blocking *views.ImportBlocking
	muted    bool
	warn     bool
}

// importLandingChecks reads GitHub's rules on each importing repository's
// default branch, a few at a time and within importLandingTimeout. A
// repository whose read fails or times out reads "Can't check".
func (s *Server) importLandingChecks(ctx context.Context, p importPlan) map[string]importLanding {
	out := map[string]importLanding{}
	provider := s.opts.GitHubAppProvider
	if provider == nil {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, importLandingTimeout)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, importLandingParallel)
	for _, g := range p.groups {
		for _, it := range g.items {
			if it.left != "" {
				continue
			}
			link := registry.GitHubLink{
				Owner: it.repo.Owner, Repo: it.repo.Name, RepoID: it.repo.RepoID,
				InstallationID: g.account.InstallationID, MirrorEnabled: true,
			}
			branch := it.repo.DefaultBranch
			if branch == "" {
				branch = "main"
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				bp, err := provider.BranchProtection(ctx, link, branch)
				if err != nil {
					log.InfoContext(ctx, "github import review: branch rules", "repo", link.Owner+"/"+link.Repo, "err", err)
				}
				l := importLandingFor(link.Owner, link.Repo, branch, bp, err)
				mu.Lock()
				out[strings.ToLower(link.Owner+"/"+link.Repo)] = l
				mu.Unlock()
			}()
		}
	}
	wg.Wait()
	return out
}

// importLandingFor reads a branch-rule answer: rules the app may bypass
// count as allowed; a blocking rule warns (importing still works, lands
// won't reach GitHub); unreadable classic protection is "Can't check",
// never green.
func importLandingFor(owner, repo, branch string, bp githubapp.BranchProtection, err error) importLanding {
	if err != nil {
		return importLanding{
			check:  views.ImportCheck{Label: "Can't check", State: "unknown"},
			detail: "GitHub didn't answer about " + branch + ". After the import, the repository's settings show any rule that blocks lands.",
			muted:  true,
		}
	}
	if blocking := bp.Blocking(); len(blocking) > 0 {
		return importLanding{
			check:    views.ImportCheck{Label: "Blocked", State: "warn"},
			blocking: importBlockingFor(owner, repo, branch, blocking, bp.RequiredChecks()),
			warn:     true,
		}
	}
	if bp.PlanUnavailable {
		return importLanding{check: views.ImportCheck{Label: "GitHub blocked", State: "info", Tip: views.GitHubPlanHidesRulesTip}}
	}
	if bp.ClassicUnreadable {
		return importLanding{
			check:  views.ImportCheck{Label: "Can't check", State: "unknown"},
			detail: "GitStack can't read classic branch protection on " + branch + " without the app's Administration permission.",
			muted:  true,
		}
	}
	var bypassed []string
	for _, rule := range bp.Rules {
		if rule.Blocks && rule.Bypassed {
			bypassed = append(bypassed, rule.Source)
		}
	}
	if len(bypassed) > 0 {
		return importLanding{
			check:  views.ImportCheck{Label: "Allowed", State: "ok"},
			detail: "GitStack bypasses " + strings.Join(dedupe(bypassed), " and ") + ".",
			muted:  true,
		}
	}
	if len(bp.Rules) == 0 {
		return importLanding{check: views.ImportCheck{Label: "No rules", State: "ok"}}
	}
	return importLanding{check: views.ImportCheck{Label: "Allowed", State: "ok"}}
}

// importBlockingFor is the Review row for rules that will refuse GitStack's
// land pushes: one line per rule, and the steps to keep them: let GitStack
// past them (links to the repository's rule settings on GitHub) and require
// the same status checks in GitStack, with the [checks] table to paste.
func importBlockingFor(owner, repo, branch string, rules []githubapp.ProtectionRule, checks []string) *views.ImportBlocking {
	b := &views.ImportBlocking{Branch: branch, FixID: "import-fix-" + importSlug(owner+"-"+repo)}
	var rulesets []string
	classic := false
	for _, r := range rules {
		line := views.ImportRuleLine{Kind: "Branch protection", Rule: r.Summary()}
		if name, ok := rulesetName(r.Source); ok {
			line.Kind, line.Name = "Ruleset", name
			if !slices.Contains(rulesets, name) {
				rulesets = append(rulesets, name)
			}
		} else {
			classic = true
		}
		b.Rules = append(b.Rules, line)
	}
	base := "https://github.com/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/settings/"
	for _, name := range rulesets {
		b.Fix = append(b.Fix, views.ImportFixStep{
			Before: "In the ruleset ", Mono: name, After: ", add the GitStack app to the bypass list and set it to Always.",
			Href: base + "rules", Link: "Rulesets",
		})
	}
	if classic {
		b.Fix = append(b.Fix, views.ImportFixStep{
			Before: "In the branch protection for ", Mono: branch,
			After: ", add the GitStack app to the pull request bypass allowances, and to the push allowances if pushes are restricted.",
			Href:  base + "branches", Link: "Branch protection",
		})
	}
	b.Fix = append(b.Fix, views.ImportFixStep{
		Before: "Then require the same status checks in the [checks] table of ", Mono: ".gitstack/policy.toml",
		After: ", so GitStack enforces them before it lands.",
	})
	if len(checks) > 0 {
		b.ChecksToml = renderChecksToml(checks)
	}
	return b
}

// rulesetName is the name in a ruleset rule's Source (`ruleset "name"`).
func rulesetName(source string) (string, bool) {
	rest, ok := strings.CutPrefix(source, `ruleset "`)
	if !ok {
		return "", false
	}
	return strings.TrimSuffix(rest, `"`), true
}

// importSlug turns s into an id fragment.
func importSlug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

func dedupe(xs []string) []string {
	seen := map[string]bool{}
	out := xs[:0]
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// importLeftReason is the "Left out" card's reason for why.
func importLeftReason(why string) string {
	switch why {
	case string(ImportRepoTooLarge):
		return "over the per-repository size limit"
	case string(ImportRepoNameTaken):
		return "name already used on GitStack"
	case string(ImportRepoImported):
		return "already imported"
	case string(ImportRepoNameInvalid):
		return "a name GitStack can't use"
	case string(ImportRepoTrialEnded):
		return "private, and the trial of private repos has ended"
	case string(ImportRepoNotAdmin):
		return "you are not an admin of it on GitHub"
	case importOverRepos:
		return "over the plan's repository limit"
	case importOverPool:
		return "over the plan's storage"
	default:
		return "no longer offered by GitHub"
	}
}

// buildImportReview lays the plan out as the Review step: a callout per
// org the import creates, a preflight table per destination, and the
// "Left out" lines.
func buildImportReview(p importPlan, landing map[string]importLanding, viewer *users.User) views.ImportReviewData {
	d := views.ImportReviewData{}
	left := map[string][]string{}
	var leftOrder []string
	addLeft := func(why, name string) {
		if _, ok := left[why]; !ok {
			leftOrder = append(leftOrder, why)
		}
		left[why] = append(left[why], name)
	}
	for _, g := range p.groups {
		a := g.account
		vg := views.ImportReviewGroup{Namespace: a.Namespace, AvatarURL: a.AvatarURL, NewOrg: a.NewOrg, Fit: importFitLine(a, g)}
		if a.Plan.Enforced {
			vg.PlanName = planTierLabel(a.Plan.Tier)
		}
		if a.NewOrg && g.okCount > 0 {
			d.NewOrgs = append(d.NewOrgs, views.ImportNewOrg{Login: a.Namespace, AvatarURL: a.AvatarURL, Plan: importNewOrgPlanLine(a.Plan)})
		}
		for _, it := range g.items {
			row := views.ImportReviewRow{Key: importSlug(it.repo.FullName()), Name: it.repo.Name, Size: importBytes(it.repo.SizeBytes)}
			display := it.repo.Name
			if a.Org {
				display = it.repo.FullName()
			}
			if it.left == "" {
				row.Plan = views.ImportCheck{Label: "Fits", State: "ok"}
				row.NameChk = views.ImportCheck{Label: "Free", State: "ok"}
				l, ok := landing[strings.ToLower(it.repo.FullName())]
				switch {
				case landing == nil:
					// Review renders before GitHub answers; the deferred
					// fragment fills the cell.
					l = importLanding{check: views.ImportCheck{Label: "Checking", State: "pending"}}
					d.Pending = true
				case !ok:
					l = importLanding{check: views.ImportCheck{Label: "Can't check", State: "unknown"}}
				}
				row.Landing, row.Detail, row.Blocking, row.Muted = l.check, l.detail, l.blocking, l.muted
				if l.warn {
					d.Warnings++
				}
				d.Repos = append(d.Repos, it.repo.FullName())
			} else {
				row.Blocked = true
				row.Plan, row.NameChk = importBlockedChecks(it.left)
				row.Landing = views.ImportCheck{Label: "Skipped", State: "unknown"}
				addLeft(it.left, display)
			}
			vg.Rows = append(vg.Rows, row)
		}
		d.Groups = append(d.Groups, vg)
	}
	for _, m := range p.missing {
		addLeft(importUnavailable, m)
	}
	for _, why := range leftOrder {
		d.LeftOut = append(d.LeftOut, views.ImportLeftOut{Names: left[why], Reason: importLeftReason(why)})
	}
	n, size := p.okCount()
	d.Count = n
	d.TotalBytes = importBytes(size)
	return d
}

// importBlockedChecks are the Plan and Name cells of a left-out row.
func importBlockedChecks(why string) (plan, name views.ImportCheck) {
	plan = views.ImportCheck{Label: "Fits", State: "ok"}
	name = views.ImportCheck{Label: "Free", State: "ok"}
	switch why {
	case string(ImportRepoTooLarge):
		plan = views.ImportCheck{Label: "Too large", State: "bad"}
	case string(ImportRepoTrialEnded):
		plan = views.ImportCheck{Label: "Trial ended", State: "bad"}
	case importOverRepos:
		plan = views.ImportCheck{Label: "Over limit", State: "bad"}
	case importOverPool:
		plan = views.ImportCheck{Label: "No room", State: "bad"}
	case string(ImportRepoNameTaken):
		plan = views.ImportCheck{Label: "Skipped", State: "unknown"}
		name = views.ImportCheck{Label: "Taken", State: "bad"}
	case string(ImportRepoImported):
		plan = views.ImportCheck{Label: "Skipped", State: "unknown"}
		name = views.ImportCheck{Label: "Imported", State: "unknown"}
	case string(ImportRepoNameInvalid):
		plan = views.ImportCheck{Label: "Skipped", State: "unknown"}
		name = views.ImportCheck{Label: "Unsupported", State: "bad"}
	case string(ImportRepoNotAdmin):
		plan = views.ImportCheck{Label: "Not admin", State: "bad"}
	}
	return plan, name
}

// importFitLine is a destination's plan fit after the import: "3 of 3
// repositories · 270 MB of 1 GB after import".
func importFitLine(a GitHubImportAccount, g importPlanGroup) string {
	repos := a.Plan.Repos + g.okCount
	count := pluralCount(repos, "repository", "repositories")
	if a.Plan.MaxRepos > 0 {
		count = strconv.Itoa(repos) + " of " + pluralCount(a.Plan.MaxRepos, "repository", "repositories")
	}
	stored := importBytes(a.Plan.UsedBytes + g.okBytes)
	if stored == "" {
		stored = "0 MB"
	}
	if a.Plan.PoolBytes > 0 {
		stored += " of " + importBytes(a.Plan.PoolBytes)
	}
	return count + " · " + stored + " after import"
}

// importNewOrgPlanLine is the new org's starting plan, in the callout. It
// names the member cap only: repos and storage are fair use, not plan
// features.
func importNewOrgPlanLine(p GitHubImportPlan) string {
	line := "It starts on the " + planTierLabel(p.Tier) + " plan"
	if p.Enforced && p.MaxMembers > 0 {
		line += ", with up to " + pluralCount(p.MaxMembers, "member", "members") + " on private repos"
	}
	return line + ". Its billing is separate from your personal plan."
}

// handleImportStart serves POST /-/import/github/batches: the Review
// form. It plans the selection again against the listing (nothing the
// page sent is trusted beyond which repositories were picked), stores a
// batch with one item per importing repository and one per org to create,
// wakes the worker and sends the page to the batch.
func (s *Server) handleImportStart(w http.ResponseWriter, r *http.Request) {
	viewer, _, ok := s.currentUser(r)
	if !ok {
		http.Error(w, "sign in required", http.StatusUnauthorized)
		return
	}
	if s.opts.ImportBatches == nil || s.opts.ImportWorker == nil {
		http.Error(w, "GitHub import is not configured on this server.", http.StatusServiceUnavailable)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	selected := importSelection(r.PostForm)
	res := s.importListing(r.Context(), viewer, false)
	reviewURL := importReviewPath + importSelectionQuery(selected)
	plan := planImport(res.listing, selected)
	items := importBatchItems(plan)
	if res.err != "" || res.unconfigured || res.listing.Reconnect || len(items) == 0 {
		importRedirect(w, r, reviewURL)
		return
	}
	b, err := s.opts.ImportBatches.Create(r.Context(), viewer.ULID, items, time.Now())
	if err != nil {
		log.ErrorContext(r.Context(), "github import: create batch", "err", err)
		http.Error(w, "Could not start the import.", http.StatusInternalServerError)
		return
	}
	s.opts.ImportWorker.Kick()
	importRedirect(w, r, importBatchURL(b.ID))
}

// importBatchItems is the batch for a plan: an org item for each org the
// import creates (it runs before that org's repositories), then each
// importing repository.
func importBatchItems(p importPlan) []importbatch.NewItem {
	var orgs, repos []importbatch.NewItem
	for _, g := range p.groups {
		if g.okCount == 0 {
			continue
		}
		a := g.account
		if a.NewOrg {
			orgs = append(orgs, importbatch.NewItem{
				Kind: importbatch.KindOrg, Namespace: a.Namespace, GitHubOwner: a.Login, OwnerAvatarURL: a.AvatarURL, OwnerGitHubID: a.GitHubID,
				InstallationID: a.InstallationID,
			})
		}
		for _, it := range g.items {
			if it.left != "" {
				continue
			}
			repos = append(repos, importbatch.NewItem{
				Kind: importbatch.KindRepo, Namespace: a.Namespace, GitHubOwner: it.repo.Owner, GitHubRepo: it.repo.Name,
				OwnerAvatarURL: a.AvatarURL, OwnerGitHubID: a.GitHubID,
				InstallationID: a.InstallationID, SizeBytes: it.repo.SizeBytes,
			})
		}
	}
	return append(orgs, repos...)
}

func importRedirect(w http.ResponseWriter, r *http.Request, target string) {
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func importBatchURL(id string) string {
	return importBatchesPath + "/" + url.PathEscape(id)
}

// importBatchFor is the batch named in the URL when the viewer started
// it; anyone else gets a 404, the same as a batch that does not exist.
func (s *Server) importBatchFor(w http.ResponseWriter, r *http.Request, viewer *users.User) (importbatch.Batch, bool) {
	if s.opts.ImportBatches == nil || s.opts.ImportWorker == nil {
		s.renderNotFound(w, r)
		return importbatch.Batch{}, false
	}
	b, err := s.opts.ImportBatches.Get(r.Context(), chi.URLParam(r, "batch"))
	if errors.Is(err, importbatch.ErrNotFound) || (err == nil && b.OwnerULID != viewer.ULID) {
		s.renderNotFound(w, r)
		return importbatch.Batch{}, false
	}
	if err != nil {
		log.ErrorContext(r.Context(), "github import: read batch", "err", err)
		http.Error(w, "Could not read the import.", http.StatusInternalServerError)
		return importbatch.Batch{}, false
	}
	return b, true
}

func (s *Server) handleImportBatch(w http.ResponseWriter, r *http.Request) {
	viewer, csrf, ok := s.importViewer(w, r)
	if !ok {
		return
	}
	b, ok := s.importBatchFor(w, r, viewer)
	if !ok {
		return
	}
	s.renderImportBatch(w, r, viewer, csrf, b, r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Target") == "import-progress")
}

// handleImportBatchAction serves the batch page's buttons: cancel or retry
// one item, cancel what remains, retry what failed. Each answers with the
// refreshed region.
func (s *Server) handleImportBatchAction(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		viewer, csrf, ok := s.currentUser(r)
		if !ok {
			http.Error(w, "sign in required", http.StatusUnauthorized)
			return
		}
		b, ok := s.importBatchFor(w, r, viewer)
		if !ok {
			return
		}
		ctx := r.Context()
		item := chi.URLParam(r, "item")
		var err error
		switch action {
		case "cancel-item":
			_, err = s.opts.ImportWorker.Cancel(ctx, b.ID, item)
		case "retry-item":
			_, err = s.opts.ImportBatches.Retry(ctx, b.ID, item)
		case "cancel":
			err = s.opts.ImportWorker.CancelBatch(ctx, b)
		case "retry":
			_, err = s.opts.ImportBatches.RetryFailed(ctx, b.ID)
		}
		if err != nil {
			log.ErrorContext(ctx, "github import: batch action", "action", action, "err", err)
		}
		s.opts.ImportWorker.Kick()
		if fresh, gerr := s.opts.ImportBatches.Get(ctx, b.ID); gerr == nil {
			b = fresh
		}
		s.renderImportBatch(w, r, viewer, csrf, b, true)
	}
}

func (s *Server) renderImportBatch(w http.ResponseWriter, r *http.Request, viewer *users.User, csrf string, b importbatch.Batch, fragment bool) {
	d := s.buildImportProgress(r.Context(), viewer, b, time.Now())
	d.CSRF = csrf
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Add("Vary", "HX-Request, HX-Target")
	if fragment {
		_ = views.ImportProgressFragment(d).Render(r.Context(), w)
		return
	}
	_ = views.ImportProgressPage(d).Render(r.Context(), w)
}

// buildImportProgress is the batch page for b at now.
func (s *Server) buildImportProgress(ctx context.Context, viewer *users.User, b importbatch.Batch, now time.Time) views.ImportProgressData {
	base := importBatchURL(b.ID)
	var total, done, failed, running, queued, canceled int
	live, active := false, false
	var finished time.Time
	var openURL string
	region := views.ImportProgressRegion{URL: base}
	for _, it := range b.Items {
		if it.Active() {
			active = true
		}
		if it.Active() || it.Backfill == importbatch.BackfillQueued || it.Backfill == importbatch.BackfillRunning {
			live = true
		}
		if it.FinishedAt.After(finished) {
			finished = it.FinishedAt
		}
		region.Rows = append(region.Rows, importProgressRow(base, it, now))
		if it.Kind != importbatch.KindRepo {
			continue
		}
		total++
		switch it.Status {
		case importbatch.StatusDone:
			done++
			openURL = importProgressRow(base, it, now).Open
			if hu, ok := s.importHeadsUp(ctx, it); ok {
				region.HeadsUp = append(region.HeadsUp, hu)
			}
		case importbatch.StatusFailed:
			failed++
		case importbatch.StatusRunning:
			running++
		case importbatch.StatusCanceled:
			canceled++
		default:
			queued++
		}
	}
	region.Live = live
	region.Poll = "10s"
	if active {
		region.Poll = "2s"
	}
	region.Total = total
	// The header counts while items run; once none does, it holds the
	// batch's final duration, so a reload shows the same number.
	region.Started = importStartedLabel(b.CreatedAt, now)
	if !active {
		took := "Finished in " + importDuration(finished.Sub(b.CreatedAt))
		region.Started = took
		c := &views.ImportCompletion{
			Title: "All " + pluralCount(total, "repository", "repositories") + " imported",
			Took:  took, Imported: done, Failed: failed, Canceled: canceled,
			DashboardURL: "/" + url.PathEscape(viewer.Handle),
		}
		if done < total {
			c.Title = strconv.Itoa(done) + " of " + pluralCount(total, "repository", "repositories") + " imported"
		}
		if failed > 0 {
			c.RetryURL = base + "/retry"
		}
		if done == 1 {
			c.OpenURL, c.OpenLabel = openURL, "Open repository"
		}
		region.Complete = c
	}
	for _, seg := range []struct {
		n    int
		tone views.SettingsTone
	}{{done, views.ToneGreen}, {failed, views.ToneRed}, {running, views.ToneBlue}} {
		if seg.n > 0 && total > 0 {
			region.Segments = append(region.Segments, views.ImportSegment{Tone: seg.tone, Percent: seg.n * 100 / total})
		}
	}
	for _, l := range []struct {
		n     int
		label string
		tone  views.SettingsTone
	}{
		{done, "imported", views.ToneGreen}, {failed, "failed", views.ToneRed},
		{running, "cloning", views.ToneBlue}, {queued, "queued", views.ToneGray}, {canceled, "canceled", views.ToneGray},
	} {
		if l.n > 0 {
			region.Legend = append(region.Legend, views.ImportChip{Label: strconv.Itoa(l.n) + " " + l.label, Tone: l.tone})
		}
	}
	activeRepos := running + queued
	title := "Importing " + pluralCount(total, "repository", "repositories")
	if activeRepos == 0 {
		title = "Imported " + strconv.Itoa(done) + " of " + pluralCount(total, "repository", "repositories")
		if done == total {
			title = "Imported " + pluralCount(total, "repository", "repositories")
		}
	}
	footer := views.ImportProgressFooter{Done: !active, DashboardURL: "/" + url.PathEscape(viewer.Handle)}
	if failed > 0 && active {
		footer.RetryURL = base + "/retry"
	}
	if activeRepos > 0 {
		footer.CancelURL = base + "/cancel"
	}
	importStatus := strconv.Itoa(done) + " of " + strconv.Itoa(total) + " done"
	importTone := views.ToneBlue
	switch {
	case activeRepos == 0 && failed > 0:
		importTone = views.ToneAmber
	case activeRepos == 0:
		importTone = views.ToneGreen
	}
	rail := views.ImportStepsRail(views.ImportStepImport, map[string]views.ImportRailStep{
		views.ImportStepConnect: {Status: "Connected", Tone: views.ToneGreen, Href: importPath},
		views.ImportStepChoose:  {Status: pluralCount(total, "selected", "selected"), Tone: views.ToneGreen},
		views.ImportStepReview:  {Status: "Done", Tone: views.ToneGreen},
		views.ImportStepImport:  {Status: importStatus, Tone: importTone},
	})
	return views.ImportProgressData{
		ImportChrome: views.ImportChrome{
			Namespace: viewer.Handle, Title: title,
			Intro: "Imports keep running if you leave this page. Finished repositories show up on your dashboard as they land.",
			Rail:  rail,
		},
		Region: region,
		Footer: footer,
	}
}

// importProgressRow is one item on the batch page.
func importProgressRow(base string, it importbatch.Item, now time.Time) views.ImportProgressRow {
	row := views.ImportProgressRow{
		ID: it.ID, AvatarURL: it.OwnerAvatarURL, Icon: it.Status, Name: it.Namespace + "/" + it.GitHubRepo,
		Size: importBytes(it.SizeBytes), Elapsed: importElapsed(it, now),
	}
	itemURL := base + "/items/" + url.PathEscape(it.ID)
	if it.Kind == importbatch.KindOrg {
		row.Org = true
		row.OrgName = it.Namespace
		switch it.Status {
		case importbatch.StatusDone:
			row.OrgBefore, row.OrgAfter = "Created the ", " organization. You're its owner."
			row.OrgHref = "/" + url.PathEscape(it.Namespace)
		case importbatch.StatusFailed:
			row.OrgBefore, row.OrgAfter = "Couldn't create the ", " organization."
			row.Reason = importFailureText(it.ErrorCode, it.ErrorMessage)
			row.Post, row.PostAs = itemURL+"/retry", "Retry"
		case importbatch.StatusRunning:
			row.OrgBefore, row.OrgAfter = "Creating the ", " organization."
		case importbatch.StatusCanceled:
			row.OrgBefore, row.OrgAfter = "Canceled creating the ", " organization."
		default:
			row.OrgBefore, row.OrgAfter = "Creates the ", " organization first."
		}
		return row
	}
	switch it.Status {
	case importbatch.StatusDone:
		row.Chip = views.ImportChip{Label: "Imported", Tone: views.ToneGreen}
		ns, name := it.ResultNamespace, it.ResultName
		if ns == "" {
			ns, name = it.Namespace, it.GitHubRepo
		}
		row.Name = ns + "/" + name
		row.Href = "/" + url.PathEscape(ns) + "/" + url.PathEscape(name)
		row.Open = row.Href
		switch it.Backfill {
		case importbatch.BackfillQueued, importbatch.BackfillRunning:
			row.Note = "Syncing issues and pull requests"
		case importbatch.BackfillFailed:
			row.Note = "Issues and pull requests sync on the next poll"
		}
	case importbatch.StatusFailed:
		row.Chip = views.ImportChip{Label: "Failed", Tone: views.ToneRed}
		row.Reason = importFailureText(it.ErrorCode, it.ErrorMessage)
		row.Post, row.PostAs = itemURL+"/retry", "Retry"
	case importbatch.StatusRunning:
		row.Chip = views.ImportChip{Label: "Cloning", Tone: views.ToneBlue}
		row.Post, row.PostAs = itemURL+"/cancel", "Cancel"
	case importbatch.StatusCanceled:
		row.Chip = views.ImportChip{Label: "Canceled"}
		row.Post, row.PostAs = itemURL+"/retry", "Retry"
	default:
		row.Icon = importbatch.StatusQueued
		row.Chip = views.ImportChip{Label: "Queued"}
		row.Note = "Starts when a slot frees up"
		if it.ErrorCode == "create_import_overloaded" {
			row.Chip = views.ImportChip{Label: "Waiting", Tone: views.ToneAmber}
			row.Note = "The server is busy with other imports; this one retries on its own"
		}
		row.Post, row.PostAs = itemURL+"/cancel", "Remove"
	}
	return row
}

// importFailureText is a failed item's one line: the import's own refusal
// as a sentence, with the terminal-oriented codes put in page copy.
func importFailureText(code, msg string) string {
	switch code {
	case "github_import":
		return "The clone from GitHub failed. Nothing was kept, so a retry starts clean."
	case "internal", "user_missing":
		if msg != "" && msg != "internal error" {
			return asSentence(msg)
		}
		return "The import failed on the server. Nothing was kept, so a retry starts clean."
	}
	text := githubImportFormError(&GitHubRepoError{Code: code, Message: msg})
	if text == "" || strings.EqualFold(strings.TrimSuffix(text, "."), "internal error") {
		return "The import failed on the server. Nothing was kept, so a retry starts clean."
	}
	return text
}

// importHeadsUp warns when GitHub's last known rules on an imported repo's
// default branch refuse GitStack's land pushes. It reads only the cached
// reading Review made (PeekBranchProtection), never GitHub.
func (s *Server) importHeadsUp(ctx context.Context, it importbatch.Item) (views.ImportHeadsUp, bool) {
	if s.opts.GitHubAppProvider == nil || it.ResultNamespace == "" {
		return views.ImportHeadsUp{}, false
	}
	rec, ok := s.opts.Repos.Get(ctx, it.ResultNamespace, it.ResultName)
	if !ok || !rec.GitHubLink.Configured() {
		return views.ImportHeadsUp{}, false
	}
	bp, ok := s.opts.GitHubAppProvider.PeekBranchProtection(rec.GitHubLink, rec.BaseBranch())
	if !ok || len(bp.Blocking()) == 0 {
		return views.ImportHeadsUp{}, false
	}
	q := url.PathEscape(rec.Namespace) + "/" + url.PathEscape(rec.Name)
	return views.ImportHeadsUp{Name: rec.Namespace + "/" + rec.Name, Settings: "/" + q + "/settings#github"}, true
}

// importElapsed is how long an item ran, m:ss; "" before it starts.
func importElapsed(it importbatch.Item, now time.Time) string {
	if it.StartedAt.IsZero() || it.Status == importbatch.StatusQueued {
		return ""
	}
	end := it.FinishedAt
	if it.Status == importbatch.StatusRunning || end.IsZero() {
		end = now
	}
	d := end.Sub(it.StartedAt)
	if d < 0 {
		d = 0
	}
	secs := int(d.Round(time.Second) / time.Second)
	return fmt.Sprintf("%d:%02d", secs/60, secs%60)
}

// importDuration is a span as "42s", "1m 20s" or "2h 5m".
func importDuration(d time.Duration) string {
	d = d.Round(time.Second)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return strconv.Itoa(int(d/time.Second)) + "s"
	case d < time.Hour:
		return fmt.Sprintf("%dm %ds", int(d/time.Minute), int(d%time.Minute/time.Second))
	default:
		return fmt.Sprintf("%dh %dm", int(d/time.Hour), int(d%time.Hour/time.Minute))
	}
}

// importStartedLabel is the card header's "Started 1m 20s ago".
func importStartedLabel(started, now time.Time) string {
	d := now.Sub(started).Round(time.Second)
	switch {
	case d < time.Minute:
		return "Started " + strconv.Itoa(int(d/time.Second)) + "s ago"
	case d < time.Hour:
		return fmt.Sprintf("Started %dm %ds ago", int(d/time.Minute), int(d%time.Minute/time.Second))
	case d < 24*time.Hour:
		return fmt.Sprintf("Started %dh %dm ago", int(d/time.Hour), int(d%time.Hour/time.Minute))
	default:
		return "Started " + started.Local().Format("Jan 2")
	}
}

// importActiveBatchLink points at the viewer's newest import while it is
// still running.
func (s *Server) importActiveBatchLink(ctx context.Context, viewer *users.User) *views.ImportLink {
	if s.opts.ImportBatches == nil || viewer == nil {
		return nil
	}
	recent, err := s.opts.ImportBatches.Recent(ctx, viewer.ULID, 1)
	if err != nil || len(recent) == 0 {
		return nil
	}
	for _, it := range recent[0].Items {
		if it.Active() {
			return &views.ImportLink{Label: "View import", Href: importBatchURL(recent[0].ID)}
		}
	}
	return nil
}
