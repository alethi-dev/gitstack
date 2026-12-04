package server

import (
	"context"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The global search's "Go to" group: short keywords that jump to a page or
// run a bar action ("me" for the dashboard, "billing", "dark"). It is a
// static table matched in memory, shown above the other groups under the
// All chip only.
//
// A query matches an entry when, trimmed and lowercased, it equals one of
// the entry's aliases, or is at least navGoToMinPrefix characters long and
// a prefix of one. Shorter queries match exactly only, so "me" is the
// dashboard alone rather than also "merged", and "co" offers nothing until
// it reads "com" or "cod". Entries match in table order; the group shows at
// most navGoToMax rows.

// navGoToMax caps the Go to group.
const navGoToMax = 4

// navGoToMinPrefix is the shortest query that matches by prefix; anything
// shorter must equal an alias.
const navGoToMinPrefix = 3

// navGoToEnv is what the table's targets and gates read.
type navGoToEnv struct {
	viewer *users.User
	// repo is the page's repo, readable by the viewer; nil off a repo page.
	repo *registry.Repo
	// invites is set when the server runs the invites feature (/settings
	// has no Invites section without it).
	invites bool
	// issues reports whether the viewer sees an issue tracker of repo; lazy,
	// like hasBranch, so only an Issues match pays the tracker read.
	issues func() bool
	// siteBase is where the docs row points (views.SiteBase).
	siteBase string
	// hasBranch reports whether rec has a branch named branch; the code row
	// only shows when the default branch exists (an empty repo has no tree).
	hasBranch func(rec *registry.Repo, branch string) bool
}

// navGoToEntry is one row of the table.
type navGoToEntry struct {
	label string
	// sub is muted text after the label that tells apart two rows with
	// one label (History: landed reviews, History: commits).
	sub     string
	aliases []string
	icon    string
	hint    func(e navGoToEnv) string
	// url builds the target; nil for a theme row.
	url      func(e navGoToEnv) string
	noBoost  bool
	external bool
	action   string
	theme    string
	// show gates the entry; nil shows it to every signed-in viewer.
	show func(e navGoToEnv) bool
}

func navGoToFixed(s string) func(navGoToEnv) string {
	return func(navGoToEnv) string { return s }
}

func navGoToRepoHint(e navGoToEnv) string {
	return e.repo.QualifiedName()
}

func navGoToInRepo(suffix string) func(navGoToEnv) string {
	return func(e navGoToEnv) string {
		return navRepoURL(e.repo.Namespace, e.repo.Name) + suffix
	}
}

func navGoToHasRepo(e navGoToEnv) bool { return e.repo != nil }

// navGoToDashboardURL is the viewer's dashboard: their own namespace page
// (/dashboard only redirects there).
func navGoToDashboardURL(e navGoToEnv) string {
	return "/" + url.PathEscape(e.viewer.Handle)
}

// navGoToTable lists every entry in match order. Settings, docs, and admin
// pages are full document loads (hx-boost="false"), as in the account menu;
// the settings rows jump to their section of the one /settings page.
var navGoToTable = []navGoToEntry{
	{
		label: "Dashboard", aliases: []string{"me", "my", "home", "dashboard", "dash"},
		icon: views.NavGoToIconHome, hint: navGoToFixed("Your repos and queue"),
		url: navGoToDashboardURL,
	},
	{
		label: "Your queue", aliases: []string{"queue", "inbox", "todo"},
		icon: views.NavGoToIconInbox, hint: navGoToFixed("What waits on you"),
		url: func(e navGoToEnv) string {
			return dashboardReviewsURL(navGoToDashboardURL(e), dashboardReviewQuery{})
		},
		// Unboosted so shell.js can swap the navigation for opening the
		// queue popover: htmx's boost handler would fire first.
		action: views.NavGoToQueue, noBoost: true,
	},
	{
		label: "Settings", aliases: []string{"settings", "account", "prefs", "preferences", "github"},
		icon: views.NavGoToIconSettings, hint: navGoToFixed("Account"),
		url: navGoToFixed("/settings"), noBoost: true,
	},
	{
		label: "Billing and plan", aliases: []string{"billing", "plan", "upgrade", "subscription"},
		icon: views.NavGoToIconBilling, hint: navGoToFixed("Account"),
		url: navGoToFixed("/settings#billing"), noBoost: true,
	},
	{
		label: "Devices", aliases: []string{"devices", "tokens", "sessions"},
		icon: views.NavGoToIconDevices, hint: navGoToFixed("Account"),
		url: navGoToFixed("/settings#devices"), noBoost: true,
	},
	{
		label: "Invites", aliases: []string{"invites", "invite"},
		icon: views.NavGoToIconInvite, hint: navGoToFixed("Account"),
		url: navGoToFixed("/settings#invites"), noBoost: true,
		show: func(e navGoToEnv) bool { return e.invites },
	},
	{
		label: "Docs", aliases: []string{"docs", "help", "documentation"},
		icon: views.NavGoToIconDocs, hint: navGoToFixed("Guides and reference"),
		url:     func(e navGoToEnv) string { return e.siteBase + views.DocsHomeHref() },
		noBoost: true, external: true,
	},
	{
		label: "Send feedback", aliases: []string{"feedback", "bug", "report"},
		icon: views.NavGoToIconFeedback, hint: navGoToFixed("Opens here"),
		url: navGoToFixed("/_feedback"), action: views.NavGoToFeedback,
	},
	{
		label: "Feedback board", aliases: []string{"board", "feedback", "feature", "features", "ideas", "requests", "bugs"},
		icon: views.NavGoToIconIdea, hint: navGoToFixed("Public requests and bugs"),
		url: navGoToFixed("/_feedback/board"),
	},
	{
		label: "Admin", aliases: []string{"admin"},
		icon: views.NavGoToIconAdmin, hint: navGoToFixed("Site admin"),
		url: navGoToFixed("/admin"), noBoost: true,
		show: func(e navGoToEnv) bool { return e.viewer.IsAdmin },
	},
	{
		label: "Dark theme", aliases: []string{"dark", "theme"},
		icon: views.NavGoToIconDark, hint: navGoToFixed("Theme"),
		action: views.NavGoToTheme, theme: views.NavGoToThemeDark,
	},
	{
		label: "Light theme", aliases: []string{"light", "theme"},
		icon: views.NavGoToIconLight, hint: navGoToFixed("Theme"),
		action: views.NavGoToTheme, theme: views.NavGoToThemeLight,
	},
	// The page's repo. There is no branch list page (only per-branch
	// pages), so "branches" jumps to the repo home's Open stacks panel,
	// which every repo home renders.
	{
		label: "Branches", aliases: []string{"branches"},
		icon: views.NavGoToIconBranches, hint: navGoToRepoHint,
		url: navGoToInRepo("#" + views.RepoStacksAnchor), show: navGoToHasRepo,
	},
	{
		label: "Stacks", aliases: []string{"stacks"},
		icon: views.NavGoToIconBranches, hint: navGoToRepoHint,
		url: navGoToInRepo("/stacks"), show: navGoToHasRepo,
	},
	// The repo's history: its landed reviews, and the commits view of
	// the same history. "history" offers both.
	{
		label: "History", sub: "landed reviews", aliases: []string{"history", "landed", "merged"},
		icon: views.NavGoToIconHistory, hint: navGoToRepoHint,
		url: navGoToInRepo("/history"), show: navGoToHasRepo,
	},
	{
		label: "History", sub: "commits", aliases: []string{"commits", "history"},
		icon: views.NavGoToIconHistory, hint: navGoToRepoHint,
		url: navGoToInRepo("/history/commits"), show: navGoToHasRepo,
	},
	{
		label: "Issues", aliases: []string{"issues"},
		icon: views.NavGoToIconIssues, hint: navGoToRepoHint,
		url: navGoToInRepo("/issues"),
		// The issues pages exist only for a repo whose issues the viewer
		// may see in some tracker.
		show: func(e navGoToEnv) bool {
			return e.repo != nil && e.issues != nil && e.issues()
		},
	},
	{
		label: "Code", aliases: []string{"code", "files", "tree"},
		icon: views.NavGoToIconCode, hint: navGoToRepoHint,
		url: func(e navGoToEnv) string {
			return navRepoURL(e.repo.Namespace, e.repo.Name) + "/tree/" + url.PathEscape(e.repo.BaseBranch()) + "/"
		},
		show: func(e navGoToEnv) bool {
			return e.repo != nil && e.hasBranch != nil && e.hasBranch(e.repo, e.repo.BaseBranch())
		},
	},
}

// navGoToMatch returns the alias of aliases that q (trimmed, lowercased)
// matches, if any: an exact alias, or one q prefixes once q is at least
// navGoToMinPrefix characters.
func navGoToMatch(q string, aliases []string) (string, bool) {
	for _, a := range aliases {
		if a == q {
			return a, true
		}
	}
	if utf8.RuneCountInString(q) < navGoToMinPrefix {
		return "", false
	}
	for _, a := range aliases {
		if strings.HasPrefix(a, q) {
			return a, true
		}
	}
	return "", false
}

// navGoTo returns the Go to rows query matches for the viewer in env.
// Gates run only for entries whose alias matched, so a gate that reads git
// (the code row's branch check) costs nothing on other queries.
func navGoTo(env navGoToEnv, query string) []views.NavSearchGoTo {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" || env.viewer == nil {
		return nil
	}
	var out []views.NavSearchGoTo
	for _, entry := range navGoToTable {
		alias, ok := navGoToMatch(q, entry.aliases)
		if !ok || (entry.show != nil && !entry.show(env)) {
			continue
		}
		row := views.NavSearchGoTo{
			Label:    entry.label,
			Sub:      entry.sub,
			Alias:    alias,
			Hint:     entry.hint(env),
			Icon:     entry.icon,
			NoBoost:  entry.noBoost,
			External: entry.external,
			Action:   entry.action,
			Theme:    entry.theme,
		}
		if entry.url != nil {
			row.URL = entry.url(env)
		}
		out = append(out, row)
		if len(out) == navGoToMax {
			break
		}
	}
	return out
}

// navGoToEnvFor builds the table's environment for one search.
func (s *Server) navGoToEnvFor(ctx context.Context, viewer *users.User, repo *registry.Repo) navGoToEnv {
	return navGoToEnv{
		viewer:   viewer,
		repo:     repo,
		invites:  s.opts.Invites != nil,
		issues:   func() bool { return s.viewerSeesIssues(ctx, viewer, repo) },
		siteBase: views.SiteBase(ctx),
		hasBranch: func(rec *registry.Repo, branch string) bool {
			if err := gsrepo.Validate(rec.Namespace, rec.Name); err != nil {
				return false
			}
			_, err := s.history().ResolveCommit(ctx, rec.RepoID(), "refs/heads/"+branch)
			return err == nil
		},
	}
}
