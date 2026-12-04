package views

// ContributionChart is a user home's contribution chart island: its chunk,
// the bootstrap that mounts it, their modulepreloads, and its props. A nil
// *ContributionChart renders nothing.
type ContributionChart struct {
	Src          string
	BootstrapSrc string
	Preloads     []string
	Props        ContributionChartProps
}

// ContributionChartProps is the island's props, the contract with
// ui/widgets/contribution-chart (model.ts ContributionChartProps).
type ContributionChartProps struct {
	Handle string `json:"handle"`
	// Self is true when the viewer is the owner.
	Self bool `json:"self"`
	// Start is the first day, a Sunday; Today is the owner's local today;
	// Joined is the owner's local signup date. All "YYYY-MM-DD". Start
	// can be before Joined: it reaches back to the owner's first commit
	// (at most five years), and days before Joined hold only commits.
	Start  string `json:"start"`
	Today  string `json:"today"`
	Joined string `json:"joined"`
	// Days has one entry per day from Start through Today:
	// [pushes, lands, approvals, stacks, deepStacks, commits], summed over
	// the repos the viewer can read. Activity mode draws the first five;
	// Commits mode draws commits, the non-merge commits the owner
	// authored on the repos' default branches. The two are never added.
	Days [][6]int `json:"days"`
	// Mode is the mode the chart opens on, "activity" or "commits": the
	// owner's choice in settings, the same for every viewer. A viewer's
	// switch lasts for that page view.
	Mode string `json:"mode"`
	// TimeZone is the owner's stored IANA zone, "" when unknown.
	TimeZone string `json:"timeZone"`
	// TimeZoneURL is where the island posts the browser's zone when it
	// differs; set only for the owner.
	TimeZoneURL string `json:"timeZoneURL"`
	// Collapsed is the viewer's folded state, so the page renders that
	// state first: true unless the gs_contrib_collapsed cookie the island
	// writes says "0" (the viewer unfolded it).
	Collapsed bool `json:"collapsed"`
}
