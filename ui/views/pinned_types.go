package views

// View models for pinned repositories: the tiles a user's own dashboard
// shows above its table (with the Customize popover that edits them) and
// the read-only tiles their home shows visitors. Templates live in
// pinned.templ.

// PinnedSectionID is the dashboard section's element id, the target its
// Save swaps.
const PinnedSectionID = "dashboard-pins"

// PinnedSection is one page's pinned repositories.
type PinnedSection struct {
	// Tiles are the pins the viewer may see, in pin order.
	Tiles []PinnedTile
	// Owner marks the dashboard's own section: a Customize popover, and an
	// empty state while nothing is pinned. A visitor's section is
	// read-only and the page leaves it out when Tiles is empty.
	Owner bool
	// Demo renders the owner's controls inert, like the demo's others.
	Demo bool
	// Action is where the popover's Save posts the new list.
	Action string
	// Choices are the repos the owner may pin, pinned ones first in pin
	// order, the rest by last push.
	Choices []PinChoice
	// Max is how many repos may be pinned.
	Max int
}

// PinnedTile is one pinned repository: its name, stars, one status line,
// and the open review count and last push.
type PinnedTile struct {
	// Name is the repo's name, qualified with its namespace when that is
	// not the page's.
	Name    string
	URL     string
	Private bool
	// Stars is the linked public GitHub repository's star count; 0 hides
	// it.
	Stars       int
	OpenReviews int
	// LastPush is the newest branch tip's relative age ("2h ago"), ""
	// for a repo with no branches; LastPushTitle is the absolute time.
	LastPush      string
	LastPushTitle string
	// Attention is the open stack that needs the owner most, on the
	// owner's own dashboard; nil otherwise. It takes the status line
	// over Landed.
	Attention *PinnedAttention
	// Landed is the repo's most recently landed review; nil when nothing
	// has landed.
	Landed *PinnedLanded
}

// PinnedAttention is an open stack that waits on the owner: the stack's
// reviews as its chip reads them, why it waits, and where it opens.
type PinnedAttention struct {
	Stack RepoHomeBranchGroup
	// Status is DashboardStackNeedsYou, DashboardStackFailing or
	// DashboardStackReady.
	Status string
	// URL opens the stack's first review needing attention.
	URL string
}

// PinnedLanded is a repo's most recently landed review and how long ago
// it landed.
type PinnedLanded struct {
	Review RepoHomeReview
	// Age is the land's short relative age ("2h"); AgeTitle the absolute
	// time.
	Age      string
	AgeTitle string
}

// PinChoice is one row of the Customize popover.
type PinChoice struct {
	// ID is the repo's stable id, which Save posts.
	ID      string
	Name    string
	Private bool
	Stars   int
	Pinned  bool
}
