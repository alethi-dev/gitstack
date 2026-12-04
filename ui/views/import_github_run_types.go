package views

// The Review and Import steps of the Import from GitHub page.

// ImportReviewData is step 3: the selection preflighted per destination.
type ImportReviewData struct {
	ImportChrome
	Unconfigured bool
	Error        string
	ReconnectURL string
	// NewOrgs are the organizations the import creates.
	NewOrgs []ImportNewOrg
	Groups  []ImportReviewGroup
	// LeftOut lists what the import skips and why, one line per reason.
	LeftOut []ImportLeftOut
	// Repos is every repository that imports, as hidden form values.
	Repos      []string
	Count      int
	TotalBytes string
	Warnings   int
	// Pending: the Landing cells wait on GitHub; LandingURL is the deferred
	// fragment that fills them, the footer's warning count and the rail.
	Pending    bool
	LandingURL string
	BackURL    string
	ChangeURL  string
	SubmitURL  string
}

// ImportNewOrg is the callout for one org the import creates.
type ImportNewOrg struct {
	Login     string
	AvatarURL string
	// Plan is the line on its starting plan's limits.
	Plan string
}

// ImportReviewGroup is one destination namespace's preflight table.
type ImportReviewGroup struct {
	Namespace string
	AvatarURL string
	PlanName  string
	NewOrg    bool
	// Fit is the plan-fit line: repositories and storage after import.
	Fit  string
	Rows []ImportReviewRow
}

// ImportCheck is one preflight cell: a short verdict with its icon.
type ImportCheck struct {
	Label string
	// State is "ok", "warn", "bad", "unknown" or "info" (neutral, with Tip
	// behind an info icon); it picks the icon and color.
	State string
	Tip   string
}

// GitHubPlanHidesRulesTip explains the GitHub blocked state: GitHub won't
// share a free-plan private repo's branch rules.
const GitHubPlanHidesRulesTip = "GitHub only shares branch rules for private repos on paid GitHub plans (Pro, Team, Enterprise), so GitStack can't read them here."

// ImportReviewRow is one repository's preflight.
type ImportReviewRow struct {
	// Key identifies the row's Landing cell and detail row
	// (import-landing-<Key>, import-detail-<Key>) for the deferred
	// branch-rule fragment.
	Key     string
	Name    string
	Size    string
	Plan    ImportCheck
	NameChk ImportCheck
	Landing ImportCheck
	// Detail is a muted note under the row (a bypassed ruleset, a rule
	// GitStack couldn't read).
	Detail string
	// Blocking is set when GitHub's rules on the default branch will refuse
	// GitStack's land pushes.
	Blocking *ImportBlocking
	// Muted details are information rather than a warning.
	Muted bool
	// Blocked rows are shown dimmed and left out of the import.
	Blocked bool
}

// ImportBlocking is a repository's blocking branch rules and how to allow
// GitStack past them.
type ImportBlocking struct {
	Branch string
	Rules  []ImportRuleLine
	// Fix is the numbered "How to allow it" steps; FixID ties the
	// disclosure button to them.
	Fix   []ImportFixStep
	FixID string
	// ChecksToml is a ready-to-paste .gitstack/policy.toml [checks] table
	// requiring the status checks GitHub requires; "" when it requires none.
	ChecksToml string
}

// ImportRuleLine is one blocking rule: where it lives (Kind, "Ruleset" or
// "Branch protection", and the ruleset's Name) and what it asks for.
type ImportRuleLine struct {
	Kind string
	Name string
	Rule string
}

// ImportFixStep is one numbered step: text with an optional mono run, and
// an optional link.
type ImportFixStep struct {
	Before string
	Mono   string
	After  string
	Href   string
	Link   string
}

// ImportLeftOut is one line of the "Left out" card: the repositories and
// the reason they share.
type ImportLeftOut struct {
	Names  []string
	Reason string
}

// ImportProgressData is step 4: one batch, live.
type ImportProgressData struct {
	ImportChrome
	Region ImportProgressRegion
	Footer ImportProgressFooter
}

// ImportProgressRegion is the part of the batch page that refreshes while
// the batch runs.
type ImportProgressRegion struct {
	// URL is the batch page; while Live, the region polls it.
	URL  string
	Live bool
	// Poll is how often a live region refreshes: quickly while items run,
	// slowly while only the post-import syncs remain.
	Poll     string
	Started  string
	Total    int
	Segments []ImportSegment
	Legend   []ImportChip
	Rows     []ImportProgressRow
	// HeadsUp warns about imported repositories whose GitHub branch rules
	// will refuse GitStack's land pushes.
	HeadsUp []ImportHeadsUp
	// Complete is the finished batch's summary; nil while items run.
	Complete *ImportCompletion
}

// ImportCompletion is the finished batch: its counts and next steps.
type ImportCompletion struct {
	Title    string
	Took     string
	Imported int
	Failed   int
	Canceled int
	// OpenURL opens the one imported repository; "" when there are none
	// or several (each row has its own Open).
	OpenURL      string
	OpenLabel    string
	RetryURL     string
	DashboardURL string
}

// ImportSegment is one stretch of the progress bar.
type ImportSegment struct {
	Tone    SettingsTone
	Percent int
}

// ImportProgressRow is one item of the batch.
type ImportProgressRow struct {
	ID        string
	AvatarURL string
	// Org rows read as a sentence (OrgBefore, the org's name linked to
	// OrgHref once it exists, OrgAfter) instead of a repository.
	Org       bool
	OrgBefore string
	OrgName   string
	OrgHref   string
	OrgAfter  string
	// Icon is "done", "failed", "running", "queued" or "canceled".
	Icon    string
	Name    string
	Href    string
	Chip    ImportChip
	Note    string
	Size    string
	Elapsed string
	Reason  string
	// Action is the row's button: Open is a link; the rest post.
	Open   string
	Post   string
	PostAs string
}

// ImportHeadsUp is a land-push warning for one imported repository.
type ImportHeadsUp struct {
	Name     string
	Settings string
}

// ImportProgressFooter is the batch page's footer.
type ImportProgressFooter struct {
	// Done hides the footer: the completion card has the next steps.
	Done         bool
	CancelURL    string
	RetryURL     string
	DashboardURL string
}
