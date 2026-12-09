package views

import (
	"encoding/hex"
	"net/url"
)

// View models for the signed-in viewer's own namespace home (the dashboard
// reached via /dashboard) and org homes, which share its layout. Other users'
// homes and the demo namespace keep rendering ReposPageData through Repos.

// Dashboard repo-list scopes. A scope is also any org handle the viewer
// belongs to; those tabs carry the handle itself.
const (
	DashboardScopeAll  = "all"
	DashboardScopeMine = "mine"
)

// Dashboard repo-list sort orders.
const (
	DashboardSortPush  = "push"
	DashboardSortName  = "name"
	DashboardSortStars = "stars"
)

// The dashboard table's page size follows the window: dashboard-fit.js
// saves the height the table has for rows below its column headers
// (DashboardFitCookie, in px), and the server fits as many rows of the
// view's height as that holds, within [DashboardMinPageSize,
// DashboardMaxPageSize]. Without the cookie a page holds the minimum.
const (
	DashboardFitCookie   = "gs_dash_fit"
	DashboardMinPageSize = 10
	DashboardMaxPageSize = 50
	// DashboardRepoRowPx and DashboardReviewRowPx are one row's height:
	// dashboardRepoRow's h-[52px], and dashboardReviewRow's min-h-[60px]
	// plus its bottom border.
	DashboardRepoRowPx   = 52
	DashboardReviewRowPx = 61
)

// DashboardRepoList is one server-rendered page of the dashboard repo table:
// the scope tabs (none on an org home, which is one namespace), the visible
// rows, and the pager. Every control is a real
// link built from BaseURL plus the list state, so the table works without JS
// and Back/Forward replay it.
type DashboardRepoList struct {
	// BaseURL is the page the list lives on, e.g. "/alice".
	BaseURL string
	Scope   string // DashboardScopeAll, DashboardScopeMine, or an org handle
	Query   string // case-insensitive substring filter on "ns/name"
	Sort    string // DashboardSortPush, DashboardSortName, or DashboardSortStars
	Tabs    []DashboardScopeTab
	Rows    []DashboardRepoRow
	// RepoCount counts every repo the table can list, ignoring scope and
	// filter: the header's repository count.
	RepoCount int
	// Page is 1-based and already clamped into [1, TotalPages]; PageSize is
	// how many rows a page holds.
	Page       int
	PageSize   int
	TotalPages int
	// Total counts the repos matching the scope and filter; From and To are
	// the 1-based positions of the first and last visible rows (0 when empty).
	Total int
	From  int
	To    int
	// Pages is the numbered pager, with Gap entries standing in for runs of
	// collapsed page numbers.
	Pages   []DashboardPageLink
	PrevURL string // "" on the first page
	NextURL string // "" on the last page
	// EmptyMessage explains an empty table (no repos at all, or none matching
	// the filter).
	EmptyMessage string
	// LiveURL is the viewer's own event stream and RowsURL the row
	// fragment, which redraw a row when something it shows changes
	// (dashboard-live.js); both "" where the table is static.
	LiveURL string
	RowsURL string
}

// DashboardScopeTab is one repo-list scope tab: All, Yours, or an org.
type DashboardScopeTab struct {
	Scope  string
	Label  string
	Count  int
	URL    string
	Active bool
	// Handle is the tab's namespace (initials square); "" for the All tab.
	Handle string
	Tint   int // namespace tint index, see dashboardTintClass
	// AvatarURL is the namespace owner's GitHub avatar, "" for none.
	AvatarURL string
}

// DashboardPageLink is one entry in the numbered pager.
type DashboardPageLink struct {
	Num     int
	URL     string
	Current bool
	// Gap marks an ellipsis standing in for collapsed page numbers.
	Gap bool
}

// DashboardRepoRow is one repository row in the dashboard table.
type DashboardRepoRow struct {
	// Contributor: the viewer has a lane on this repo, which is none of
	// theirs; the row says so with a Contributor pill.
	Contributor bool
	// Collaborator: the repo is in someone else's namespace and grants the
	// viewer a role there; the row says so with a Collaborator pill.
	Collaborator bool
	Namespace    string
	Name         string
	URL          string
	Visibility   string
	// Archived shows the archived tag.
	Archived bool
	// GitHubURL is the linked GitHub repository's web URL, "" when the repo
	// is not synced with GitHub.
	GitHubURL string
	// GitHubStars is the linked GitHub repository's star count, shown beside
	// the GitHub mark; 0 hides it.
	GitHubStars int
	Tint        int // namespace tint index, see dashboardTintClass
	// AvatarURL is the namespace owner's GitHub avatar, "" for none.
	AvatarURL string
	// IconURL is the repo's icon, drawn in place of the namespace's mark;
	// "" for none.
	IconURL string
	// LastPush is the relative age of the newest branch tip ("12m ago"), ""
	// for a repo with no branches yet.
	LastPush string
	// LastPushTitle is the absolute timestamp behind LastPush, for a hover
	// title.
	LastPushTitle string
	// Stacks are the first open stacks to show as chips, those needing the
	// viewer first; MoreStacks counts the rest, which MoreURL (the repo home)
	// lists.
	Stacks     []DashboardStackChip
	MoreStacks int
	MoreURL    string
	// Checks are the CI checks of the base branch's tip, shown as one
	// status linking to their list; none hides it.
	Checks BranchChecks
	// PolicyBroken is the base branch's "policy broken" state, nil when
	// its push(p) is fine.
	PolicyBroken *PolicyBroken
	// BaseTip is the base branch's tip commit whose checks Checks shows
	// (or Checks.CarriedFrom's land made), "" when it could not be read.
	// A live row redraws when a check on it changes.
	BaseTip string
}

// Dashboard stack chip statuses, which pick the chip's dot color.
const (
	DashboardStackNeedsYou = "you"
	DashboardStackFailing  = "fail"
	DashboardStackPending  = "pending"
	DashboardStackReview   = "review"
	DashboardStackReady    = "ready"
)

// DashboardStackChipCap is how many stack chips a repo row shows before
// collapsing the rest into a "+N" chip.
const DashboardStackChipCap = 2

// DashboardStackChip is one open stack in a repo row: a square framed chip
// with a status dot and the stack's branch name (a short identifier; the
// tooltip carries the title), opening the stack's first review needing
// attention (StackEntryReview).
type DashboardStackChip struct {
	Branch string
	URL    string
	Status string // one of the DashboardStack* statuses
	// Tooltip spells the chip out: title, status, approvals, and branch.
	Tooltip string
	// Tips are the tip commits of the stack's reviews, whose checks the
	// status reads.
	Tips []string
}

// DashboardPageData backs the viewer's own namespace home.
type DashboardPageData struct {
	CSRF        string
	Handle      string
	DisplayName string
	// AvatarURL is the viewer's GitHub avatar; "" renders the initials
	// fallback.
	AvatarURL string
	// Table is the page's one table: the repositories or the reviews.
	Table DashboardTable
	// Orgs lists the org namespaces the viewer belongs to, by handle.
	Orgs []DashboardOrg
	// ShowOrganizations gates the Organizations card: the viewer belongs to
	// an org or may create one, or the page is the demo.
	ShowOrganizations bool
	// CanCreateOrg enables the lazy-loading "New organization" creator.
	CanCreateOrg    bool
	OrgCreate       ReposPageOrgCreate
	CanImportGitHub bool
	GitHubImport    ReposPageGitHubImport
	CanCreateGitHub bool
	GitHubCreate    ReposPageGitHubCreate
	// ReadOnlyBanner and GraceBanner carry the billing banners; at
	// most one is non-nil.
	ReadOnlyBanner *ReadOnlyBannerData
	GraceBanner    *GraceBannerData
	// DemoMode renders the demo user's home for every visitor: the tour
	// launcher shows, the GitHub import/create forms are inert, and a
	// strip says whose home this is.
	DemoMode bool
	// Contributions is the viewer's contribution chart, nil for none.
	Contributions *ContributionChart
	// Pinned is the viewer's pinned repositories, nil when pins are not
	// available.
	Pinned *PinnedSection
}

// OrgHomePageData backs an org namespace home (/{org}) in the dashboard
// layout: a compact header, the dashboard table (the Reviews view for
// members only), and the stack legend.
type OrgHomePageData struct {
	CSRF        string
	Handle      string
	DisplayName string
	// AvatarURL is the org's GitHub avatar; "" renders the initials fallback.
	AvatarURL string
	// Role is the viewer's org role ("owner" | "admin" | "member"), "" when
	// they are not a member.
	Role string
	// Table is the org's repo table; for members it switches to the
	// Reviews view of their queue and stacks in the org's repos.
	Table DashboardTable
	// SettingsURL links to the org settings page for viewers who may manage
	// the org; "" hides it.
	SettingsURL string
	// ConnectGitHubURL lets a signed-in non-member connect GitHub; an admin
	// of the GitHub org joins when they do. "" hides it.
	ConnectGitHubURL string
	// AskOwnerToAdd tells a non-member whose GitHub account sees the org's
	// App installation that an org owner must add them: only admins of
	// the GitHub org join on their own.
	AskOwnerToAdd bool
	// Members are the first orgHomeMembersCap members, owners first, for
	// viewers who may see the membership (members and site admins); nil
	// hides the panel. MemberCount is the whole membership and MembersURL
	// the members page listing it.
	Members     []OrgHomeMember
	MemberCount int
	MembersURL  string
	// The GitHub import/create header buttons, only for viewers who may
	// create repos in the org.
	CanImportGitHub bool
	GitHubImport    ReposPageGitHubImport
	CanCreateGitHub bool
	GitHubCreate    ReposPageGitHubCreate
	// ReadOnlyBanner and GraceBanner carry the billing banners; at
	// most one is non-nil.
	ReadOnlyBanner *ReadOnlyBannerData
	GraceBanner    *GraceBannerData
}

// OrgHomeMember is one user in the org home's Members panel, linking to
// their own page. Roles and the rest live on the members page.
type OrgHomeMember struct {
	Handle    string
	AvatarURL string // "" renders the initial fallback
	You       bool
}

// DashboardOrg is one org in the dashboard's Organizations card.
type DashboardOrg struct {
	Handle    string
	Role      string // "owner" | "admin" | "member"
	RepoCount int    // repos there the viewer can read
	Tint      int
	AvatarURL string // the org's GitHub avatar, "" for none
}

// Dashboard queue reasons, in priority order.
const (
	DashboardQueueLand         = "land"
	DashboardQueueFail         = "fail"
	DashboardQueueUncovered    = "uncovered"
	DashboardQueueRequested    = "requested"
	DashboardQueueUpdated      = "updated"
	DashboardQueueContribution = "contribution"
	DashboardQueueUnreviewed   = "unreviewed"
)

// Dashboard views: the one table on a namespace home shows either the
// repositories or the reviews (the viewer's queue and their stacks).
const (
	DashboardViewRepos   = "repos"
	DashboardViewReviews = "reviews"
)

// Reviews-view filters, in chip order. The default is Needs you.
const (
	DashboardReviewsNeedsYou = "needs"
	DashboardReviewsMine     = "mine"
	DashboardReviewsWaiting  = "waiting"
	DashboardReviewsOpen     = "open"
	DashboardReviewsLanded   = "landed"
)

// Reviews-view sort orders: queue priority (the default) or last update.
const (
	DashboardReviewsSortPriority = "priority"
	DashboardReviewsSortUpdated  = "updated"
)

// Action button tones in a Reviews row.
const (
	DashboardActionPrimary   = "primary"
	DashboardActionSecondary = "secondary"
	DashboardActionQuiet     = "quiet"
)

// DashboardReviewList is one server-rendered page of the Reviews view: the
// filter chips (counted over the viewer's whole working set), the visible
// rows, and the pager. Like the repo table, every control is a real link
// built from BaseURL plus the list state.
type DashboardReviewList struct {
	BaseURL string
	Filter  string // one of the DashboardReviews* filters
	Query   string // text filter: title, branch, repo, or an R-id
	Sort    string // DashboardReviewsSortPriority or DashboardReviewsSortUpdated
	Filters []DashboardReviewFilterTab
	Rows    []DashboardReviewRow
	// Page is 1-based and clamped into [1, TotalPages]; Total counts the
	// stacks matching the filter and text; From and To place the visible
	// rows (0 when empty).
	Page         int
	PageSize     int
	TotalPages   int
	Total        int
	From         int
	To           int
	Pages        []DashboardPageLink
	PrevURL      string
	NextURL      string
	EmptyMessage string
	// CardsURL loads the visible rows' stack cards in one request; "" when
	// no row has one.
	CardsURL string
	// LiveURL is the viewer's event stream and RowsURL the row fragment
	// (DashboardReviewRowsPath) dashboard-live.js redraws rows from when
	// their checks or reviews change; both "" where the rows stay static
	// (the demo, an org home).
	LiveURL string
	RowsURL string
	// Lead is the key ("ns/name:branch") of the row whose action can be
	// the page's one primary button: the first row of the first page in
	// priority order; "" otherwise.
	Lead string
}

// DashboardReviewFilterTab is one filter chip of the Reviews view.
type DashboardReviewFilterTab struct {
	Key    string
	Label  string
	Count  int
	URL    string
	Active bool
}

// DashboardReviewRow is one stack (or a branch with commits not yet in a
// review) in the Reviews view.
type DashboardReviewRow struct {
	Namespace string
	Name      string
	Tint      int // namespace tint index, see dashboardTintClass
	// AvatarURL is the namespace owner's GitHub avatar, "" for none.
	AvatarURL string
	Branch    string
	// Group feeds the stack chip and the hover card exactly as on the repo
	// home: the reviews bottom-up, the top one carrying the CI state. No
	// reviews means a branch with only uncovered commits.
	Group RepoHomeBranchGroup
	// Landed marks a recently landed stack: its chip is the landed one and
	// it has no card.
	Landed bool
	// Title and TitleURL are line one's link: the top review's title,
	// opening the review needing attention (StackEntryReview).
	Title    string
	TitleURL string
	// Detail is line two after the branch: the queue item's detail, or
	// where the stack stands and its approval note ("waiting on bob · R2:
	// needs an LGTM").
	Detail string
	// Age is compact ("3h"), AgeTitle its timestamp.
	Age        string
	AgeTitle   string
	Action     string
	ActionURL  string
	ActionTone string // one of the DashboardAction* tones
	// Card reports that the row opens a stack card on hover or focus.
	Card bool
	// CardGroup, when set, is the stack card rendered into the row's slot
	// at once; a page leaves it nil and loads the cards lazily.
	CardGroup *RepoHomeBranchGroup
	// In lists the filters (DashboardReviews*) the row's stack counts
	// under, so a live redraw can move the chips' counts with it.
	In []string
}

// DashboardViewSwitch is the table heading: Repositories | Reviews, each a
// link to its view with its count. ReviewCount is the Needs you count.
type DashboardViewSwitch struct {
	View        string
	RepoCount   int
	ReviewCount int
	ReposURL    string
	ReviewsURL  string
}

// DashboardTableTarget is the id of the table section a view switch swaps.
const DashboardTableTarget = "dashboard-table"

// DashboardTable is the dashboard's one table in its current view. Switch
// is the Repositories | Reviews heading; its zero value (an org home a
// visitor is not a member of) leaves the plain Repositories heading and
// the repo table alone.
type DashboardTable struct {
	View    string // DashboardViewRepos or DashboardViewReviews
	Switch  DashboardViewSwitch
	Repos   DashboardRepoList
	Reviews DashboardReviewList
}

// DashboardStackCard is one Reviews row's stack card: the repo, which keys
// the card's slot, and the stack as the repo home's card reads it.
type DashboardStackCard struct {
	Namespace string
	Name      string
	Group     RepoHomeBranchGroup
}

// DashboardReviewRowsPath serves Reviews rows for live redraws: one
// out-of-band swap per named stack ("s=ns/name:branch").
const DashboardReviewRowsPath = "/-/dashboard/review-rows"

// DashboardRepoRowsPath serves Repositories rows for live redraws: one
// out-of-band swap per named repo ("r=ns/name").
const DashboardRepoRowsPath = "/-/dashboard/repo-rows"

// DashboardRepoRowID is the element id of the Repositories row for a
// repo, which a live redraw swaps.
func DashboardRepoRowID(ns, name string) string {
	return "dashboard-repo-" + hex.EncodeToString([]byte(ns+"/"+name))
}

// DashboardEventsURL is the viewer's own event stream, on the repos of
// their dashboard.
const DashboardEventsURL = "/api/v1/me/events"

// DashboardReviewKey is how a Reviews row names its stack:
// "ns/name:branch".
func DashboardReviewKey(ns, name, branch string) string {
	return ns + "/" + name + ":" + branch
}

// DashboardReviewRowID is the element id of the Reviews row for a stack,
// which a live redraw swaps.
func DashboardReviewRowID(ns, name, branch string) string {
	return "dashboard-review-" + hex.EncodeToString([]byte(DashboardReviewKey(ns, name, branch)))
}

// DashboardStackCardsURL loads the stack cards of the named stacks, each
// "ns/name:branch", in one request.
func DashboardStackCardsURL(stacks []string) string {
	return "/-/dashboard/stack-cards?" + url.Values{"s": stacks}.Encode()
}
