package views

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/a-h/templ"
)

// The single /settings page (settings.templ): a sticky status rail on the
// left, one section per settings area on the right. The server computes
// every rail line (ui/server/settings_rail.go); the views only render what
// they are handed.

// SettingsTone is a rail dot's color. The server picks the most urgent tone a
// section qualifies for, in the order red > amber > blue > green > gray.
type SettingsTone string

const (
	// ToneRed: something is broken and needs action now.
	ToneRed SettingsTone = "red"
	// ToneAmber: something needs attention soon.
	ToneAmber SettingsTone = "amber"
	// ToneBlue: something new for the viewer.
	ToneBlue SettingsTone = "blue"
	// ToneGreen: all good.
	ToneGreen SettingsTone = "green"
	// ToneGray: nothing to do.
	ToneGray SettingsTone = "gray"
)

// SettingsRailItem is one entry in the status rail. Key doubles as the
// section's anchor id (#account, #devices, ...).
type SettingsRailItem struct {
	Key    string
	Label  string
	Status string
	Tone   SettingsTone
	// Href makes the item a link to another page (the admin console's
	// rail) instead of the #Key anchor; Current then marks the page being
	// shown. A rail of anchors leaves both empty.
	Href    string
	Current bool
	// Count is the page's main number, drawn as a square chip at the end
	// of the label row (the admin rail); "" draws none. CountTone blue
	// marks a count that needs the viewer, like the top bar's Queue
	// count; any other tone is the neutral chip.
	Count     string
	CountTone SettingsTone
	// Parts is the status line as tokens, a Strong part being data (a
	// number, set in mono). Status stays its plain-text version, the
	// tooltip's; an item with no Parts renders Status.
	Parts []SettingsRailPart
}

// SettingsRailPart is one token of a rail status line. Strong sets it in
// mono at full ink, for the line's number. Gap starts a second fact after
// a wider space (the Server line's "Signups open" then "up 3d").
type SettingsRailPart struct {
	Text   string
	Strong bool
	Gap    bool
}

// SettingsOrgLink is one "Organization settings" shortcut under the rail:
// an org the viewer owns or administers, so its settings page exists for
// them.
type SettingsOrgLink struct {
	Handle string
	// AvatarURL is the org's GitHub avatar; "" draws its initials.
	AvatarURL string
}

// SettingsPageData is the page model for GET /settings.
type SettingsPageData struct {
	// Handle is the viewer's own handle, shown under the rail heading.
	Handle string
	// AvatarURL is the viewer's synced GitHub avatar; "" draws initials.
	AvatarURL string
	// Rail lists the sections in page order with their status lines. A
	// section missing from Rail is not rendered at all.
	Rail     []SettingsRailItem
	OrgLinks []SettingsOrgLink
	Account  SettingsAccountData
	SignIn   SettingsSignInData
	Commit   SettingsCommitData
	Profile  SettingsProfileData
	Queue    SettingsQueueData
	Devices  SettingsDevicesData
	Tokens   SettingsTokensData
	Invites  SettingsInvitesData
	Billing  SettingsBillingData
	Feedback SettingsFeedbackData
}

// SettingsAccountData is the Account section: the GitHub connection and the
// "Post to GitHub as me" toggle. The theme control reads the request's theme
// from context, so it carries no field here.
type SettingsAccountData struct {
	// Connected is true when the viewer has a GitHub user-to-server token,
	// which is what posting as themselves needs.
	Connected bool
	// GitHubLogin is the last-seen GitHub login, "" when unknown.
	GitHubLogin string
	PostAsSelf  bool
	// ConnectURL starts the GitHub connect flow and returns to /settings.
	ConnectURL string
	// GitHubApp is true when the server has the GitHub App, which Connect
	// GitHub, imports, mirrors and posting as yourself all need. Without
	// it the section says GitHub is not set up and offers no Connect.
	GitHubApp bool
	// GitHubSignIn is true when GitHub sign-in is configured.
	GitHubSignIn bool
	// Error is why the last Connect GitHub was refused, "" when it was not.
	Error string
	// Emails are the viewer's verified emails, the account email usually
	// among them: the ones their commits are matched by; none hides the row.
	Emails []SettingsAccountEmail
	// StatusOn / StatusOff are the Account rail lines for the two switch
	// positions, so settings.js can update the rail after a successful
	// toggle without restating the copy in JavaScript.
	StatusOn  SettingsRailItem
	StatusOff SettingsRailItem
	// Contact is the Contact email rows; nil hides them (a server
	// without contact emails wired). IssueEmail is whether the viewer
	// gets the issue emails, a switch beside them.
	Contact    *SettingsContactData
	IssueEmail bool
}

// SettingsContactData is the Account section's Contact email rows
// (docs/design/2026-11-21-transactional-email.md): the address notices go
// to, chosen among the viewer's verified addresses that receive mail, and
// a form that sends a confirm link to a new one.
type SettingsContactData struct {
	// Choices are the addresses the viewer can pick, sorted; Current is
	// the one notices go to now, "" for none.
	Choices []string
	Current string
	// Saved is a choice just saved.
	Saved bool
	// Sent is the address a confirm link just went to.
	Sent string
	// Confirmed is the address a confirm link just added.
	Confirmed string
	// Add is the Add email field's value, shown again after a refusal or
	// a re-authentication.
	Add string
	// Error is why the last save or link was refused, "" for none.
	Error string
}

// SettingsAccountEmail is one of the viewer's verified emails.
type SettingsAccountEmail struct {
	Address string
	// Source names who verified it, e.g. "From GitHub".
	Source string
}

// SettingsSignInData is the Sign-in methods section: the viewer's
// identities, each removable while another of them works on this server.
type SettingsSignInData struct {
	// Rows are the viewer's identities, oldest first.
	Rows []SettingsSignInRow
	// Add is the methods the viewer can add here. Each leaves for its
	// provider through a plain form POST, so CSRF (the session's token)
	// rides as a field.
	Add []SettingsSignInAdd
	// Passkeys offers Add passkey (the server can have passkeys);
	// PasskeyName prefills its name, as typed before a re-authentication.
	Passkeys    bool
	PasskeyName string
	CSRF        string
	// Error is the callout for the change this response answers, "" for
	// none.
	Error string
	// Rail is the section's rail line, re-rendered out of band with every
	// fragment so the rail follows a removal.
	Rail SettingsRailItem
	// Codes is the recovery codes row, shown when ShowCodes.
	Codes     SettingsRecoveryCodes
	ShowCodes bool
}

// SettingsRecoveryCodes is the viewer's recovery code set, under the
// sign-in methods: not a method, a way back in when every method is lost.
type SettingsRecoveryCodes struct {
	// HasSet is a set made; Left of Total are unused; Made is when.
	HasSet bool
	Left   int
	Total  int
	Made   TimeLabel
	// Note is the row's warning or reminder, "" for none, in Tone.
	Note string
	Tone SettingsTone
}

// SettingsSignInAdd is one method the viewer can add: its name, the
// button's label and the endpoint its form posts to.
type SettingsSignInAdd struct {
	Method string
	// Name is the method's name on its row ("GitHub", "Google").
	Name string
	// Label is its Add button's accessible name ("Add GitHub").
	Label  string
	Action string
	// Provider names the OIDC provider ("Google") for its mark; "" for
	// GitHub.
	Provider string
}

// SettingsSignInRow is one identity: a GitHub account, a passkey, an OIDC
// account.
type SettingsSignInRow struct {
	// ID names the row on the page: its anchor, and the ?remove= that
	// opens its confirm strip.
	ID string
	// Method, Provider and Subject are the identity's key, posted back by
	// the remove form.
	Method   string
	Provider string
	Subject  string
	// Label names the method ("GitHub"); Name the account within it
	// ("@octo", a passkey's label).
	Label string
	Name  string
	Added TimeLabel
	// Used is false until the first sign-in with it; LastUsed is then
	// empty.
	Used     bool
	LastUsed TimeLabel
	// Works is false for an identity this server cannot sign in with: a
	// method it does not offer, or a passkey made for another host.
	Works bool
	// Locked is a passkey a clone warning locked (its signature counter
	// went backwards): it never signs in again, and only removing it helps.
	Locked bool
	// For is where an identity this server cannot use was made: the host
	// of a passkey for another relying party ("for old.example"), or the
	// issuer of an OIDC identity at an issuer the server has left ("for
	// https://old-sso.example"); "" otherwise.
	For string
	// Renamable offers Rename (a passkey's label).
	Renamable bool
	// Removable is false when no other identity of the viewer's works
	// (users.CanRemove): the last way in stays.
	Removable bool
	// Confirm renders the row with its confirm strip open, for a removal
	// that came back from re-authenticating; DevicesChecked ticks its
	// "Sign out every device and token" box, as the removal that went had
	// it.
	Confirm        bool
	DevicesChecked bool
}

// SettingsCommitData is the Commit identity section: the name and email
// the commits GitStack writes for the viewer are authored as.
type SettingsCommitData struct {
	// Name is the viewer's chosen name, "" for the default; DefaultName is
	// the default (their display name, else their handle), the field's
	// placeholder and the preview's name while Name is "".
	Name        string
	DefaultName string
	// Email is the selected choice's Address: the one the viewer's commits
	// carry, or the one they sent before a re-authentication.
	Email   string
	Choices []SettingsCommitChoice
	// Saved / Error report the save this response answers.
	Saved bool
	Error string
	// Rail is the section's rail line, re-rendered out of band with every
	// fragment.
	Rail SettingsRailItem
}

// SettingsCommitChoice is one email the viewer may author commits as.
type SettingsCommitChoice struct {
	Address string
	// Kind is one of the CommitKind tags.
	Kind string
}

// The kinds of commit email, as their tag and the rail line name them.
const (
	CommitKindGitHub   = "GitHub noreply"
	CommitKindGitStack = "GitStack noreply"
	CommitKindVerified = "Verified email"
)

// commitPreviewName is the name the preview shows.
func (d SettingsCommitData) commitPreviewName() string {
	if d.Name != "" {
		return d.Name
	}
	return d.DefaultName
}

// commitKind is the selected email's kind.
func (d SettingsCommitData) commitKind() string {
	for _, c := range d.Choices {
		if c.Address == d.Email {
			return c.Kind
		}
	}
	return ""
}

// SettingsProfileData is the Profile section: the mode the viewer's profile
// contribution chart opens on for everyone who views it.
type SettingsProfileData struct {
	// ChartMode is "activity" or "commits".
	ChartMode string
	// Saved / SaveFailed report the change this response answers.
	Saved      bool
	SaveFailed bool
	// Rail is the section's rail line, re-rendered out of band with every
	// fragment.
	Rail SettingsRailItem
}

// SettingsQueueData is the Queue section: how long a review imported from
// a GitHub pull request stays in the viewer's queue, and the repositories
// they keep out of it.
type SettingsQueueData struct {
	// Mode is the selected option's Value.
	Mode    string
	Options []SettingsQueueOption
	// Saved is set on the response to a successful change; SaveFailed when
	// the change could not be stored (Mode is then the stored choice).
	Saved      bool
	SaveFailed bool
	// Mutes is the muted repositories card; nil leaves it out.
	Mutes *SettingsQueueMutes
	// Rail is the section's rail line, re-rendered out of band with every
	// fragment so the rail follows a change.
	Rail SettingsRailItem
}

// SettingsQueueMutes is the repositories the viewer keeps out of their
// queue, and the ones they could add. Failed reports that the change this
// response answers was not stored.
type SettingsQueueMutes struct {
	Muted  []SettingsQueueRepo
	Others []SettingsQueueRepo
	Failed bool
}

// SettingsQueueRepo is one repository in the muted card, by id and
// namespace/name.
type SettingsQueueRepo struct {
	ID   string
	Name string
}

// SettingsQueueOption is one choice in the Queue section.
type SettingsQueueOption struct {
	Value string
	Label string
	Help  string
}

// TimeLabel is a humanized timestamp: Text is what the page says ("4 minutes
// ago", "Aug 2") and Title is the exact UTC time for the hover.
type TimeLabel struct {
	Text  string
	Title string
}

// SettingsDevicesData is the Devices section: one row per gs login.
type SettingsDevicesData struct {
	// Rows are the viewer's devices, most recently seen first.
	Rows []SettingsDeviceRow
	// Idle are the rows not seen for 90 days or more, in Rows order. They
	// feed the notice above the list and its bulk revoke.
	Idle []SettingsDeviceRow
	// RevokeFailed is the ULID of the device whose revoke just failed; that
	// row shows the inline error.
	RevokeFailed string
	// IdleRevokeFailed is set when the bulk revoke of idle devices failed.
	IdleRevokeFailed bool
	// Rail is the section's rail line, re-rendered out of band with every
	// fragment so the rail follows a revoke.
	Rail SettingsRailItem
}

// SettingsDeviceRow is one device. A device has a name, the time and IP it
// was last seen from, and the date it was added; that is all the data there
// is, so the row shows nothing else.
type SettingsDeviceRow struct {
	ULID string
	Name string
	// Seen is false for a device that has never made a request; LastSeen
	// and IP are then empty.
	Seen     bool
	LastSeen TimeLabel
	IP       string
	Added    TimeLabel
	// Tone is the recency dot: green within the hour, blue within 30 days,
	// gray up to 90, amber once idle.
	Tone SettingsTone
	// IdleDays is how long the device has gone unseen, for the idle notice.
	IdleDays int
	// Agent marks an agent's token (gs login --agent).
	Agent bool
}

// SettingsFeedbackData is the Feedback section: what the viewer has sent.
type SettingsFeedbackData struct {
	// Items are the viewer's own requests and reports, newest first.
	Items []SettingsFeedbackItem
	// Rail is the section's rail line.
	Rail SettingsRailItem
}

// Feedback tracker stages. Answered is DERIVED, not stored: an item that is
// still open but carries a GitStack response has been answered.
const (
	FeedbackSent     = "sent"
	FeedbackAnswered = "answered"
	FeedbackResolved = "resolved"
)

// SettingsFeedbackItem is one request or report with its tracker.
type SettingsFeedbackItem struct {
	ID    string
	Kind  string // "feature" | "bug"
	Title string
	// Public marks an item on the feedback board; only public items take
	// votes.
	Public bool
	// Votes is the upvote count; shown for public items only.
	Votes int
	// Stage is FeedbackSent, FeedbackAnswered, or FeedbackResolved.
	Stage       string
	Sent        TimeLabel
	Response    string
	RespondedAt TimeLabel
}

// has reports whether the page renders the section keyed key.
func (d SettingsPageData) has(key string) bool {
	for _, it := range d.Rail {
		if it.Key == key {
			return true
		}
	}
	return false
}

// settingsInitials is the two-letter monogram shown in the rail heading and
// on the org shortcuts.
func settingsInitials(handle string) string {
	h := strings.TrimLeft(handle, "@")
	if len(h) > 2 {
		h = h[:2]
	}
	return strings.ToLower(h)
}

// orgSettingsURL is an org's settings page, /{org}/-/settings.
func orgSettingsURL(org string) string {
	return "/" + url.PathEscape(org) + "/-/settings"
}

// percentWidth is a meter fill's width as a spread style attribute, since
// templ cannot parse an expression-valued style attribute.
// p is a server-clamped int, so only a bounded number reaches the style.
func percentWidth(p int) templ.Attributes {
	return templ.Attributes{"style": "width:" + strconv.Itoa(p) + "%"}
}
