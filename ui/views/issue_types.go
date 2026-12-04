package views

import (
	"sort"
	"time"
)

// The repo's issues pages: /{ns}/{name}/issues, /{ns}/{name}/issues/{ref}
// and /{ns}/{name}/issues/new. The view model names no tracker. Each issue
// carries its Source, so issues from GitStack's own tracker, GitHub's and
// an outside one sit in the same list.

// Issue list tabs. Linked ("In a stack") shows only when the server knows
// which stacks name which issues (IssueListData.ShowLinks).
const (
	IssuesStateOpen   = "open"
	IssuesStateLinked = "linked"
	IssuesStateClosed = "closed"
	IssuesStateAll    = "all"
)

// IssueSource is where an issue lives and how that place names it.
type IssueSource struct {
	// Kind is the tracker: "gitstack", "github".
	Kind string
	// Label is the tracker as people read it, the rail's heading: "GitHub".
	Label string
	// Ref is the issue as the tracker names it: "acme/acme-pay#12", "I12".
	Ref string
	// URL is the issue's page on the tracker; "" when it has none or it is
	// this page.
	URL string
	// Builtin marks the repo's own tracker (GitStack's), whose issues a
	// merged list leaves unmarked: only the others carry a source chip.
	Builtin bool
}

// IssueSourceTab is one choice of the list's source filter.
type IssueSourceTab struct {
	// Kind is the tracker's kind, "" for every source.
	Kind   string
	Label  string
	URL    string
	Active bool
}

// IssuePerson is someone on an issue: an assignee, or one who could be.
type IssuePerson struct {
	Handle string
	// AvatarURL is their picture, "" for none (their initial shows).
	AvatarURL string
}

// IssueLabel is one label chip.
type IssueLabel struct {
	Name string
	// Tint is the chip's inline style, its hue and chroma as the --lh and
	// --lc custom properties ("--lh: 20; --lc: 0.14"); "" is a neutral
	// chip (a grey label, or one with no color).
	Tint string
}

// IssueLinkedReview is a stack that names the issue (gs review create
// --fixes), shown by one of its reviews.
type IssueLinkedReview struct {
	// Branch is the stack's branch.
	Branch   string
	ReviewID string
	Title    string
	URL      string
	// Landed marks a stack that has landed; an open one shows as pending.
	Landed bool
	// Note is the rail's line under the review: "needs LGTM · closes on
	// land", "landed Nov 10, closed this issue".
	Note string
	// Stack is an open stack as the /stacks page shows it for the viewer:
	// its top review's status chip, its status in words ("Needs your
	// review", "Checks failing") and each review's approval. nil for a
	// landed stack, or when the server could not evaluate it.
	Stack *StacksRow
}

// IssueRow is one issue, in the list and atop its own page.
type IssueRow struct {
	// Ref is the issue as people type it now: "I12", "#12".
	Ref         string
	Title       string
	State       string // "open" | "closed"
	StateReason string // "completed" | "not_planned" | "reopened" | ""
	Author      string
	// AuthorAvatarURL is the author's picture, "" for none.
	AuthorAvatarURL string
	Labels          []IssueLabel
	Assignees       []IssuePerson
	// Comments counts the comments; -1 when the tracker does not say.
	Comments int
	Source   IssueSource
	// URL is the issue's page here.
	URL string
	// Opened is the day it was opened ("Nov 24"); Updated and Closed are
	// relative ("2h ago"). Each *Title is the exact UTC time for a tooltip.
	Opened, OpenedTitle   string
	Updated, UpdatedTitle string
	Closed, ClosedTitle   string
	// Link is the stack that names the issue; nil when none does, or when
	// the server knows no links.
	Link *IssueLinkedReview
	// DuplicateOf is, for an issue closed as a duplicate, the issue it
	// repeats; nil otherwise, or when the viewer can't see that issue.
	DuplicateOf *IssueRef
	// Taggable is an issue whose labels and assignees are edited here
	// (GitStack's own), which the triage bar may label and assign.
	Taggable bool
}

// IssueRef is another issue an issue names: its reference as people type
// it now, its title ("" when not read) and its page here.
type IssueRef struct {
	Ref, Title, URL string
}

// IssueTab is one state tab over the list.
type IssueTab struct {
	Key    string
	Label  string
	URL    string
	Count  int
	Active bool
}

// IssueListData is the list page.
type IssueListData struct {
	Namespace string
	Name      string
	CSRF      string
	// BaseURL is "/<ns>/<name>/issues".
	BaseURL string
	State   string // IssuesState*
	Query   string
	Tabs    []IssueTab
	// ShowLinks is whether the server knows which stacks name which
	// issues: it adds the Linked review column and the In a stack tab.
	ShowLinks bool
	Issues    []IssueRow
	// IDWidth is the widest issue reference on the page, prefix included,
	// in characters, so every title starts in the same place.
	IDWidth int
	// Source is the source filter's kind, "" for every source; Sources its
	// choices, none when the viewer sees one source, and then rows carry
	// no source chip.
	Source  string
	Sources []IssueSourceTab
	// Unavailable names the sources that did not answer in time.
	Unavailable []string
	// Total counts the issues the tab and search match; From and To are the
	// 1-based positions of the first and last rows. TotalKnown is false
	// when a source could not count.
	Total, From, To  int
	TotalKnown       bool
	PrevURL, NextURL string
	// NewIssueURL is the new-issue form, "" when the viewer can't file.
	NewIssueURL string
	// EmptyMessage says why the page lists nothing.
	EmptyMessage string
	// Quick are the quick views (Mine, Unassigned; Created by me for a
	// reader) and Menus the filter menus (Label, Assignee, Source), in
	// order. Each choice links to its view.
	Quick []IssueQuickView
	Menus []IssueFilterMenu
	// Filtered is whether a search or a filter narrows the tab; ClearURL
	// is the tab with none.
	Filtered bool
	ClearURL string
	// Hidden is the view's filters the search form carries along.
	Hidden []IssueHiddenField
	// Unassignable names the sources an assignee view left out: their
	// issues are assigned at the tracker.
	Unassignable []string
	// FirstIssue is a repo with no issues yet in any source the viewer
	// sees, which the list greets with how to file the first.
	FirstIssue bool
	// NoMatch says what a filtered list that shows nothing looked for.
	NoMatch IssueNoMatch
	// CanTriage gives a writer the rows' check boxes and the triage bar,
	// which posts to BulkAPI ("/api/v1/repos/<ns>/<name>/issues/bulk") and
	// offers BulkLabels and BulkPeople.
	CanTriage  bool
	BulkAPI    string
	BulkLabels []IssueLabel
	BulkPeople []IssuePerson
}

// IssueNoMatch is a filtered list's empty line: Lead, the label it looked
// for as a chip, then Tail ("No open issues with [flaky] assigned to
// you").
type IssueNoMatch struct {
	Lead  string
	Label *IssueLabel
	Tail  string
}

// IssueQuickView is one quick view over the list: Mine, Unassigned,
// Created by me. Its URL picks it, or drops it when Active.
type IssueQuickView struct {
	Key    string
	Label  string
	URL    string
	Count  int
	Active bool
}

// IssueFilterMenu is one filter menu over the list: Label, Assignee or
// Source. A picked Value shows on the menu's button beside a link that
// drops it (ClearURL).
type IssueFilterMenu struct {
	Key   string
	Label string
	// Filter is the menu's filter box placeholder, "" for a menu with
	// none.
	Filter string
	// Person marks a menu of people, whose choices show their avatars.
	Person bool
	// Value is the picked choice as it shows ("flaky", "robin"), "" when
	// none is; ValueTint and ValueAvatarURL dress it as its choice does.
	Value          string
	ValueTint      string
	ValueAvatarURL string
	ClearURL       string
	Choices        []IssueFilterChoice
}

// IssueFilterChoice is one choice of a filter menu.
type IssueFilterChoice struct {
	Label string
	// Tint is a label's color (IssueLabel.Tint), AvatarURL a person's
	// picture, Kind a source's tracker kind.
	Tint      string
	AvatarURL string
	Kind      string
	URL       string
	Active    bool
}

// IssueHiddenField is a filter the list's search form submits along.
type IssueHiddenField struct {
	Name, Value string
}

// IssueDetailData is one issue's page.
type IssueDetailData struct {
	Namespace string
	Name      string
	CSRF      string
	// ListURL is the list the breadcrumb returns to.
	ListURL string
	// Elsewhere marks an outside tracker's issue (an HTTP adapter's),
	// whose description and comments stay at the tracker: the page shows
	// what the tracker reports and links out (Issue.Source.URL).
	Elsewhere bool
	// CanWrite is whether the viewer has write: labels and assignees.
	CanWrite bool
	// CanComment shows the composer; CanClose its close menu and reopen
	// button (a writer, or the author where the tracker takes readers'
	// writes). CanDuplicate adds Duplicate of to the menu, for a tracker
	// that closes duplicates (GitStack's own).
	CanComment, CanClose, CanDuplicate bool
	// IssuesAPI is the repo's issue list API, which the Duplicate of
	// search reads: "/api/v1/repos/<ns>/<name>/issues".
	IssuesAPI string
	// APIPath is the issue's JSON API path, which the page's buttons post
	// to: "/api/v1/repos/<ns>/<name>/issues/I12".
	APIPath string
	// Editable is whether the issue's labels and assignees are edited here
	// (GitStack's own); RepoLabels and Assignable are the picker's choices.
	Editable   bool
	RepoLabels []IssueLabel
	Assignable []IssuePerson
	// SignInURL is where a signed-out viewer signs in to comment, "" when
	// signed in or the tracker takes no comments from readers.
	SignInURL string
	// Viewer is the signed-in viewer's handle and ViewerAvatarURL their
	// picture, for the composer's avatar.
	Viewer          string
	ViewerAvatarURL string
	Issue           IssueRow
	BodyHTML        string // sanitized markdown HTML (rendered server-side)
	// Body is the issue's text as written, for its editor; CanEdit lets
	// the viewer change the title and the text in place (its author where
	// the tracker takes readers' writes, or a writer, on a tracker edited
	// here).
	Body    string
	CanEdit bool
	// CreatedTitle is the exact time the issue was opened, and Created that
	// time relative ("2d ago"), for the first card's header.
	Created, CreatedTitle string
	Comments              []IssueCommentRow
	// CanSubscribe shows a signed-in viewer the rail's Notifications, on a
	// tracker GitStack sends the emails of; Subscribed is whether they
	// follow the issue, and SubscriptionAPI where the button puts it.
	CanSubscribe, Subscribed bool
	SubscriptionAPI          string
	// StartCommand is the command that starts a branch for the issue
	// ("gs issue start I3"), offered to a writer while the issue is open
	// and no stack names it; "" otherwise.
	StartCommand string
	// Events are the issue's one-line history (labels, assignees, title,
	// state, stacks), which the chain interleaves with Comments by time.
	Events []IssueEventRow
}

// IssueTimelineItem is one entry of the chain under the issue's text: a
// comment card or a one-line event.
type IssueTimelineItem struct {
	Comment *IssueCommentRow
	Event   *IssueEventRow
}

// Timeline is the comments and the events in time order. An entry with no
// time keeps its place after the entries before it.
func (d IssueDetailData) Timeline() []IssueTimelineItem {
	out := make([]IssueTimelineItem, 0, len(d.Comments)+len(d.Events))
	for i := range d.Comments {
		out = append(out, IssueTimelineItem{Comment: &d.Comments[i]})
	}
	for i := range d.Events {
		out = append(out, IssueTimelineItem{Event: &d.Events[i]})
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].at(), out[j].at()
		return !a.IsZero() && !b.IsZero() && a.Before(b)
	})
	return out
}

func (it IssueTimelineItem) at() time.Time {
	if it.Comment != nil {
		return it.Comment.At
	}
	return it.Event.At
}

// Issue event kinds, IssueEventRow.Kind.
const (
	IssueEventLabeled  = "labeled"
	IssueEventAssigned = "assigned"
	IssueEventRetitled = "retitled"
	IssueEventClosed   = "closed"
	IssueEventReopened = "reopened"
	IssueEventLinked   = "linked"
	IssueEventUnlinked = "unlinked"
	// IssueEventLanded is a close by a stack that landed.
	IssueEventLanded = "landed"
)

// IssueEventRow is one line of an issue's history.
type IssueEventRow struct {
	Kind string
	// Actor is who made the change, "" for GitStack itself.
	Actor string
	// When is relative ("2d ago"); WhenTitle the exact UTC time; At sorts
	// it among the comments.
	When, WhenTitle string
	At              time.Time
	// Added and Removed are the labels a Labeled line names.
	Added, Removed []IssueLabel
	// Assigned and Unassigned are the people an Assigned line names; Self
	// marks the actor assigning only themselves.
	Assigned, Unassigned []IssuePerson
	Self                 bool
	// From and To are a Retitled line's titles.
	From, To string
	// Reason is a Closed line's close reason; DuplicateOf the issue a
	// duplicate repeats, nil when the viewer can't see it.
	Reason      string
	DuplicateOf *IssueRef
	// Branch is a Linked, Unlinked or Landed line's stack, BranchURL its
	// page; Review the review that shows it (the top review when linked,
	// the last that landed when it closed the issue).
	Branch, BranchURL string
	Review            *IssueRef
}

// IssueCommentRow is one comment on the chain.
type IssueCommentRow struct {
	ID     string
	Author string
	// AuthorAvatarURL is the author's picture, "" for none.
	AuthorAvatarURL string
	BodyHTML        string // sanitized markdown HTML (rendered server-side)
	// When is relative ("1d ago"); WhenTitle the exact UTC time; At sorts
	// it among the events.
	When, WhenTitle string
	At              time.Time
	ViaGitStack     bool
	// Edited marks a comment changed since it was posted.
	Edited bool
	// Body is the comment as written, for its editor; APIPath its JSON
	// API path. CanEdit lets its author change it, CanDelete its author or
	// a writer remove it, on a tracker whose comments are edited here.
	Body               string
	APIPath            string
	CanEdit, CanDelete bool
}

// IssueCreatorChoice is one tracker the new-issue form can file in.
type IssueCreatorChoice struct {
	Kind  string
	Label string
	// Default is the repo's default tracker, picked when the form opens.
	Default bool
	// Assigns: the tracker takes assignees from GitStack (its own).
	Assigns bool
}

// IssueTemplateChoice is one issue template the new-issue form offers:
// its file's slug, its name, a line about it, and what it fills in.
type IssueTemplateChoice struct {
	Slug, Name, About string
	Title, Body       string
	Labels            []string
}

// IssueNewData is the new-issue form, /{ns}/{name}/issues/new.
type IssueNewData struct {
	Namespace string
	Name      string
	CSRF      string
	ListURL   string
	// APIPath is where the form posts: "/api/v1/repos/<ns>/<name>/issues".
	APIPath string
	// SimilarURL is the Similar issues fragment the title box asks for as
	// it changes: "/<ns>/<name>/issues/similar".
	SimilarURL string
	// Viewer is the viewer's handle and ViewerAvatarURL their picture.
	Viewer          string
	ViewerAvatarURL string
	// Title is the title the form opens with (?title=, from the search
	// bar's New issue, under the picked template's prefix), and Body the
	// text, the picked template's; "" for none.
	Title, Body string
	// Templates are the repo's issue templates, which a chooser over the
	// form offers with Blank; Template is the picked one's slug, "" for
	// Blank. TemplateLabels are its labels, checked in the label picker.
	Templates      []IssueTemplateChoice
	Template       string
	TemplateLabels []IssueLabel
	// Creators are the trackers the viewer may file in, the default
	// first; the source picker shows when there is more than one.
	Creators []IssueCreatorChoice
	// CanTag is whether the viewer labels and assigns (write);
	// RepoLabels and Assignable are the pickers' choices.
	CanTag     bool
	RepoLabels []IssueLabel
	Assignable []IssuePerson
}
