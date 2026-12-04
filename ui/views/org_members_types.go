package views

import "net/url"

// The org's members page, /{org}/-/members: every member as a searchable,
// paged table with their role, for orgs that outgrow the org home's Members
// panel. Shown to the org's members and site admins.

// Member role tabs. "" lists every member.
const (
	OrgMembersRoleOwner  = "owner"
	OrgMembersRoleAdmin  = "admin"
	OrgMembersRoleMember = "member"
)

// Sort orders. "" sorts by role, then handle.
const (
	OrgMembersSortRole   = "role"
	OrgMembersSortName   = "name"
	OrgMembersSortJoined = "joined"
)

// OrgMembersTableTarget is the id of the swappable table region.
const OrgMembersTableTarget = "org-members-list"

// OrgMembersURL is an org's members page.
func OrgMembersURL(org string) string {
	return "/" + url.PathEscape(org) + "/-/members"
}

// OrgMembersPageData is the whole page.
type OrgMembersPageData struct {
	Org  string
	CSRF string
	// ManageURL links to the org settings' member management for viewers
	// who may change membership; "" hides it.
	ManageURL string
	// LeaveURL is where a member posts to leave the org; "" hides Leave
	// (a site admin viewing an org they don't belong to). LeaveBlocked is
	// why Leave is disabled, "" when it isn't.
	LeaveURL     string
	LeaveBlocked string
	// Error is a failed leave, shown above the table; "" shows nothing.
	Error string
	List  OrgMembersTable
}

// OrgMembersLeaveURL is where a member posts to leave org.
func OrgMembersLeaveURL(org string) string {
	return OrgMembersURL(org) + "/leave"
}

// OrgMembersTable is the table region plus the role tabs that frame it.
type OrgMembersTable struct {
	// BaseURL is the page; URL is the current view (role, search, sort,
	// page).
	BaseURL string
	URL     string
	Role    string
	Query   string
	Sort    string
	Roles   []StacksTab
	Rows    []OrgMembersRow
	// Page is 1-based and clamped into [1, TotalPages]. Total counts the
	// members matching the role and search; From and To are the 1-based
	// positions of the first and last visible rows (0 when empty).
	Page         int
	TotalPages   int
	Total        int
	From         int
	To           int
	Pages        []DashboardPageLink
	PrevURL      string
	NextURL      string
	EmptyMessage string
}

// OrgMembersRow is one member.
type OrgMembersRow struct {
	Handle      string
	DisplayName string // "" when the user has none
	AvatarURL   string // "" renders the initial fallback
	Role        string
	You         bool
	// Joined is when they joined the org, relative ("3w ago"); JoinedTitle
	// is the full timestamp for its tooltip. Both "" when unknown.
	Joined      string
	JoinedTitle string
}
