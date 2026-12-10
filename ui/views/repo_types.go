package views

import "github.com/alethi-dev/gitstack/internal/licenseinfo"

// OpenReviewRow is the templ-ready projection of one open review on the
// repo home page. Mirrors the fields the deleted React OpenReviewsByBranch
// row consumed.
type OpenReviewRow struct {
	ReviewID        string
	BranchName      string
	Title           string
	AuthorHandle    string // empty falls back to ULID prefix in the template
	AuthorULID      string
	PositionInStack int
	StackSize       int
	Status          string // "open" | "landed" | "abandoned"
	LatestPatchset  int
	LatestKind      string // internal patchset kind; not rendered directly
	TipSHA          string // tip SHA of the latest patchset; used for CI badges
	UpdatedAt       string // RFC3339 creation time of the latest patchset
	DiffSummary     ReviewLineSummary
	CodeDiffSummary ReviewLineSummary
	// NoiseFiles are the files CodeDiffSummary leaves out (see
	// ReviewNoiseFile), named in the stack rail's size tooltip.
	NoiseFiles []ReviewNoiseFile
	Origin     string // "" native, "github-pr" PR-synced
	OriginRef  string // PR number when Origin == "github-pr"
	// Ready is set by the branch stack page for an open review at or below
	// its stack's ready line; other pages leave it false.
	Ready bool
	// Approved is set by the review page's stack rail when the review meets
	// the approval policy and someone other than the author holds an active
	// LGTM; other pages leave it false.
	Approved bool
	// NeedsLGTM is set beside Approved for an open review that does not
	// meet the approval policy yet; other pages leave it false.
	NeedsLGTM bool
	// LeftOff are the reviewer keys the review's own changes take off its
	// stack's list (a "remove" override), sorted; the review page's
	// picker lists them as "not here".
	LeftOff []string
}

// BranchGroup is one branch's worth of open reviews on the repo home.
type BranchGroup struct {
	BranchName   string
	AuthorHandle string
	AuthorULID   string
	Reviews      []OpenReviewRow // bottom-up: lowest position_in_stack first
}

// UncoveredCommitSegment describes commits reachable from a branch tip after
// the top review tip. It is intentionally not modeled as a review: the UI
// renders it as a warning row so users know the commits still need to be
// carved into review coverage.
type UncoveredCommitSegment struct {
	BranchName     string
	BaseSHA        string
	TipSHA         string
	ShortSHA       string
	CommitCount    int
	LatestSubject  string
	LatestCommitBy string
}

// OpenReviewsByBranch is the aggregate shape consumed by repo.templ.
type OpenReviewsByBranch struct {
	Branches []BranchGroup // sorted alphabetically by BranchName
}

// RepoHomeIssue is one issue row on the repo home page.
type RepoHomeIssue struct {
	// Ref is the issue as people type it: "I12", "#12".
	Ref   string
	Title string
	State string
	URL   string
}

// RepoHomeLanding is one landed review in the repo-home "Recently landed"
// card. When is a short relative time ("4h ago") so the card needs no
// script; At is the RFC3339 land time for the <time> element.
type RepoHomeLanding struct {
	ReviewID string
	Title    string
	URL      string
	// LandedBy is the lander ("automerge" for an automerge land); an empty
	// Handle for a review landed before GitStack recorded who landed it.
	LandedBy HistoryPerson
	When     string
	At       string
	AtTitle  string // full UTC timestamp for the hover title
}

// RepoHomeData is the console-style repo landing page. It is intentionally
// limited to facts loaded from the repo registry, git refs/tree/blob data, and
// the review store.
type RepoHomeData struct {
	Namespace  string
	Name       string
	CSRF       string
	Visibility string
	// Archived shows the archived tag beside the visibility.
	Archived bool
	// IconURL is the repo's icon before its name, "" for none; Tagline is
	// its one line under the name, "" for none.
	IconURL       string
	Tagline       string
	ReadmeBranch  string
	PrimaryBranch string
	// Licenses are the license files at the root of ReadmeBranch (at most
	// licenseinfo.MaxFiles), shown in the meta line and the README panel's
	// switch; none leaves both as they are without a license.
	Licenses []RepoLicense
	// ReadmeDocURL is the repo home with the README selected in the
	// panel's switch (the shown branch kept).
	ReadmeDocURL string
	// License is the license file the panel shows instead of the README
	// (?doc=<path>); nil shows the README.
	License *RepoHomeLicense
	// PrimaryCommit is the latest commit on the selected branch. Rendered in
	// the branch context bar above the README so switching branches is visible
	// even when the README content is identical across branches.
	PrimaryCommit RepoHomeCommit
	// BranchChecks are the CI checks of PrimaryCommit, the ref bar's
	// status; none hides it.
	BranchChecks BranchChecks
	// PolicyBroken is the base branch's "policy broken" state, nil when
	// its push(p) is fine.
	PolicyBroken    *PolicyBroken
	TreeURL         string
	CloneURL        string
	OpenReviewCount int
	CanCreateReview bool
	// DefaultBase is the repo's base branch; the new-review popover's "into"
	// selector defaults to it.
	DefaultBase string
	// ReviewableBranches are the branches the new-review popover offers: no
	// reviews yet and commits ahead of DefaultBase, newest push first.
	ReviewableBranches []RepoHomeReviewableBranch
	// CanDelete and CanManageAccess are the viewer's two repo settings
	// permissions (the Danger zone and the Access section). Either one shows
	// the "Settings" card linking to the repo settings page, which renders
	// only the sections the viewer holds.
	CanDelete       bool
	CanManageAccess bool
	Branches        []RepoHomeBranch
	Readme          RepoHomeReadme
	// BranchGroups powers the merged Branches panel: each branch is a clickable
	// heading with its open reviews nested underneath. The current and default
	// branches always render; other branches with open reviews reveal behind
	// the "show N more" toggle. Ordered current → default → most active.
	BranchGroups []RepoHomeBranchGroup
	Uncovered    UncoveredCommitSegment

	// RecentlyLanded lists the reviews most recently landed onto the default
	// branch for the "Recently landed" card (newest first). Empty hides the
	// card. LandedToday counts the reviews landed today (UTC) for the History
	// button's and the card's "N today" pill (0 hides the pill); HistoryURL
	// is the History page both link to.
	RecentlyLanded []RepoHomeLanding
	LandedToday    int
	HistoryURL     string

	// GitHubURL is the linked GitHub repository's web URL, "" when the repo
	// is not synced with GitHub; non-empty shows the header's GitHub link.
	// GitHubStars is its star count, shown in that link; 0 hides it.
	GitHubURL   string
	GitHubStars int

	// Issues card: populated when the viewer sees one of the repo's issue
	// trackers. Its newest open issues come from every one of them.
	HasIssues      bool
	OpenIssueCount int
	RecentIssues   []RepoHomeIssue

	// Contribute: the viewer cannot write this public repo, so the clone
	// menu links to installing gs and to the guide for sending a stack
	// from their own lane.
	Contribute bool
	// Lanes are the repo's contributor lanes, for a maintainer's Lanes card;
	// empty hides it.
	Lanes []RepoHomeLane

	// DemoMode shows the "Take a tour" launcher on the demo repo's home page.
	DemoMode bool

	// MirrorAlert surfaces a failing GitHub mirror. Non-nil only for viewers
	// who can act on it (write access) and only when the last mirror push
	// errored, so a broken mirror is visible instead of silent in server logs.
	MirrorAlert *RepoMirrorAlert

	// CanSyncGitHub shows the "Sync GitHub" button: the repo has a linked
	// GitHub repository, the server has inbound sync wired, and the viewer has
	// write access (a manual sync spends the installation's GitHub API budget,
	// so readers don't get the trigger).
	CanSyncGitHub bool

	// GitHubSyncNotice reports the outcome of a just-run manual GitHub sync
	// ("ok" or "failed", from the ?github_sync= redirect param). Empty hides
	// the notice.
	GitHubSyncNotice string

	// ReadOnlyBanner shows the over-quota read-only banner: upgrade,
	// export, and delete guidance. nil hides it. Populated only for viewers
	// who can act (namespace owner, org owner/admin, site admin); mutually
	// exclusive with GraceBanner -- read-only wins when both would apply.
	ReadOnlyBanner *ReadOnlyBannerData

	// TrialBanner shows that this private repo is read-only because its
	// namespace's trial ended. Same visibility rule as ReadOnlyBanner;
	// nil hides it, and a ReadOnlyBanner wins over it.
	TrialBanner *TrialBannerData

	// TrialWarning warns, in the last days of the namespace's trial, when
	// it ends. Same visibility rule; the banners above win over it.
	TrialWarning *TrialWarningBannerData

	// GraceBanner shows the payment-grace ("dunning") banner, same
	// visibility rule as ReadOnlyBanner. nil hides it.
	GraceBanner *GraceBannerData
}

// RepoMirrorAlert is a banner describing why the GitHub mirror is behind and
// what to do about it.
type RepoMirrorAlert struct {
	Headline string // e.g. "GitHub mirror is failing"
	Detail   string // human-readable cause + suggested fix
	When     string // relative time of the last mirror attempt, e.g. "3m ago"
	// Protected: GitHub's branch protection is (or will be) the cause.
	// FixURL then opens the settings page's GitHub section, for viewers
	// who can see it.
	Protected bool
	FixURL    string
}

// RepoHomeLane is one contributor lane in the repo home's Lanes card.
type RepoHomeLane struct {
	// Key is the lane's stack key; the card names it with StackLabel.
	Key string
	// URL opens the lane's top open review; "" when it has none.
	URL string
	// OpenReviews counts its open reviews.
	OpenReviews int
}

// RepoHomeReviewableBranch is one branch in the repo-home new-review popover.
type RepoHomeReviewableBranch struct {
	Name string
	// CommitCount counts the commits the default branch lacks.
	CommitCount int
	// LastPush is the tip commit's short relative time ("2h").
	LastPush string
	// DefaultTitle is what the review is titled when the form leaves the title
	// blank; the popover shows it as the title placeholder.
	DefaultTitle string
}

// BranchDeltaPreview is the live half of the new-review popover: the diff
// size for the picked base/compare pair, the title field, and the Create
// button, disabled with Problem when the pair can't become a review.
type BranchDeltaPreview struct {
	Namespace string
	Name      string
	// Title echoes what the viewer typed so a re-render keeps it.
	Title        string
	DefaultTitle string
	HasStats     bool
	Commits      int
	Files        int
	Added        int
	Removed      int
	Problem      string
}

type RepoHomeBranch struct {
	Name                 string
	URL                  string
	IsSelected           bool
	OpenReviewCount      int
	UncoveredCommitCount int
	LatestCommit         RepoHomeCommit
}

type RepoHomeReadme struct {
	Path     string
	URL      string
	Size     int64
	HTML     string
	Found    bool
	Binary   bool
	TooLarge bool
}

// RepoLicense is one license file at the repo root.
type RepoLicense struct {
	// Path is the file's name (it sits at the root).
	Path string
	// ID is its SPDX id, "" when the text matched no known license.
	ID string
	// URL is the repo home with this license selected in the panel.
	URL string
	// Selected marks the license the panel shows.
	Selected bool
}

// Label is how the license reads in the meta line and the switch: its
// SPDX id, or the file name when it is unrecognized.
func (l RepoLicense) Label() string {
	if l.ID != "" {
		return l.ID
	}
	return l.Path
}

// RepoHomeLicense is the license file shown in the README panel.
type RepoHomeLicense struct {
	Path     string
	Size     int64
	Binary   bool
	TooLarge bool
	Doc      LicenseDoc
}

// LicenseDoc is a license file read as a document: a summary of its
// rules when the license is known, then its text.
type LicenseDoc struct {
	Path string
	// ID is the SPDX id, "" when unrecognized.
	ID string
	// Rules is the license's summary; HasRules is false for an
	// unrecognized license or one the rules table does not cover, which
	// shows just the text.
	Rules    licenseinfo.Rules
	HasRules bool
	// ShowFile names the file in the summary, for a repo with more than
	// one license file.
	ShowFile bool
	// Blocks is the reflowed plain text; MarkdownHTML replaces it for a
	// markdown license file (LICENSE.md), rendered like a README.
	Blocks       []licenseinfo.Block
	MarkdownHTML string
}

type RepoHomeCommit struct {
	// SHA is the full commit id, used to build the /commit/<sha> detail link;
	// ShortSHA is its 7-char display form.
	SHA      string
	ShortSHA string
	Message  string
	Author   string
	Date     string
}

type RepoHomeReview struct {
	ReviewID       string
	Title          string
	BranchName     string
	URL            string
	Status         string
	LatestPatchset int
	TipSHA         string // tip SHA of the latest patchset; used for CI badge
	// CheckState is the rolled-up CI state ("" | "pending" | "success" |
	// "failure"), set only on a stack's top review. A lower review's own tip
	// holds stale runs from when it was the top, and landing checks only the
	// batch boundary, so lower reviews are colored by LGTM alone.
	CheckState string
	PRNumber   string // non-empty when Origin == "github-pr" (the PR number)
	// PRURL is that PR's page on GitHub (gh_pull_requests.html_url), for
	// the stack card's PR line; "" when unknown or not loaded. Only the
	// stack card handlers look it up.
	PRURL string
	// HasLGTM is true when the review meets the repo's approval policy
	// (.gitstack/policy.toml; by default, an active LGTM from a writer or
	// owner other than the author). The stacks panel shows a chip only for
	// reviews without it (or with failing CI), since those are the ones that
	// still need attention.
	HasLGTM bool
	// LGTMs counts the active LGTMs from writers or owners other than the
	// author. A review can meet the policy with none (no policy file needs
	// no LGTM), so the stack chip and card say "LGTM" only when this is
	// non-zero and HasLGTM otherwise reads as "no LGTM needed".
	LGTMs int
	// Approval is what an unapproved review still needs when that is more
	// than one plain LGTM ("needs 1 more LGTM (1 of 2)", "waiting on dev2");
	// "" otherwise.
	Approval string
	// NeedsViewer marks a review waiting on the viewer (asked to review it,
	// or changed since their LGTM). The dashboard sets it so its stack links
	// open such a review first; the repo home leaves it false.
	NeedsViewer bool
}

// RepoHomeBranchGroup is one branch in the repo-home Stacks panel. A branch
// with open reviews or uncovered commits (Active) renders as a stack row that
// opens its first review needing attention, with a progress bar over its reviews and chips for
// the ones that still need attention. Idle branches collapse into the
// panel's footer, where they only switch the repo-home view.
type RepoHomeBranchGroup struct {
	BranchName string
	BranchURL  string // switches the repo-home view to this branch (?branch=)
	Selected   bool
	IsDefault  bool
	// Active is true when the branch has open reviews or uncovered commits.
	Active          bool
	OpenReviewCount int              // == len(Reviews)
	Reviews         []RepoHomeReview // bottom-up: base review first
	// LastActivity is the latest patchset's age, pre-formatted (e.g. "2h");
	// "" when the branch has no reviews.
	LastActivity string
	// Description is the stack-level description for this branch's review
	// stack. Its first line is the stack row's title; "" when
	// unset.
	Description string
	// Uncovered is this branch's commits-not-in-review segment (CommitCount 0
	// when none); rendered as an alert + create-review entry under the stack.
	Uncovered UncoveredCommitSegment
	// Closed is StacksStateLanded or StacksStateAbandoned for a stack with
	// no open review left, whose stack card is the closed one
	// (closedStackCard), and LastActivity is then when it landed or was
	// abandoned; "" for an open stack.
	Closed string
	// Base is the branch the stack lands into, which a landed stack's card
	// names.
	Base string
}

// CommitDetailData backs the single-commit detail page: the full commit message
// plus the commit's diff (vs its first parent) rendered by the shared
// diff-viewer widget. DiffViewerProps.DiffUrl points at the per-file diff API.
type CommitDetailData struct {
	Namespace string
	Name      string
	Repo      string
	CSRF      string

	SHA      string
	ShortSHA string
	Subject  string
	Body     string // message after the subject line; empty when there is none
	Author   string
	WhenAbs  string // full timestamp, e.g. "2026-06-28 20:57 UTC"
	WhenRel  string // relative, e.g. "2h"

	ParentSHA      string // "" for a root commit
	ParentShortSHA string

	FileCount    int
	AddedLines   int
	RemovedLines int
	HistoryURL   string // the History page's Commits tab

	// NewerURL and OlderURL walk the default branch's first-parent history:
	// older is the first parent, newer the commit whose first parent this
	// is. OnDefault is false when the commit is not on that history (or
	// lies past the walk's bound), and the page shows neither; an empty
	// URL on the default branch is an end (the tip, the root) and renders
	// disabled.
	OnDefault bool
	NewerURL  string
	OlderURL  string

	// Landed is the "Landed via" line: set only when this commit is a
	// landed review's landed commit.
	Landed *CommitLanded

	// Shared diff-viewer widget bootstrap (same wiring as the review/uncovered
	// pages): the widget renders the file list + hunks, lazy-loading each file
	// from DiffViewerProps.DiffUrl.
	DiffViewerSrc   string
	BootstrapSrc    string
	DiffViewerProps DiffViewerProps
	// ModulePreloads: see ReviewPageData.ModulePreloads.
	ModulePreloads []string
}

// CommitLanded is how a landed review brought a commit onto its branch.
type CommitLanded struct {
	ReviewID  string
	ReviewURL string
	Branch    string // the stack branch it landed from
	// Approvers are the handles holding an approval on the review.
	Approvers []string
	// By is who landed it (an empty Handle leaves "by" out).
	By HistoryPerson
	// When is "Sep 26 11:56" UTC; history.js localizes it from At.
	When       string
	WhenTitle  string
	At         string
	HistoryURL string
}
