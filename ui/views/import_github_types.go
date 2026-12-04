package views

import "strings"

// The Import from GitHub page (/-/import/github): four steps, Connect,
// Choose, Review and Import, sharing one chrome (title, step rail, sticky
// footer). ui/server builds every string here; the templates only lay it
// out. Repository selection is plain form state (repo=owner/name), so each
// step is a GET that survives a reload, and the batch the last step starts
// lives in the database.

// Import step keys, in order.
const (
	ImportStepConnect = "connect"
	ImportStepChoose  = "choose"
	ImportStepReview  = "review"
	ImportStepImport  = "import"
)

// ImportChrome is what every step of the page shares.
type ImportChrome struct {
	CSRF string
	// Namespace is the viewer's own handle, for the top bar.
	Namespace string
	Title     string
	Intro     string
	Rail      []ImportRailStep
}

// ImportRailStep is one step in the left rail: its name over a one-line
// status. Href is set for a step the viewer can go back to.
type ImportRailStep struct {
	Key     string
	Label   string
	Status  string
	Tone    SettingsTone
	Href    string
	Current bool
}

// ImportChip is a small status chip: one or two words.
type ImportChip struct {
	Label string
	Tone  SettingsTone
}

// ImportLink is a button-styled link. External opens in a new tab (GitHub).
type ImportLink struct {
	Label    string
	Href     string
	Primary  bool
	External bool
	// NewTab opens an in-app route in a new tab (External links always
	// do). RefetchOnReturn reloads the account list when the viewer comes
	// back to this tab, for a link that installs the app elsewhere.
	NewTab          bool
	RefetchOnReturn bool
}

// ImportAccountRow is one GitHub account on the Connect step (and, compact,
// under "Not available yet" on Choose).
type ImportAccountRow struct {
	Login     string
	AvatarURL string
	// Ready accounts list repositories; the rest need something first and
	// get the amber wash.
	Ready     bool
	KindLabel string
	Chips     []ImportChip
	// Description is the one line under the name. DescMono, when set, is
	// rendered in mono where DescBefore ends and DescAfter starts.
	DescBefore string
	DescMono   string
	DescAfter  string
	Status     ImportChip
	// Count is the repository count next to a ready account's status.
	Count  string
	Action *ImportLink
}

// ImportConnectData is the Connect step.
type ImportConnectData struct {
	ImportChrome
	// Unconfigured: GitHub import is off on this server.
	Unconfigured bool
	// Error is a failed GitHub read, shown over the accounts.
	Error string
	// ReconnectURL, when set, is the one reconnect banner: the viewer's
	// GitHub sign-in can't be used, so nothing else can be checked.
	ReconnectURL string
	// FirstConnect: the viewer has never connected a GitHub account (they
	// signed up another way), so the banner asks them to connect, not
	// reconnect.
	FirstConnect bool
	// FirstRun: no account is visible yet; the page walks through
	// installing the app.
	FirstRun   bool
	InstallURL string
	RefreshURL string
	Accounts   []ImportAccountRow
	// Footer counts.
	ReadyAccounts     int
	AvailableRepos    int
	AttentionAccounts int
	ChooseURL         string
	// ActiveBatch links to an import still running.
	ActiveBatch *ImportLink
}

// ImportChooseData is the Choose step.
type ImportChooseData struct {
	ImportChrome
	Unconfigured bool
	Error        string
	ReconnectURL string
	Groups       []ImportChooseGroup
	// Unavailable lists the accounts that can't import yet.
	Unavailable  []ImportAccountRow
	BlockedCount int
	ReviewAction string
	BackURL      string
	ConnectURL   string
}

// ImportChooseGroup is one ready account's repositories on Choose, with the
// destination plan numbers import-github.js needs for the meter and the
// over-limit warning. Limits are 0 for unlimited.
type ImportChooseGroup struct {
	Key       string
	Login     string
	AvatarURL string
	KindLabel string
	NewOrg    bool
	// Dest is the destination namespace with a trailing slash.
	Dest      string
	Namespace string
	PlanName  string
	// RoleLine is the middle of the plan line: the viewer's role, or that
	// the org is created on import.
	RoleLine  string
	MaxRepos  int
	UsedRepos int
	PoolBytes int64
	UsedBytes int64
	Rows      []ImportChooseRow
	// MoreCount rows start hidden behind "Show N more".
	MoreCount int
}

// ImportChooseRow is one repository on Choose.
type ImportChooseRow struct {
	ID         string
	Value      string
	Name       string
	Visibility string
	Flag       string
	SizeBytes  int64
	SizeLabel  string
	Pushed     string
	Selected   bool
	Blocked    bool
	Status     ImportChip
	Reason     string
	Hidden     bool
}

// LeavesApp reports whether following l leaves GitStack's pages: a GitHub
// page, or a GitStack route that redirects to GitHub (the app install and
// authorization starts). Such a link must skip hx-boost, or htmx fetches
// it, follows the redirect to github.com, and CORS turns the click into a
// network error.
func (l *ImportLink) LeavesApp() bool {
	return l.External || strings.HasPrefix(l.Href, "/github/") || !strings.HasPrefix(l.Href, "/")
}

// ImportStepsRail builds the rail for the step current. connect, choose,
// review and importing are each step's status line; href* make a step a
// link back.
func ImportStepsRail(current string, statuses map[string]ImportRailStep) []ImportRailStep {
	order := []ImportRailStep{
		{Key: ImportStepConnect, Label: "Connect GitHub"},
		{Key: ImportStepChoose, Label: "Choose repositories"},
		{Key: ImportStepReview, Label: "Review"},
		{Key: ImportStepImport, Label: "Import"},
	}
	for i := range order {
		if st, ok := statuses[order[i].Key]; ok {
			order[i].Status, order[i].Tone, order[i].Href = st.Status, st.Tone, st.Href
		}
		order[i].Current = order[i].Key == current
		if order[i].Tone == "" {
			order[i].Tone = ToneGray
		}
	}
	return order
}
