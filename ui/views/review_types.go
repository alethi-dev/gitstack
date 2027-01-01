package views

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/ui/components"
)

// ReviewPageData is the view model handleReviewView constructs for the
// review viewer page.
type ReviewPageData struct {
	IsUncovered  bool
	NoPatchsets  bool
	HideComments bool
	HideDetails  bool

	Title       string
	Repo        string // "ns/name"
	Namespace   string
	Name        string
	ReviewID    string
	PatchsetNum int
	// LatestPatchsetNum is the review's newest patchset. Pinned is true when
	// the URL names a patchset (/reviews/R<n>/<patchset>) rather than
	// following the latest (/reviews/R<n>).
	LatestPatchsetNum int
	Pinned            bool
	Status            string
	BranchName        string
	// BrowseRev is the rev the header's browse-files link opens: "" for the
	// branch, or a commit once the review is closed (a landed or abandoned
	// review's branch is usually deleted).
	BrowseRev    string
	BaseBranch   string
	BaseLabel    string
	BaseDetail   string
	BaseKey      string
	AuthorHandle string
	// AuthorAvatarURL is the author's avatar image; "" shows their initial.
	AuthorAvatarURL string
	CreatedAt       string
	CSRFToken       string

	PositionInStack int
	StackSize       int
	PatchsetKind    string
	TipSHA          string
	BaseSHA         string
	CommitCount     int
	PushedByHandle  string
	// PatchsetAge is the viewed patchset's push time as a short relative
	// label ("2h ago"); "" when unknown.
	PatchsetAge string

	// DiffSummary counts every changed line; CodeDiffSummary leaves out
	// NoiseFiles (generated, lock, dependency, and state files), which the
	// size summary states in plain words instead.
	DiffSummary           ReviewLineSummary
	CodeDiffSummary       ReviewLineSummary
	NoiseFiles            []ReviewNoiseFile
	CommentCount          int
	ThreadCount           int
	UnresolvedThreadCount int

	FileRows      []components.FileListRow
	CommentLinks  []ReviewCommentLink
	CommentGroups []ReviewCommentGroup
	Patchsets     []ReviewPatchsetRow
	BaseOptions   []ReviewBaseOption
	StackRows     []OpenReviewRow
	// ReadyLine: each open row's Ready says whether it is at or below its
	// stack's ready line, so the rail can draw drafts (dashed nodes) and
	// count what is ready. CanSetReady: the viewer may move the line, so
	// each open native row offers to.
	ReadyLine       bool
	CanSetReady     bool
	Uncovered       UncoveredCommitSegment
	CanCreateReview bool
	// OfferStackDescription adds an optional stack description to the
	// uncovered page's create form, for a stack that has none yet.
	OfferStackDescription bool
	// StackHeadline is the first line of the branch's stack description,
	// as plain text, when it reads as a heading: the rail's Overview row
	// names the stack with it. "" otherwise.
	StackHeadline string
	// DescriptionHTML is the review's own description: the bodies of the
	// viewed patchset's commits, oldest first, without their git trailers,
	// rendered and sanitized like a comment; "" when no commit has a body.
	// DescriptionClamp is true when it is long enough to clamp.
	DescriptionHTML  string
	DescriptionClamp bool

	Reviewers []ReviewIdentityRow
	// ReviewerEntries are the people the meta row's Reviewers item lists,
	// each with their state: the requested reviewers, then whoever approved
	// without being asked.
	ReviewerEntries []ReviewerEntry
	// ReviewersEdit is set when the viewer may change the reviewers: the
	// meta row then offers its picker. nil shows them read-only.
	ReviewersEdit    *ReviewersEdit
	ActiveLGTMs      []ReviewLGTMRow
	ReReviewRequests []ReviewReReviewRow
	CanAbandon       bool
	// Approved: the review meets the repo's approval policy, judged the
	// same for every viewer (no owner bypass), and holds at least one LGTM
	// (a policy that needs none approves a review nobody looked at). The
	// pane's has-lgtm class and the rail's LGTM marker follow it.
	Approved bool

	// Chip is the header status chip's state as the review bar's status
	// button names it (ui/server/review_chip.go): "ready", "need",
	// "running", "failing", "landed", "abandoned" or "neutral". "" falls
	// back to the review's status.
	Chip string
	// ChipWord is the chip's word when it is the bar's headline ("2 checks
	// errored", "Policy broken", "Waiting on triage"); "" uses the state's.
	ChipWord string

	// DemoMode renders illustrative, disabled review actions (LGTM/Land/
	// Abandon) instead of mounting the live action-panel widget, so the
	// product tour can spotlight the actions on the read-only demo repo.
	DemoMode bool

	// ActionPanelSrc is the chunk URL (Server.widgetSrc → vite manifest);
	// ActionPanelProps is the typed widget bootstrap payload embedded by WidgetMount.
	ActionPanelSrc   string
	ActionPanelProps ActionPanelProps

	// LivePatchsetsSrc is a tiny SSE-backed island that appends newly-pushed
	// patchsets to the patchset list with a transient "new" chip.
	LivePatchsetsSrc   string
	LivePatchsetsProps LivePatchsetsProps

	// ReviewSignalsSrc is the SSE-backed island that renders the Reviewers,
	// LGTMs, and Re-review cards live; the server-rendered cards stay inside
	// the mount as the pre-hydration fallback.
	ReviewSignalsSrc   string
	ReviewSignalsProps ReviewSignalsProps

	// DiffViewerSrc is the diff-viewer chunk URL; DiffViewerProps is the
	// initial bootstrap payload (reviewId, patchsetNum, repo, tipSha, files,
	// comments) embedded by WidgetMount. Plan 5.
	DiffViewerSrc   string
	DiffViewerProps DiffViewerProps

	// BootstrapSrc is the shared bootstrap chunk URL; the page loads it
	// as a module script to scan + mount the embedded widgets.
	BootstrapSrc string

	// ModulePreloads are the chunk URLs the page's islands need (bootstrap,
	// each mounted widget, and their static imports), emitted as
	// <link rel="modulepreload"> so they download in parallel instead of
	// one import hop at a time.
	ModulePreloads []string

	PublishCommand string

	// PR-synced surface — populated only when this review mirrors a GitHub
	// pull request (agg.Capabilities.IsPRSynced). The diff + checks card are
	// shared with native reviews and render unchanged.
	IsPRSynced   bool
	PRNumber     string   // OriginRef — the PR number, e.g. "12"
	PRURL        string   // gh_pull_requests.html_url
	CanEject     bool     // detach into a native review
	CanMergePR   bool     // merge the PR on GitHub
	CanClosePR   bool     // close the PR on GitHub
	CanCommentPR bool     // post a conversation comment to the PR
	MergeMethods []string // repo-allowed merge methods, squash first

	// ReviewLayoutSrc is the chunk URL for the tiny vanilla resize widget that
	// makes the rail / side panels drag-resizable (persisted to localStorage).
	ReviewLayoutSrc string

	// Landed is the strip under a landed review's title: when, by whom, as
	// which commit, and with which other reviews. nil for any other review.
	Landed *ReviewLanded
	// Rewritten is the notice that a history rewrite changed this
	// patchset's own diff; nil for any other.
	Rewritten *ReviewRewritten
	// Abandoned is the notice of an abandoned review: when, and why; nil
	// for any other review.
	Abandoned *ReviewAbandoned
	// CLA is the strip of an open lane review whose contributor has not
	// agreed to the repo's CLA yet; nil otherwise.
	CLA *ReviewCLA
	// Vouch is a lane review's vouch strip, for a writer on a repo with a
	// [vouch] policy whose lane author has no write; nil otherwise.
	Vouch *ReviewVouch
	// VouchSelf is what a contributor without write sees about their own
	// standing in the trust list; nil otherwise.
	VouchSelf *ReviewVouchSelf
	// Blocked: the repo's maintainers blocked the viewer.
	Blocked bool
}

// ReviewLanded says how a landed review landed.
type ReviewLanded struct {
	// When is the land time ("Sep 26 11:56" UTC); history.js rewrites it in
	// the viewer's zone from At (RFC3339). Both are "" when unrecorded.
	When      string
	WhenTitle string
	At        string
	// By is who landed it; an empty Handle (a review landed before GitStack
	// recorded the lander) leaves "by" out.
	By        HistoryPerson
	ShortSHA  string
	CommitURL string // "" when no landed commit was recorded
	// Together lists the other reviews landed in the same land action, top
	// of the stack first.
	Together   []ReviewLandedPeer
	HistoryURL string
	// Reverted is the strip under it when the server reverted this review
	// because it turned its base branch red; nil otherwise.
	Reverted *ReviewReverted
}

// ReviewReverted says how the server reverted a landed review: when, in
// which revert review, and which required checks failed on which base
// commit.
type ReviewReverted struct {
	When      string
	WhenTitle string
	At        string
	// RevertID is the revert review ("" when unrecorded), RevertURL its page.
	RevertID  string
	RevertURL string
	Branch    string
	ShortSHA  string
	CommitURL string
	Checks    []ReviewRevertedCheck
}

// ReviewRevertedCheck is one failing check, linked to its run when GitHub
// gave a link.
type ReviewRevertedCheck struct {
	Name string
	URL  string
}

// ReviewLandedPeer is another review that landed together with this one.
type ReviewLandedPeer struct {
	ReviewID string
	Title    string
	URL      string
}

// ReviewLayoutProps is the (currently empty) bootstrap payload for the
// review-layout resize widget. The widget reads everything it needs from the
// DOM + localStorage, but WidgetMount requires a props value, so this gives it
// a typed, stable shape to grow into.
type ReviewLayoutProps struct{}

type ReviewPatchsetRow struct {
	Num            int
	Kind           string
	TipSHA         string
	CommitCount    int
	CreatedAt      string
	PushedByHandle string
	IsCurrent      bool
	// Age is the push time as a short relative label ("2h ago"); "" when
	// unknown.
	Age string
}

type ReviewLineSummary struct {
	Added    int
	Modified int
	Removed  int
	Files    int
}

// ReviewNoiseFile is one changed file the code count leaves out. Kind is the
// server's noise classification: "generated", "lock file", "dependency
// manifest", or "state file".
type ReviewNoiseFile struct {
	Path  string
	Kind  string
	Lines int
}

// ReviewCommentLink is one thread root in the rail's Comments section.
type ReviewCommentLink struct {
	// Label is the thread's short location: "repo.templ:142" (file basename
	// and line) or "Review" for a review-wide thread.
	Label string
	// Path is the full file path, shown as the row's tooltip; "" for
	// review-wide threads.
	Path string
	// Line is the thread's anchor line (0 for review-wide threads), used to
	// order the rail the way the diff shows threads.
	Line   int
	Author string
	// Snippet is the first line of the root comment as plain text; the rail
	// truncates it with a CSS ellipsis.
	Snippet string
	Href    string
	// Status is "" / "active", "resolved", or a display status such as
	// "outdated" that the rail dims or flags.
	Status string
	// ReviewID is set on a sibling review's thread (the rail's "Elsewhere in
	// the stack" lines); "" for the current review's threads.
	ReviewID string
}

// ReviewCommentGroup buckets the comment rail's links by the review they
// belong to, in stack-nav order. Non-nil CommentGroups means the stack
// carries discussion beyond the current review; a nil slice keeps the
// flat single-review rail. Href is the sibling review's page ("" for the
// current review, which uses in-page anchors).
type ReviewCommentGroup struct {
	ReviewID  string
	Title     string
	Href      string
	IsCurrent bool
	Links     []ReviewCommentLink
}

type ReviewBaseOption struct {
	Key        string
	Label      string
	Detail     string
	IsSelected bool
	IsDefault  bool
}

type ReviewIdentityRow struct {
	Handle string
	Name   string
	ULID   string
	// AvatarURL is their avatar image; "" shows their initial.
	AvatarURL string
}

// ReviewerEntry is one person or group in a review's Reviewers list: who
// they are, whether they were asked, and their state, which every list
// draws the same way. State is the avatar ring (rv-person's data-state:
// "lgtm" green, "rereview" amber, "noted" or "none"), Word the one short
// word beside it ("approved", "outdated", "commented", "waiting",
// "queued", "can't approve") and Detail what the hover title adds ("LGTM
// on patch 3").
type ReviewerEntry struct {
	// Key is the reviewer key the API takes: a user's ULID, or a group's
	// key ("owners", "policy:<name>").
	Key string
	// Person is who they are; for a group, Person.Handle is its name and
	// GroupSize how many people are in it.
	Person    ReviewIdentityRow
	Group     bool
	GroupSize int
	Requested bool
	State     string
	Word      string
	Detail    string
	// CantApprove: their LGTM would not count on this review, so their
	// handle is struck through.
	CantApprove bool
	// GitHub: GitHub requested them on the pull request the review
	// mirrors; the picker marks the row and locks it.
	GitHub bool
	// Tag is "only here" for someone this review adds apart from its
	// stack's list, and "not here" for someone the stack's list names
	// that this review leaves out (such an entry is not requested).
	Tag string
	// Lock says why the viewer may not take this requested entry off,
	// "" when they may.
	Lock string
}

// ReviewersEdit is what the meta row's reviewer picker
// (/static/review-reviewers.js) works with. POST API/reviewers asks a
// person or group, DELETE API/reviewers/{key} takes one off, each with a
// scope ("stack" or "review"), and DELETE ResetAPI drops the review's
// own changes. GET Candidates?review=ReviewID ranks who to offer; the
// author is left out (AuthorULID).
type ReviewersEdit struct {
	API        string
	Candidates string
	ResetAPI   string
	AuthorULID string
	// MeAPI is read for the viewer's remembered scope, and ScopeAPI
	// remembers a new one.
	MeAPI    string
	ScopeAPI string
	// RemoveLock says why the viewer may not take off a reviewer GitStack
	// requested ("" when they may: a repo admin, or the author when the
	// review's policy does not return reviewers()).
	RemoveLock string
	// ReviewID names the review in the picker's words ("Notified when R4
	// is ready"); Draft says it is above its stack's ready line, so a
	// person it asks reads "queued".
	ReviewID string
	Draft    bool
	// Scoped: the stack has more than one open review, so the picker
	// offers "This review | Whole stack". Without it every change goes
	// to DefaultScope: "stack", or "review" on a pull request's review.
	Scoped       bool
	DefaultScope string
	// Needs are the policy's unmet requirements in words, which the
	// picker reads for the groups to offer under "Needed by policy";
	// OwnerNeeded says one of them asks for an owner's LGTM.
	Needs       []string
	OwnerNeeded bool
	// NotHere are who the stack's list asks for and this review leaves
	// out: listed unchecked under Requested, tagged "not here".
	NotHere []ReviewerEntry
}

type ReviewLGTMRow struct {
	Reviewer          ReviewIdentityRow
	GrantedAtPatchset int
	CreatedAt         string
}

type ReviewReReviewRow struct {
	Addressee ReviewIdentityRow
	Author    ReviewIdentityRow
	Message   string
	CreatedAt string
}

func reviewPageTitle(data ReviewPageData) string {
	if data.Title == "" {
		return data.ReviewID
	}
	return data.Title
}

func reviewRepoHref(data ReviewPageData) string {
	return "/" + url.PathEscape(data.Namespace) + "/" + url.PathEscape(data.Name)
}

func reviewBranchHref(data ReviewPageData) string {
	return reviewRepoHref(data) + "/branches/" + url.PathEscape(data.BranchName)
}

func reviewShellClass(data ReviewPageData) string {
	if data.HideDetails {
		return "c__rv is-diff-only"
	}
	return "c__rv"
}

func reviewTreeHref(data ReviewPageData) string {
	rev := data.BranchName
	if data.BrowseRev != "" {
		rev = data.BrowseRev
	}
	return reviewRepoHref(data) + "/tree/" + url.PathEscape(rev) + "/"
}

func reviewHref(data ReviewPageData, reviewID string) string {
	return reviewRepoHref(data) + "/reviews/" + url.PathEscape(reviewID)
}

// ReviewThreadsChangedEvent is the DOM event (dispatched on <body>) the
// review-signals island fires when the review's comment threads change; the
// rail's Comments section re-fetches itself on it. The island's copy lives
// in ui/widgets/review-signals/railRefresh.ts.
const ReviewThreadsChangedEvent = "gs-review-threads-changed"

// ReviewPageChangedEvent is the DOM event (dispatched on <body>) the
// review-signals island fires when it hears the stack change (any review or
// branch event but a comment or thread one); the header, the rail's Stack
// section, and the bar's CI counts re-fetch themselves on it. The island's
// copy lives in ui/widgets/review-signals/pageRefresh.ts.
const ReviewPageChangedEvent = "gs-review-page-changed"

// reviewRailRefreshURL is the rail refresh fragment for the page's review,
// patchset, and diff base (the base decides which files, and so which
// threads, the rail lists).
func reviewRailRefreshURL(data ReviewPageData) string {
	return withReviewBase(reviewPatchsetHref(data, data.PatchsetNum)+"/rail", data)
}

// reviewPageRefreshURL is this page itself (review, patchset, and diff
// base), which the header re-fetches when the review's status changes.
func reviewPageRefreshURL(data ReviewPageData) string {
	return withReviewBase(reviewPatchsetHref(data, data.PatchsetNum), data)
}

func withReviewBase(u string, data ReviewPageData) string {
	if data.BaseKey != "" {
		u += "?base=" + url.QueryEscape(data.BaseKey)
	}
	return u
}

// reviewStackHref links a stack row to its review's bare URL, which shows
// the latest patchset.
func reviewStackHref(data ReviewPageData, row OpenReviewRow) string {
	return reviewHref(data, row.ReviewID)
}

func reviewPatchsetHref(data ReviewPageData, patchset int) string {
	return reviewHref(data, data.ReviewID) + "/" + fmt.Sprintf("%d", patchset)
}

// reviewPatchMenuHref is a patch popover row's link. The newest patchset
// links to the bare review URL, so choosing it follows later pushes too;
// older ones pin their patchset.
func reviewPatchMenuHref(data ReviewPageData, patchset int) string {
	if patchset == data.LatestPatchsetNum {
		return reviewHref(data, data.ReviewID)
	}
	return reviewPatchsetHref(data, patchset)
}

// reviewBehindLatest reports whether the page is pinned to a patchset older
// than the review's newest, which the bar flags with a link to the latest.
func reviewBehindLatest(data ReviewPageData) bool {
	return data.Pinned && data.PatchsetNum < data.LatestPatchsetNum
}

// reviewLatestHref is the bar's link from an older pinned patchset to the
// latest: the bare review URL, compared against its default base.
func reviewLatestHref(data ReviewPageData) string {
	return reviewHref(data, data.ReviewID)
}

func reviewUncoveredHref(data ReviewPageData) string {
	return reviewRepoHref(data) + "/branches/" + url.PathEscape(data.BranchName) + "/uncovered"
}

func reviewBaseFormAction(data ReviewPageData) string {
	if data.IsUncovered {
		return reviewUncoveredHref(data)
	}
	return reviewPatchsetHref(data, data.PatchsetNum)
}

func reviewMainClass(data ReviewPageData) string {
	className := "c__rv-main"
	if data.IsUncovered {
		return className + " is-uncovered"
	}
	if data.NoPatchsets {
		return className + " is-pending-publish"
	}
	switch data.Status {
	case "landed":
		className += " is-landed"
	case "abandoned":
		className += " is-abandoned"
	case "open":
		if data.Approved {
			className += " has-lgtm"
		}
	default:
		if len(data.ActiveLGTMs) > 0 {
			className += " has-lgtm"
		}
	}
	return className
}

func reviewStackItemClass(data ReviewPageData, row OpenReviewRow) string {
	cls := "c__rv-stack-item"
	switch row.Status {
	case "landed":
		cls += " is-landed"
	case "abandoned":
		cls += " is-abandoned"
	}
	if row.Approved {
		cls += " is-approved"
	}
	if reviewStackDraft(data, row) {
		cls += " is-draft"
	}
	if row.ReviewID == data.ReviewID {
		cls += " is-current"
	}
	return cls
}

// reviewStackDraft reports whether the rail shows row as a draft: an open
// review above its stack's ready line, when the page knows the line.
func reviewStackDraft(data ReviewPageData, row OpenReviewRow) bool {
	return data.ReadyLine && row.Draft()
}

// reviewStackMovable reports whether the rail offers to move the ready line
// at row: the viewer may move it, and row is an open review the line
// governs.
func reviewStackMovable(data ReviewPageData, row OpenReviewRow) bool {
	return data.ReadyLine && data.CanSetReady && row.Status == "open" && row.Origin == ""
}

// reviewStackReadyCount is the rail head's count of ready reviews: "2 of 4
// ready", "none ready", "all ready"; "" when the page does not know the
// line or the stack has no open review.
func reviewStackReadyCount(data ReviewPageData) string {
	if !data.ReadyLine {
		return ""
	}
	open, ready := 0, 0
	for _, r := range data.StackRows {
		if r.Status == "open" {
			open++
			if r.Ready {
				ready++
			}
		}
	}
	switch {
	case open == 0:
		return ""
	case ready == 0:
		return "none ready"
	case ready == open:
		return "all ready"
	}
	return itoa(ready) + " of " + itoa(open) + " ready"
}

func reviewUncoveredStackItemClass(data ReviewPageData) string {
	if data.IsUncovered {
		return "c__rv-stack-item is-uncovered is-current"
	}
	return "c__rv-stack-item is-uncovered"
}

func reviewPatchsetClass(row ReviewPatchsetRow) string {
	if row.IsCurrent {
		return "rv-pop-opt rv-patch is-selected"
	}
	return "rv-pop-opt rv-patch"
}

// reviewPatchsetsNewestFirst orders the patch popover newest first, so the
// latest push sits nearest the trigger.
func reviewPatchsetsNewestFirst(data ReviewPageData) []ReviewPatchsetRow {
	out := make([]ReviewPatchsetRow, len(data.Patchsets))
	for i, row := range data.Patchsets {
		out[len(out)-1-i] = row
	}
	return out
}

// reviewPatchsetPositionWords is the patch half of the compare control:
// "4 of 4".
func reviewPatchsetPositionWords(data ReviewPageData) string {
	if total := len(data.Patchsets); total > 0 {
		return fmt.Sprintf("%d of %d", data.PatchsetNum, total)
	}
	return itoa(data.PatchsetNum)
}

// reviewPatchTriggerLabel is the patch trigger's accessible name and tooltip,
// which carry the full text when the bar is too narrow to spell it out.
func reviewPatchTriggerLabel(data ReviewPageData) string {
	return "Showing patch " + reviewPatchsetPositionWords(data)
}

// reviewBaseTriggerKicker is the dim lead-in on the base half of the compare
// control: "vs parent" for a parent review, else plain "vs".
func reviewBaseTriggerKicker(data ReviewPageData) string {
	if data.BaseKey == "parent" {
		return "vs parent"
	}
	return "vs"
}

// reviewBaseTriggerLabel is the base trigger's accessible name and tooltip.
func reviewBaseTriggerLabel(data ReviewPageData) string {
	switch data.BaseKey {
	case "parent":
		return "Compared to parent review " + reviewBaseLabel(data)
	case "recorded":
		return "Compared to the recorded base " + data.BaseDetail
	default:
		return "Compared to " + reviewBaseLabel(data)
	}
}

func isPatchsetBaseKey(key string) bool {
	return strings.HasPrefix(key, "patchset:")
}

// reviewBaseMainOptions are the compare bases that are not earlier patches of
// this review, the default first.
func reviewBaseMainOptions(data ReviewPageData) []ReviewBaseOption {
	var def, rest []ReviewBaseOption
	for _, opt := range data.BaseOptions {
		switch {
		case isPatchsetBaseKey(opt.Key):
		case opt.IsDefault:
			def = append(def, opt)
		default:
			rest = append(rest, opt)
		}
	}
	return append(def, rest...)
}

// reviewBasePatchsetOptions are the "Earlier patches of RN" bases, newest
// first.
func reviewBasePatchsetOptions(data ReviewPageData) []ReviewBaseOption {
	var out []ReviewBaseOption
	for _, opt := range data.BaseOptions {
		if isPatchsetBaseKey(opt.Key) {
			out = append([]ReviewBaseOption{opt}, out...)
		}
	}
	return out
}

// reviewBaseOptionHref navigates exactly as the old Base select form did: a
// GET of the viewed patchset (or uncovered page) carrying base=<key>.
func reviewBaseOptionHref(data ReviewPageData, opt ReviewBaseOption) string {
	return reviewBaseFormAction(data) + "?base=" + url.QueryEscape(opt.Key)
}

func reviewBaseOptionPatchset(opt ReviewBaseOption) int {
	n, err := strconv.Atoi(strings.TrimPrefix(opt.Key, "patchset:"))
	if err != nil {
		return 0
	}
	return n
}

// reviewBaseOptionTitle is an option's first line in the base popover.
func reviewBaseOptionTitle(opt ReviewBaseOption) string {
	switch {
	case opt.Key == "parent":
		return "Parent review " + opt.Label
	case opt.Key == "recorded":
		return "Recorded base " + opt.Detail
	case isPatchsetBaseKey(opt.Key):
		return fmt.Sprintf("Patch %d", reviewBaseOptionPatchset(opt))
	default:
		return opt.Label
	}
}

// reviewBaseOptionAge is the dim age after an earlier patch's title.
func reviewBaseOptionAge(data ReviewPageData, opt ReviewBaseOption) string {
	if !isPatchsetBaseKey(opt.Key) {
		return ""
	}
	num := reviewBaseOptionPatchset(opt)
	for _, row := range data.Patchsets {
		if row.Num == num {
			return row.Age
		}
	}
	return ""
}

// reviewBaseOptionHint explains each compare base in plain language.
func reviewBaseOptionHint(opt ReviewBaseOption) string {
	switch {
	case isPatchsetBaseKey(opt.Key):
		if num := reviewBaseOptionPatchset(opt); num > 1 {
			return fmt.Sprintf("What changed since patch %d", num)
		}
		return "What changed since the first push"
	case opt.IsDefault:
		return "Just this review's changes. Default."
	case opt.Key == "branch":
		return "Everything on the branch up to this review"
	default:
		return opt.Detail
	}
}

// reviewElsewhereLinks is the rail's "Elsewhere in the stack" list: every
// thread on a sibling review, in stack order, as one compact line each.
func reviewElsewhereLinks(data ReviewPageData) []ReviewCommentLink {
	var out []ReviewCommentLink
	for _, g := range data.CommentGroups {
		if g.IsCurrent {
			continue
		}
		for _, l := range g.Links {
			if l.ReviewID == "" {
				l.ReviewID = g.ReviewID
			}
			out = append(out, l)
		}
	}
	return out
}

// reviewElsewhereState is the trailing state word on an "Elsewhere in the
// stack" line.
func reviewElsewhereState(row ReviewCommentLink) string {
	if row.Status == "" || row.Status == "active" {
		return "open"
	}
	return row.Status
}

// reviewCommentWho is the right-hand side of a thread row: the author, plus
// any non-active status ("dana · resolved", "sam · outdated").
func reviewCommentWho(row ReviewCommentLink) string {
	who := row.Author
	if row.Status != "" && row.Status != "active" {
		if who != "" {
			who += " · "
		}
		who += row.Status
	}
	return who
}

// reviewFilesLabel is the Files header meta: the count, plus the active
// compare base's short label ("7 · vs R802").
func reviewFilesLabel(data ReviewPageData) string {
	label := itoa(len(data.FileRows))
	if data.IsUncovered || data.NoPatchsets {
		return label
	}
	if base := reviewBaseLabel(data); base != "" {
		label += " · vs " + base
	}
	return label
}

// reviewStackBaseLabel names the square base node at the top of the stack
// rail: the branch the stack is based on.
func reviewStackBaseLabel(data ReviewPageData) string {
	if data.BaseBranch != "" {
		return data.BaseBranch
	}
	return "base branch"
}

// reviewStackSizeLines is the count a stack row shows: its code lines, like
// the review page's size line. A review that changes only generated, lock,
// dependency, or state files falls back to all its lines so the row still
// shows its size; the tooltip says what those lines are.
func reviewStackSizeLines(row OpenReviewRow) ReviewLineSummary {
	if reviewHasLines(row.CodeDiffSummary) {
		return row.CodeDiffSummary
	}
	return row.DiffSummary
}

// reviewStackSizeTitle is the tooltip on a stack row's size: the same text as
// the review page's size line ("9 files · +43 · 21 lines in generated
// files").
func reviewStackSizeTitle(row OpenReviewRow) string {
	return reviewSizeText(row.DiffSummary.Files, row.CodeDiffSummary, row.NoiseFiles)
}

func reviewCommentLinkClass(row ReviewCommentLink) string {
	if row.Status != "" && row.Status != "active" {
		return "c__rv-comment-link is-" + row.Status
	}
	return "c__rv-comment-link"
}

// reviewBaseNote is the fine print at the foot of the base popover: what the
// diff is being taken against, down to the commit.
func reviewBaseNote(data ReviewPageData) string {
	sha := ""
	if data.BaseSHA != "" {
		sha = shortSHA(data.BaseSHA)
	}
	switch {
	case data.BaseKey == "parent":
		note := "Diffing against parent review " + reviewBaseLabel(data)
		for _, row := range data.StackRows {
			if row.ReviewID == reviewBaseLabel(data) && row.LatestPatchset > 0 {
				note += fmt.Sprintf(" at patch %d", row.LatestPatchset)
			}
		}
		if sha != "" {
			note += " (" + sha + ")"
		}
		return note + "."
	case data.BaseKey == "recorded":
		return "Diffing against the base patch " + itoa(data.PatchsetNum) + " was pushed on (" + data.BaseDetail + ")."
	case isPatchsetBaseKey(data.BaseKey):
		return "Diffing against patch " + strings.TrimPrefix(data.BaseKey, "patchset:") + " of " + data.ReviewID + ", with changes from lower reviews left out."
	case data.BaseKey == "branch" && sha != "":
		return "Diffing against " + reviewBaseLabel(data) + " at " + sha + "."
	}
	return ""
}

func reviewPatchsetMeta(row ReviewPatchsetRow) string {
	commitLabel := "commits"
	if row.CommitCount == 1 {
		commitLabel = "commit"
	}
	meta := fmt.Sprintf("%d %s", row.CommitCount, commitLabel)
	if row.Age != "" {
		meta += " · " + row.Age
	}
	return meta
}

func reviewBaseLabel(data ReviewPageData) string {
	if data.BaseLabel != "" {
		return data.BaseLabel
	}
	return data.BaseBranch
}

// reviewLandLabel is the server-rendered placeholder's Land text, matching
// the island's landLabel: "Land 3 reviews", or "Land" for one.
func reviewLandLabel(data ReviewPageData) string {
	if n := data.ActionPanelProps.Capabilities.LandReviewCount; n > 1 {
		return fmt.Sprintf("Land %d reviews", n)
	}
	return "Land"
}

// reviewOpenThreadsLabel is the thread jump's placeholder: "3 open threads".
func reviewOpenThreadsLabel(n int) string {
	if n == 1 {
		return "1 open thread"
	}
	return fmt.Sprintf("%d open threads", n)
}

// ReviewRewritten is who rewrote the repo's history, and when.
type ReviewRewritten struct {
	By                  string
	When, WhenTitle, At string
}
