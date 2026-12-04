package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The Import from GitHub page (/-/import/github). A static "/-/" path like
// the org routes, so it never routes through the {ns} validator. Connect
// lists the GitHub accounts the app can see, Choose picks repositories,
// Review preflights them and starts a batch, and the batch page follows it.
// Selection is the repo=owner/name query, so every step is a GET that
// survives a reload.
const (
	importPath       = "/-/import/github"
	importChoosePath = importPath + "/choose"
	importReviewPath = importPath + "/review"
)

const importIntro = "Pick repositories from any GitHub account the GitStack app can see. Each one stays linked to GitHub, and changes you land here are pushed back to it."

// importChooseVisibleRows is how many repositories an account shows before
// "Show N more".
const importChooseVisibleRows = 10

// importViewer is the signed-in viewer, or a redirect to sign in that
// comes back here.
func (s *Server) importViewer(w http.ResponseWriter, r *http.Request) (*users.User, string, bool) {
	viewer, csrf, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
		return nil, "", false
	}
	return viewer, csrf, true
}

// importListingResult is the listing plus how reading it went.
type importListingResult struct {
	listing      GitHubImportListing
	unconfigured bool
	err          string
	// unconnected: the viewer has no GitHub here at all
	// (users.User.GitHubUnconnected), so the listing asks them to Connect,
	// not Reconnect.
	unconnected bool
}

func (s *Server) importListing(ctx context.Context, viewer *users.User, refresh bool) importListingResult {
	if !s.githubAppOn() || s.opts.GitHubImportListing == nil {
		return importListingResult{unconfigured: true}
	}
	if viewer.GitHubUnconnected() {
		// Nothing of theirs to list until they connect GitHub. GitHub's App
		// would refuse the listing without their authorization anyway; the
		// local stand-in would list its accounts for anyone and record the
		// installations as the viewer's, as if they had connected.
		return importListingResult{listing: GitHubImportListing{Reconnect: true}, unconnected: true}
	}
	l, err := s.opts.GitHubImportListing(ctx, GitHubImportListingRequest{Caller: viewer, Refresh: refresh})
	switch {
	case errors.Is(err, githubapp.ErrDisabled):
		return importListingResult{unconfigured: true}
	case err != nil:
		log.WarnContext(ctx, "github import page: listing", "err", err)
		return importListingResult{err: "GitStack couldn't read your GitHub accounts. Try again in a moment."}
	}
	return importListingResult{listing: l}
}

// importReconnectURL sends the viewer through GitHub authorization and back.
func importReconnectURL() string {
	return "/github/app/user/start?next=" + url.QueryEscape(importPath)
}

// importInstallURL starts an app install that comes back to the page.
// notify makes the install's completion page tell this tab (the first-run
// card opens GitHub in a new one).
func importInstallURL(notify bool) string {
	if notify {
		return "/github/install/start?notify_opener=1&next=" + url.QueryEscape(importPath)
	}
	return "/github/install/start?next=" + url.QueryEscape(importPath)
}

func readyAccounts(l GitHubImportListing) []GitHubImportAccount {
	var out []GitHubImportAccount
	for _, a := range l.Accounts {
		if a.State == ImportAccountReady {
			out = append(out, a)
		}
	}
	return out
}

// importRailStatuses is the step rail's status lines for the listing.
func importRailStatuses(res importListingResult) map[string]views.ImportRailStep {
	st := map[string]views.ImportRailStep{
		views.ImportStepReview: {Status: "Preflight checks"},
		views.ImportStepImport: {Status: "Runs in the background"},
	}
	ready := readyAccounts(res.listing)
	avail := 0
	for _, a := range ready {
		avail += len(a.Repos)
	}
	switch {
	case res.unconfigured:
		st[views.ImportStepConnect] = views.ImportRailStep{Status: "Not available", Tone: views.ToneGray}
	case res.unconnected:
		st[views.ImportStepConnect] = views.ImportRailStep{Status: "Not connected", Tone: views.ToneGray, Href: importPath}
	case res.listing.Reconnect:
		st[views.ImportStepConnect] = views.ImportRailStep{Status: "Reconnect needed", Tone: views.ToneAmber, Href: importPath}
	case len(res.listing.Accounts) == 0:
		st[views.ImportStepConnect] = views.ImportRailStep{Status: "Not connected", Tone: views.ToneGray, Href: importPath}
	default:
		st[views.ImportStepConnect] = views.ImportRailStep{Status: pluralCount(len(ready), "account", "accounts") + " ready", Tone: views.ToneGreen, Href: importPath}
	}
	choose := views.ImportRailStep{Status: "After connecting"}
	if len(ready) > 0 {
		choose = views.ImportRailStep{Status: strconv.Itoa(avail) + " available", Href: importChoosePath}
	}
	st[views.ImportStepChoose] = choose
	return st
}

func (s *Server) handleImportConnect(w http.ResponseWriter, r *http.Request) {
	viewer, csrf, ok := s.importViewer(w, r)
	if !ok {
		return
	}
	res := s.importListing(r.Context(), viewer, r.URL.Query().Get("refresh") == "1")
	statuses := importRailStatuses(res)
	d := views.ImportConnectData{
		ImportChrome: views.ImportChrome{
			CSRF: csrf, Namespace: viewer.Handle, Title: "Import from GitHub", Intro: importIntro,
			Rail: views.ImportStepsRail(views.ImportStepConnect, statuses),
		},
		Unconfigured: res.unconfigured,
		Error:        res.err,
		InstallURL:   importInstallURL(false),
		RefreshURL:   importPath + "?refresh=1",
		ChooseURL:    importChoosePath,
	}
	switch {
	case res.listing.Reconnect:
		d.ReconnectURL = importReconnectURL()
		d.FirstConnect = res.unconnected
	case !res.unconfigured && res.err == "" && len(res.listing.Accounts) == 0:
		d.FirstRun = true
		d.InstallURL = importInstallURL(true)
	}
	for _, a := range res.listing.Accounts {
		row := importAccountRow(a)
		d.Accounts = append(d.Accounts, row)
		if row.Ready {
			d.ReadyAccounts++
			d.AvailableRepos += len(a.Repos)
		} else {
			d.AttentionAccounts++
		}
	}
	d.ActiveBatch = s.importActiveBatchLink(r.Context(), viewer)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.ImportConnectPage(d).Render(r.Context(), w)
}

func (s *Server) handleImportChoose(w http.ResponseWriter, r *http.Request) {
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
	d := views.ImportChooseData{
		ImportChrome: views.ImportChrome{
			CSRF: csrf, Namespace: viewer.Handle, Title: "Import from GitHub", Intro: importIntro,
			Rail: views.ImportStepsRail(views.ImportStepChoose, importRailStatuses(res)),
		},
		Unconfigured: res.unconfigured,
		Error:        res.err,
		ReviewAction: importReviewPath,
		BackURL:      importPath,
		ConnectURL:   importPath,
	}
	now := time.Now()
	for gi, a := range res.listing.Accounts {
		if a.State != ImportAccountReady {
			d.Unavailable = append(d.Unavailable, importAccountRow(a))
			continue
		}
		g := importChooseGroup(a, gi, selected, now)
		for _, row := range g.Rows {
			if row.Blocked {
				d.BlockedCount++
			}
		}
		d.Groups = append(d.Groups, g)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.ImportChoosePage(d).Render(r.Context(), w)
}

// importSelection is the repo=owner/name values of q, lowercased, as a set.
func importSelection(q url.Values) map[string]bool {
	out := map[string]bool{}
	for _, v := range q["repo"] {
		if v = strings.TrimSpace(v); v != "" {
			out[strings.ToLower(v)] = true
		}
	}
	return out
}

// importAccountRow is how an account reads on Connect: its kind and role
// chips, one line on what importing from it means or what it needs first,
// a status chip and the button that moves it along.
func importAccountRow(a GitHubImportAccount) views.ImportAccountRow {
	row := views.ImportAccountRow{Login: a.Login, AvatarURL: a.AvatarURL, KindLabel: "Personal", Ready: a.State == ImportAccountReady}
	if a.Org {
		row.KindLabel = "Organization"
	}
	configure := func(label string) *views.ImportLink {
		if a.ConfigureURL == "" {
			return nil
		}
		return &views.ImportLink{Label: label, Href: a.ConfigureURL, External: true}
	}
	switch a.State {
	case ImportAccountReady:
		row.Status = views.ImportChip{Label: "Ready", Tone: views.ToneGreen}
		row.Count = pluralCount(len(a.Repos), "repo", "repos")
		installed := "App installed on all repositories. "
		action := configure("Configure on GitHub")
		if !a.AllRepos {
			installed = "App installed on " + pluralCount(len(a.Repos), "selected repository", "selected repositories") + ". "
			action = configure("Add repositories")
		}
		row.Action = action
		switch {
		case a.NewOrg:
			row.Chips = append(row.Chips, views.ImportChip{Label: "New organization", Tone: views.ToneBlue})
			row.DescBefore = "GitHub confirms you are an admin. Importing creates the "
			row.DescMono = a.Namespace
			row.DescAfter = " organization here, with you as its owner."
		case a.Org && a.Role == "":
			row.DescBefore = installed + "You join "
			row.DescMono = a.Namespace
			row.DescAfter = " on GitStack as a member when you import."
		default:
			if a.Org {
				row.Chips = append(row.Chips, views.ImportChip{Label: importRoleLabel(a.Role)})
			}
			row.DescBefore = installed + "Imports go to "
			row.DescMono = a.Namespace + "/"
		}
	case ImportAccountAppNotInstalled:
		row.Status = views.ImportChip{Label: "Not installed", Tone: views.ToneAmber}
		row.DescBefore = "You're a member, but the app isn't installed. An organization owner installs it; members can send a request from the same GitHub page."
		row.Action = &views.ImportLink{Label: "Install or request", Href: importInstallURL(false)}
	case ImportAccountNotMemberHere:
		row.Status = views.ImportChip{Label: "Not a member", Tone: views.ToneRed}
		row.DescBefore = "You're not a member of "
		row.DescMono = a.Namespace
		row.DescAfter = " on GitStack. Ask an owner to add you."
	case ImportAccountNoSeat:
		row.Status = views.ImportChip{Label: "Seats full", Tone: views.ToneAmber}
		row.DescMono = a.Namespace
		row.DescAfter = " has used all " + pluralCount(a.Plan.MaxMembers, "member seat", "member seats") + " on " + planTierLabel(a.Plan.Tier) + ". An owner can upgrade or free a seat."
		if a.Plan.MaxMembers == 0 {
			row.DescAfter = " has no free member seat. An owner can upgrade or free a seat."
		}
	case ImportAccountOutsideCollaborator:
		row.Status = views.ImportChip{Label: "Members only", Tone: views.ToneRed}
		row.DescBefore = "Only members of "
		row.DescMono = a.Login
		row.DescAfter = " on GitHub can import its repositories."
	case ImportAccountOtherUser:
		row.Status = views.ImportChip{Label: "Owner only", Tone: views.ToneGray}
		row.DescBefore = "Another person's account. Only "
		row.DescMono = a.Login
		row.DescAfter = " can import its repositories."
	case ImportAccountNameUnavailable:
		row.Status = views.ImportChip{Label: "Name unavailable", Tone: views.ToneRed}
		row.DescMono = a.Namespace
		switch a.Detail {
		case "taken":
			row.DescBefore = "A GitStack user already has the name "
			row.DescAfter = ", so this organization can't be created here."
		case "occupied":
			row.DescBefore = "Repositories from a deleted account still hold the name "
			row.DescAfter = " here. Ask the server operator to move or delete them."
		case "other_github":
			row.DescBefore = "The GitStack organization "
			row.DescAfter = " belongs to a different GitHub account than the one with this name now, so its repositories can't be imported there."
		case "unlinked":
			row.DescBefore = "The GitStack organization "
			row.DescAfter = " isn't linked to this GitHub organization yet. An admin of it on GitHub links it by opening this page or importing a repository."
		default:
			row.DescBefore = "GitStack reserves the name "
			row.DescAfter = ", so this organization can't be created here."
		}
		row.Action = &views.ImportLink{Label: "Contact support", Href: "/_feedback"}
	case ImportAccountSSORequired:
		row.Status = views.ImportChip{Label: "SSO required", Tone: views.ToneAmber}
		row.DescMono = a.Login
		row.DescAfter = " uses SAML single sign-on. Authorize SSO for it on GitHub, then refresh this list."
		if a.ActionURL != "" {
			row.Action = &views.ImportLink{Label: "Authorize SSO", Href: a.ActionURL, External: true}
		}
	case ImportAccountNeedsOrgAdmin:
		row.Status = views.ImportChip{Label: "Admins only", Tone: views.ToneAmber}
		row.DescMono = a.Login
		row.DescAfter = " isn't on GitStack yet. An admin of the organization on GitHub creates it here and adds you, then you can import its repositories."
	case ImportAccountUnverified:
		row.Status = views.ImportChip{Label: "Can't verify", Tone: views.ToneAmber}
		row.DescBefore = "GitHub won't confirm your membership in "
		row.DescMono = a.Login
		row.DescAfter = ". An owner may need to accept the app's updated permissions on GitHub."
		row.Action = configure("Open on GitHub")
	default:
		row.Status = views.ImportChip{Label: "Unavailable", Tone: views.ToneAmber}
		row.DescBefore = "GitStack couldn't list this account's repositories. The installation may be suspended. Refresh to try again."
		row.Action = configure("Open on GitHub")
	}
	return row
}

func importRoleLabel(role string) string {
	switch role {
	case "owner":
		return "Owner"
	case "admin":
		return "Admin"
	default:
		return "Member"
	}
}

// importChooseGroup turns a ready account into its Choose card: the
// destination's plan numbers and a row per repository, blocked ones
// explained. Rows past importChooseVisibleRows start hidden unless
// selected.
func importChooseGroup(a GitHubImportAccount, gi int, selected map[string]bool, now time.Time) views.ImportChooseGroup {
	g := views.ImportChooseGroup{
		Key: strings.ToLower(a.Login), Login: a.Login, AvatarURL: a.AvatarURL, KindLabel: "Personal", NewOrg: a.NewOrg,
		Dest: a.Namespace + "/", Namespace: a.Namespace, RoleLine: importRoleLine(a),
		UsedRepos: a.Plan.Repos, UsedBytes: a.Plan.UsedBytes,
	}
	if a.Org {
		g.KindLabel = "Organization"
	}
	if a.Plan.Enforced {
		g.PlanName = planTierLabel(a.Plan.Tier)
		g.MaxRepos = a.Plan.MaxRepos
		g.PoolBytes = a.Plan.PoolBytes
	}
	for ri, repo := range a.Repos {
		row := views.ImportChooseRow{
			ID:    fmt.Sprintf("import-repo-%d-%d", gi, ri),
			Value: repo.FullName(), Name: repo.Name,
			Visibility: "public", SizeBytes: repo.SizeBytes, SizeLabel: importBytes(repo.SizeBytes),
			Selected: selected[strings.ToLower(repo.FullName())], Blocked: repo.Blocked != "",
		}
		if repo.Private {
			row.Visibility = "private"
		}
		switch {
		case repo.Archived:
			row.Flag = "archived"
		case repo.Fork:
			row.Flag = "fork"
		}
		if !repo.PushedAt.IsZero() {
			row.Pushed = agoLabel(repo.PushedAt, now)
		}
		row.Status, row.Reason = importBlockedReason(a, repo)
		if ri >= importChooseVisibleRows && !row.Selected {
			row.Hidden = true
			g.MoreCount++
		}
		g.Rows = append(g.Rows, row)
	}
	return g
}

// importRoleLine is the plan line's fixed part: the plan, and the viewer's
// place in the destination.
func importRoleLine(a GitHubImportAccount) string {
	var parts []string
	if a.Plan.Enforced {
		parts = append(parts, planTierLabel(a.Plan.Tier)+" plan")
	}
	switch {
	case !a.Org:
		parts = append(parts, "Your account")
	case a.NewOrg:
		parts = append(parts, "Created when you import, with you as owner")
	case a.Role == "":
		parts = append(parts, "You join as a member")
	case a.Role == "owner":
		parts = append(parts, "You are an owner")
	case a.Role == "admin":
		parts = append(parts, "You are an admin")
	default:
		parts = append(parts, "You are a member")
	}
	return strings.Join(parts, " · ")
}

// importBlockedReason is a blocked repository's chip and the one line that
// says why.
func importBlockedReason(a GitHubImportAccount, r GitHubImportRepo) (views.ImportChip, string) {
	switch r.Blocked {
	case ImportRepoImported:
		return views.ImportChip{Label: "Imported"}, ""
	case ImportRepoNameTaken:
		return views.ImportChip{Label: "Name taken", Tone: views.ToneRed},
			a.Namespace + "/" + r.Name + " already exists on GitStack and is not linked to this GitHub repository."
	case ImportRepoTooLarge:
		limit := "This server allows " + importBytes(a.Plan.RepoCapBytes) + " per repository."
		if a.Plan.RepoCapIsPlan {
			limit = planTierLabel(a.Plan.Tier) + " allows " + importBytes(a.Plan.RepoCapBytes) + " per repository."
		}
		return views.ImportChip{Label: "Too large", Tone: views.ToneRed},
			"GitHub reports " + importBytes(r.SizeBytes) + ". " + limit
	case ImportRepoNameInvalid:
		return views.ImportChip{Label: "Unsupported", Tone: views.ToneRed}, "GitStack can't use this repository's name."
	case ImportRepoNotAdmin:
		return views.ImportChip{Label: "Admins only", Tone: views.ToneGray},
			"You need admin access to " + r.FullName() + " on GitHub to import it."
	case ImportRepoTrialEnded:
		return views.ImportChip{Label: "Trial ended", Tone: views.ToneRed},
			"The trial of private repos in " + a.Namespace + " has ended. Buy a plan to import private repos."
	}
	return views.ImportChip{}, ""
}

// importBytes is a size the way the import page prints it: KB under a
// megabyte, whole MB under a gigabyte, then GB with one decimal ("1.8 GB",
// "1 GB"). import-github.js formats the same way.
func importBytes(n int64) string {
	const kb, mb, gb = 1 << 10, 1 << 20, 1 << 30
	switch {
	case n <= 0:
		return ""
	case n < mb:
		return strconv.FormatInt(max(1, (n+kb/2)/kb), 10) + " KB"
	case n < gb:
		return strconv.FormatInt((n+mb/2)/mb, 10) + " MB"
	default:
		s := strconv.FormatFloat(float64(n)/gb, 'f', 1, 64)
		return strings.TrimSuffix(s, ".0") + " GB"
	}
}
