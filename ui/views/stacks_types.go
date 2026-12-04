package views

// The repo's stacks page, /{ns}/{name}/stacks: every stack in the repo as a
// searchable, filterable, paged table, for repos that outgrow the repo
// home's Open stacks card.

// Stack states, the page's underline tabs. All, the default, lists every
// stack whatever its state.
const (
	StacksStateAll       = "all"
	StacksStateOpen      = "open"
	StacksStateLanded    = "landed"
	StacksStateAbandoned = "abandoned"
)

// Open-stack filters, the toolbar's chips. "" lists every open stack.
const (
	StacksFilterMine    = "mine"
	StacksFilterReview  = "review"
	StacksFilterReady   = "ready"
	StacksFilterBlocked = "blocked"
	StacksFilterStale   = "stale"
)

// Sort orders. "" sorts by last update.
const (
	StacksSortUpdated = "updated"
	StacksSortCreated = "created"
	StacksSortSize    = "size"
)

// StacksListTarget is the id of the swappable table region.
const StacksListTarget = "stacks-list"

// RepoStacksURL is a repo's stacks page.
func RepoStacksURL(ns, name string) string {
	return "/" + ns + "/" + name + "/stacks"
}

// StacksPageData is the whole page.
type StacksPageData struct {
	Namespace string
	Name      string
	CSRF      string
	List      StacksList
}

// StacksList is the table region plus the tabs and chips that frame it.
type StacksList struct {
	// BaseURL is the page, "/<ns>/<name>/stacks"; URL is the current view
	// (state, filter, search, sort, page), which a live refresh reloads.
	BaseURL string
	URL     string
	// Namespace and Name are the repo, which keys the stack card slots.
	Namespace string
	Name      string
	State     string
	Filter    string
	Query     string
	Sort      string
	States    []StacksTab
	// Filters are the open-stack chips; empty on every tab but Open.
	Filters []StacksTab
	Rows    []StacksRow
	// Page is 1-based and clamped into [1, TotalPages]. Total counts the
	// stacks matching the state, filter, and search; From and To are the
	// 1-based positions of the first and last visible rows (0 when empty).
	Page       int
	TotalPages int
	Total      int
	From       int
	To         int
	Pages      []DashboardPageLink
	PrevURL    string
	NextURL    string
	// CardsURL loads the visible rows' stack cards (RepoStackCards);
	// "" when no row has one.
	CardsURL string
	// EventsURL is the repo-wide event stream a live refresh listens on.
	EventsURL    string
	EmptyMessage string
}

// StacksTab is one state tab or filter chip.
type StacksTab struct {
	Key    string
	Label  string
	Title  string
	URL    string
	Count  int
	Active bool
}

// StacksRow is one stack.
type StacksRow struct {
	// Group feeds the status chip and the stack card exactly as on the repo
	// home: reviews bottom-up, description, and last push.
	Group  RepoHomeBranchGroup
	State  string
	Author HistoryPerson
	// Snippet is the description's first paragraph, one line.
	Snippet string
	Reviews int
	// Approved counts the reviews that meet the approval policy with at
	// least one LGTM, for the LGTM column.
	Approved int
	// Threads counts open threads across the stack's reviews; -1 when
	// unknown (a landed or abandoned stack, or a failed read).
	Threads int
	// Status is the row's state in words (StacksStatus*), and what the
	// phone layout shows in place of the columns.
	Status string
	// StatusText, when set, words Status more precisely for display (a
	// Needs LGTM row under the repo's approval policy: "Needs 1 more
	// LGTM", "Waiting on dev2"); StatusTitle is its tooltip.
	StatusText  string
	StatusTitle string
	Updated     string
	// UpdatedTitle is the full timestamp for the Updated cell's tooltip.
	UpdatedTitle string
}

// Row statuses, in the order the page picks them.
const (
	StacksStatusRebase    = "Needs rebase"
	StacksStatusFailing   = "Checks failing"
	StacksStatusNeedsYou  = "Needs your review"
	StacksStatusReady     = "Ready to land"
	StacksStatusRunning   = "CI running"
	StacksStatusNeedsLGTM = "Needs LGTM"
	StacksStatusChecks    = "Waiting on checks"
	StacksStatusLanded    = "Landed"
	StacksStatusAbandoned = "Abandoned"
)
