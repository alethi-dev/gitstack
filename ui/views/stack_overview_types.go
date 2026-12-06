package views

import (
	"net/url"
	"strconv"
)

// StackOverviewData is the stack overview page (/:ns/:name/branches/:branch):
// the stack's description and every review in it with its status, inside
// the review page's shell.
type StackOverviewData struct {
	Namespace  string
	Name       string
	BranchName string
	BaseBranch string
	CSRFToken  string

	// HasManifest is false for a branch with no review carved yet.
	HasManifest bool
	// Reviews are the stack's reviews bottom first, landed ones included.
	Reviews   []StackOverviewReview
	Uncovered UncoveredCommitSegment

	// The stack description: HeadlineHTML is its first line when that reads
	// as a heading (the page's title) and Headline the same as plain text
	// (the rail's Overview row, a link), DescriptionHTML the rest,
	// Description the raw text the edit form starts from.
	HeadlineHTML    string
	Headline        string
	DescriptionHTML string
	Description     string
	// CanEditDescription offers the Edit button and its form.
	CanEditDescription bool
	// ReadyLine: each open row's Ready says whether it is at or below the
	// stack's ready line, so the rows and the rail draw drafts and count
	// what is ready. CanSetReady: the viewer may move the line, so each
	// open native row offers to ("Ready through here", "Back to draft").
	ReadyLine   bool
	CanSetReady bool

	// AuthorHandle and AuthorAvatarURL are the bottom review's author, the
	// person who started the stack; PushedAge is how long ago the stack's
	// newest patchset was pushed.
	AuthorHandle    string
	AuthorAvatarURL string
	PushedAge       string
	// FileCount and Delta are the whole stack's size against its base.
	FileCount int
	Delta     ReviewLineSummary

	// Next is the review the bar's primary button opens; NextLabel its
	// words ("Review R5", "Start with R3"). "" when the stack has none open.
	Next      string
	NextLabel string

	StackOverviewSrc   string
	StackOverviewProps StackOverviewProps
	BootstrapSrc       string
	ModulePreloads     []string
}

// StackOverviewReview is one review as the overview lists it.
type StackOverviewReview struct {
	Row OpenReviewRow
	// Chip is the review's status chip state (reviewChipWords), the one its
	// own page's header shows.
	Chip string
	// ChipWord is the chip's word when it is the bar's headline ("2 checks
	// errored", "Policy broken", "Waiting on triage"); "" uses the state's.
	ChipWord string
	// Patchset is the latest patchset, the one the hover card describes.
	Patchset int
	// OpenThreads is the review's unresolved comment threads.
	OpenThreads int
	// Summary is the first paragraph of the review's description (its
	// commits' bodies) as plain text, since it sits in the row's link; ""
	// when it has none.
	Summary string
}

// StackOverviewProps is the stack-overview island's props: the reviews whose
// status cards it fills on hover.
type StackOverviewProps struct {
	Repo    string                     `json:"repo"`
	Branch  string                     `json:"branch"`
	Reviews []StackOverviewIslandEntry `json:"reviews"`
}

// StackOverviewIslandEntry names one open review and the patchset its card
// reads.
type StackOverviewIslandEntry struct {
	ReviewID string `json:"review_id"`
	Patchset int    `json:"patchset"`
}

// StackOverviewHref is a branch's stack overview page.
func StackOverviewHref(ns, name, branch string) string {
	return "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/branches/" + url.PathEscape(branch)
}

// branchDescriptionURL is the stack description's edit endpoint.
func branchDescriptionURL(ns, name, branch string) string {
	return StackOverviewHref(ns, name, branch) + "/description"
}

// pluralReviews is "1 review" / "4 reviews".
func pluralReviews(n int) string {
	if n == 1 {
		return "1 review"
	}
	return strconv.Itoa(n) + " reviews"
}

// railData is the review page data the overview's rail and ribbon render
// from: the same stack rows, with no review viewed.
func (d StackOverviewData) railData() ReviewPageData {
	rows := make([]OpenReviewRow, 0, len(d.Reviews))
	for _, r := range d.Reviews {
		rows = append(rows, r.Row)
	}
	return ReviewPageData{
		Namespace:   d.Namespace,
		Name:        d.Name,
		Repo:        d.Namespace + "/" + d.Name,
		BranchName:  d.BranchName,
		BaseBranch:  d.BaseBranch,
		StackRows:   rows,
		Uncovered:   d.Uncovered,
		ReadyLine:   d.ReadyLine,
		CanSetReady: d.CanSetReady,
	}
}

// stackOverviewOpenCount is the stack's open reviews.
func stackOverviewOpenCount(d StackOverviewData) int {
	n := 0
	for _, r := range d.Reviews {
		if r.Row.Status == "open" {
			n++
		}
	}
	return n
}

// stackOverviewCountLabel is the ribbon's and the Reviews box's count:
// "4 open", or with landed reviews "1 landed · 3 open".
func stackOverviewCountLabel(d StackOverviewData) string {
	open := stackOverviewOpenCount(d)
	landed := 0
	for _, r := range d.Reviews {
		if r.Row.Status == "landed" {
			landed++
		}
	}
	label := strconv.Itoa(open) + " open"
	if landed > 0 {
		label = strconv.Itoa(landed) + " landed · " + label
	}
	if !d.ReadyLine || open == 0 {
		return label
	}
	ready := 0
	for _, r := range d.Reviews {
		if r.Row.Status == "open" && r.Row.Ready {
			ready++
		}
	}
	switch ready {
	case 0:
		return label + " · none ready"
	case open:
		return label + " · all ready"
	}
	return label + " · " + strconv.Itoa(ready) + " ready"
}

// stackOverviewDraft reports whether the overview shows r as a draft: an
// open review above the stack's ready line, when the page knows the line.
func stackOverviewDraft(d StackOverviewData, r StackOverviewReview) bool {
	return d.ReadyLine && r.Row.Draft()
}

// stackOverviewMovable reports whether the overview offers to move the
// ready line at r: the viewer may move it, and r is an open review the
// line governs (a review synced from a pull request is always ready).
func stackOverviewMovable(d StackOverviewData, r StackOverviewReview) bool {
	return d.ReadyLine && d.CanSetReady && r.Row.Status == "open" && r.Row.Origin == ""
}

// readyMoveTarget is the ready state a move button asks for.
func readyMoveTarget(draft bool) string {
	if draft {
		return "true"
	}
	return "false"
}

// stackOverviewChipLabel is a row chip's word.
func stackOverviewChipLabel(r StackOverviewReview) string {
	if r.ChipWord != "" {
		return r.ChipWord
	}
	if w, ok := reviewChipWords[r.Chip]; ok {
		return w
	}
	return reviewChipWords["neutral"]
}

// stackOverviewReviewHref opens a review from the overview.
func stackOverviewReviewHref(d StackOverviewData, reviewID string) string {
	return "/" + url.PathEscape(d.Namespace) + "/" + url.PathEscape(d.Name) + "/reviews/" + url.PathEscape(reviewID)
}

// stackOverviewTitle is the page's tab title.
func stackOverviewTitle(d StackOverviewData) string {
	return d.Namespace + "/" + d.Name + " · " + d.BranchName
}

// stackOverviewCardID is a row's hover card element id.
func stackOverviewCardID(reviewID string) string {
	return "so-card-" + reviewID
}
