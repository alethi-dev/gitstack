package views

// History page view models. The page lives at /{ns}/{name}/history (the
// Reviews tab) and /{ns}/{name}/history/commits (the Commits tab); both tabs
// share the header, the day grouping, and the landed-together rail.

// History tabs.
const (
	HistoryTabReviews = "reviews"
	HistoryTabCommits = "commits"
)

// HistoryRail positions a row on the landed-together rail. Every row is the
// same filled dot. A row that landed alone has no line (HistoryRailSolo).
// On the Reviews tab a landed-together group's line starts at the marker on
// its caption row, so its rows are all HistoryRailMiddle but the last
// (HistoryRailBottom); on the Commits tab a run starts at its first row
// (HistoryRailTop).
const (
	HistoryRailSolo   = ""
	HistoryRailTop    = "top"
	HistoryRailMiddle = "mid"
	HistoryRailBottom = "bot"
)

// HistoryPerson is one person cell (avatar + handle). An empty Handle renders
// as a plain "-": a review landed before GitStack recorded who landed it.
// Automerge marks the automerge lander, which has no user behind it.
type HistoryPerson struct {
	Handle    string
	AvatarURL string
	Automerge bool
}

// Name is the label a person cell shows: the handle, or "auto-merge" for the
// automerge lander (whose Handle stays "automerge", the filter key).
func (p HistoryPerson) Name() string {
	if p.Automerge {
		return "auto-merge"
	}
	return p.Handle
}

// HistoryBranchOption is one entry in the header's branch picker.
type HistoryBranchOption struct {
	Name     string
	URL      string
	Selected bool
}

// HistoryHeader is the shared page chrome: title, branch pill, and the two
// underline tabs with their counts.
type HistoryHeader struct {
	Namespace    string
	Name         string
	CSRF         string
	Branch       string
	Branches     []HistoryBranchOption
	Tab          string // HistoryTabReviews | HistoryTabCommits
	ReviewsURL   string
	CommitsURL   string
	ReviewsCount int // landed reviews on Branch
	CommitsCount int // commits reachable from Branch
}

// HistoryReviewRow is one landed review on the Reviews tab.
type HistoryReviewRow struct {
	ReviewID  string
	ReviewURL string
	Title     string
	Author    HistoryPerson
	LandedBy  HistoryPerson
	SHA       string // full landed commit SHA ("" when none was recorded)
	ShortSHA  string
	CommitURL string
	// Time is the land time ("15:04" UTC), shown on the row only when the
	// review landed alone; a landed-together group shows it on its caption
	// instead. At is the RFC3339 instant history.js localizes it from.
	Time      string
	TimeTitle string // full timestamp for the hover title
	At        string
	Rail      string // HistoryRail*
	// Extra marks a row past the fourth in a collapsed group: hidden until
	// the group's "Show N more" control opens it.
	Extra bool
}

// HistoryReviewGroup is one land action: every review it landed, newest
// (top of the stack) first.
type HistoryReviewGroup struct {
	ID        string // DOM id, unique on the page
	Branch    string // the stack's branch
	BranchURL string // history filtered to that stack
	// StackURL opens the stack: its top review, whose Stack rail lists
	// every review of it.
	StackURL  string
	Time      string
	TimeTitle string
	At        string // RFC3339 land time (history.js groups days by it)
	Rows      []HistoryReviewRow
	// MoreCount is how many rows are Extra (0 when the group is not
	// collapsed).
	MoreCount int
}

// Together reports whether the group is several reviews landed in one land
// action (drawn with a caption row and a joined rail).
func (g HistoryReviewGroup) Together() bool { return len(g.Rows) > 1 }

// HistoryReviewDay is one day's land groups (a UTC day; history.js regroups
// by the viewer's days).
type HistoryReviewDay struct {
	Label   string // "Today", "Yesterday", "Sep 24"
	Date    string // "Saturday, Sep 26"
	Summary string // "26 landed"
	// Continued marks a day that began on the previous page: the load-more
	// fragment appends its groups without repeating the day header.
	Continued bool
	Groups    []HistoryReviewGroup
}

// HistoryReviewsData backs the Reviews tab and its load-more fragment.
type HistoryReviewsData struct {
	Header  HistoryHeader
	Side    HistorySide
	Filters HistoryFilters
	Jump    HistoryJump // live responses only
	Days    []HistoryReviewDay
	// Total is the number of landed reviews the current filters match.
	Total   int
	MoreURL string // next page ("" on the last page)
	// Buckets counts the matching reviews per 15 minutes (historyBuckets),
	// so history.js can count any local day: every zone's midnight falls on
	// a 15-minute UTC boundary.
	Buckets string
}

// HistoryCommitRow is one commit on the Commits tab.
type HistoryCommitRow struct {
	SHA       string
	ShortSHA  string
	CommitURL string
	Subject   string
	// ReviewID/ReviewURL name the landed review the commit came from ("" for
	// a commit that came from no review).
	ReviewID  string
	ReviewURL string
	Author    HistoryPerson
	Adds      string // "+12" ("" when git reports no stat, e.g. a merge)
	Dels      string // "-3"
	// Time is shown on the first commit of a landed-together run and on a
	// lone commit.
	Time      string
	TimeTitle string
	At        string // RFC3339 commit time (history.js localizes it)
	Rail      string // HistoryRail*
}

// HistoryCommitDay is one day's commits.
type HistoryCommitDay struct {
	Label     string
	Date      string
	Summary   string // "26 commits"
	Continued bool
	Rows      []HistoryCommitRow
}

// HistoryCommitsData backs the Commits tab and its load-more fragment.
type HistoryCommitsData struct {
	Header  HistoryHeader
	Side    HistorySide
	Filters HistoryFilters
	Jump    HistoryJump // live responses only
	Days    []HistoryCommitDay
	// Total is the number of commits the current filters match.
	Total   int
	MoreURL string
	// Truncated reports that the branch has more commits than the tab
	// reads, so filters only searched the newest ones.
	Truncated bool
	ScanMax   int
	// Buckets counts the matching commits per 15 minutes (historyBuckets).
	Buckets string
}

// HistoryFacetItem is one person row in a rail facet; clicking toggles the
// filter (URL is the view with it toggled).
type HistoryFacetItem struct {
	Label  string // a plain label instead of a person ("Not from a review")
	Person HistoryPerson
	Count  int
	URL    string
	On     bool
}

// HistoryFacet is a rail facet ("Landed by", "Author").
type HistoryFacet struct {
	Title string
	Items []HistoryFacetItem
}

// HistoryBar is one day in the rail's per-day strip.
type HistoryBar struct {
	Count    int
	Height   int // px, 4..56
	Title    string
	URL      string // the view filtered to this day (or unfiltered, if it is)
	Today    bool
	Selected bool // the day filter is this day
}

// HistorySide is the left rail: the per-day strip and the facets.
type HistorySide struct {
	StripTitle string // "Landed per day"
	StripFrom  string // first bar's date label, "Sep 13"
	StripTo    string // last bar's date label: "Today", or "Sep 12" paged back
	// StripOffset is how many days before today the last bar sits;
	// StripOlderURL / StripNewerURL page the strip a window back or forward
	// ("" when there is nothing older, or it already ends today).
	StripOffset   int
	StripOlderURL string
	StripNewerURL string
	Bars          []HistoryBar
	Facets        []HistoryFacet
	// The strip is rendered for UTC days; history.js redraws it for the
	// viewer's days from these: 15-minute buckets of the recent times, the
	// view's URL without a day or range, the selected day's start, and what
	// the bars count.
	StripBuckets string
	StripURL     string
	StripDay     string
	StripNoun    string
}

// HistoryHidden is a hidden form field carrying a filter the search box
// submits alongside the text.
type HistoryHidden struct {
	Name  string
	Value string
}

// HistoryChipOption is one entry in a filter chip's menu.
type HistoryChipOption struct {
	Label string
	URL   string
	On    bool
}

// HistoryFilters is the filter row above the list.
type HistoryFilters struct {
	Action      string // the tab's base URL (the form's action)
	Q           string
	Placeholder string
	Hidden      []HistoryHidden
	Active      bool   // any filter set
	ClearURL    string // the tab with every filter cleared
	DateLabel   string
	DateAt      string // RFC3339 start of the day filter (history.js labels it locally)
	DateOn      bool
	DateOptions []HistoryChipOption
	// ShowApproved adds the Approved-by chip (Reviews tab); its menu loads
	// from ApproversURL when first opened.
	// Path is the path filter ("" for none), shown as a removable chip.
	Path         string
	PathClearURL string
	// PathPickerURL loads the Path chip's suggestions (with no path set).
	PathPickerURL string
	ShowApproved  bool
	ApprovedLabel string
	ApprovedOn    bool
	ApproversURL  string
}

// HistoryApprovers is the Approved-by chip's menu.
type HistoryApprovers struct {
	Items []HistoryFacetItem
}

// HistoryPathOption is one suggestion in the Path chip's picker.
type HistoryPathOption struct {
	Path string
	Dir  bool
	URL  string // the view with this path filter applied
}

// HistoryPathOptions is the Path chip's suggestion list.
type HistoryPathOptions struct {
	Query string
	Items []HistoryPathOption
}

// HistoryJumpItem is one match in the jump dropdown.
type HistoryJumpItem struct {
	SHA       string // full SHA ("" for an open review)
	Match     string // the typed prefix of the short SHA (highlighted)
	Rest      string // the rest of the short SHA
	Subject   string // commit subject, or the review title
	CommitURL string
	ReviewID  string // the review it landed via ("" for none)
	ReviewURL string
	LandedBy  string // handle ("" when not recorded)
	When      string // "Sep 26 00:03" UTC; history.js localizes it from WhenAt
	WhenAt    string // RFC3339
	Status    string // the review's status, for an R-id jump
}

// HistoryJump is the "Jump to" dropdown under the filter box. Empty Items
// renders nothing (the dropdown closes).
type HistoryJump struct {
	Title  string // "Jump to commit" | "Jump to review"
	Query  string
	Review bool // an R-id jump: Enter opens the review
	Items  []HistoryJumpItem
}
