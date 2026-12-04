package connect

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Issue trackers (docs/design/2026-11-24-issue-trackers.md). Every tracker
// a repo uses is an integrations row with job "issues", and a reference
// to one of its issues is a prefix and a key ("#12", "I12", "ENG-12").
// Core keeps the prefix map, the stacks that name each issue
// (issue_links) and the closes it owes (issue_closes); a tracker answers
// only for its own issues.

// Tracker is one issue tracker. Core resolves prefixes, keeps links and
// decides when to close; a tracker answers for its own issues.
type Tracker interface {
	// Kind is the tracker's stable name ("github", "gitstack", "http"),
	// the kind of its integrations.
	Kind() string
	// Label is the tracker's name as people read it ("GitHub").
	Label() string
	// Setup is the fields the connect form asks for.
	Setup() []Field
	// Validate checks settings and secrets with the tracker before
	// anything is saved, as CI.Validate does.
	Validate(ctx context.Context, settings, secrets map[string]string) (Validated, error)

	// ValidKey reports whether key is well formed for this tracker
	// ("12", "ENG-12"). Syntax only; never calls the tracker.
	ValidKey(in Integration, key string) bool
	// List answers one page of the combined list for this source.
	List(ctx context.Context, in Integration, q IssueQuery) (IssuePage, error)
	// Lookup reads what keys name. A key the tracker does not have is
	// absent from the map, not an error.
	Lookup(ctx context.Context, in Integration, keys []string) (map[string]Issue, error)
	// Link tells the tracker a stack names key, so the issue shows it.
	// Safe to call twice. It never changes the issue's state.
	Link(ctx context.Context, in Integration, key string, s Stack) error
	// Close marks key done with a back-reference to the landed reviews.
	// An issue already closed is success.
	Close(ctx context.Context, in Integration, key string, done Done) error
}

// Pages is a tracker whose issues GitStack renders in full: GitStack and
// GitHub. Others link out.
type Pages interface {
	// Get reads one issue and its comments, oldest first; a key the
	// tracker does not have is ErrNoIssue.
	Get(ctx context.Context, in Integration, key string) (Issue, []IssueComment, error)
	// Comment adds a comment as actor.
	Comment(ctx context.Context, in Integration, key, body string, actor Actor) error
	// SetState closes (with reason ReasonCompleted or ReasonNotPlanned)
	// or reopens key as actor.
	SetState(ctx context.Context, in Integration, key string, state State, reason string, actor Actor) error
}

// CommentEditor is a tracker whose comments GitStack edits and deletes:
// GitStack's own. Who may do which is the caller's call; the tracker
// answers ErrNoComment for a comment key does not have.
type CommentEditor interface {
	EditComment(ctx context.Context, in Integration, key, id, body string, actor Actor) error
	DeleteComment(ctx context.Context, in Integration, key, id string, actor Actor) error
}

// ErrNoComment: the issue has no comment with the id.
var ErrNoComment = errors.New("connect: no such comment")

// Creator is a tracker GitStack files new issues in: GitStack and GitHub.
type Creator interface {
	Create(ctx context.Context, in Integration, n NewIssue, actor Actor) (Issue, error)
}

// Editor is a tracker whose issues GitStack edits in place: their title,
// body, labels and assignees. GitStack's own; GitHub's labels and
// assignees are edited on GitHub.
type Editor interface {
	// Edit applies e to key as actor and answers the issue after it.
	Edit(ctx context.Context, in Integration, key string, e IssueEdit, actor Actor) (Issue, error)
	// Labels is every label the tracker has for the repo, for a picker.
	Labels(ctx context.Context, in Integration) ([]Label, error)
}

// LabelLister is a tracker that lists the labels it has for a repo, for
// a picker: every Editor, and GitHub's.
type LabelLister interface {
	Labels(ctx context.Context, in Integration) ([]Label, error)
}

// LabelPainter is a tracker whose labels' colors are set on GitStack
// (GitStack's own; GitHub's are set on GitHub).
type LabelPainter interface {
	// SetLabelColor gives the repo's label name the color, six hex
	// digits with no "#"; ErrNoLabel when the repo has no such label.
	SetLabelColor(ctx context.Context, in Integration, name, color string) error
}

// ErrNoLabel is a LabelPainter's answer for a label the repo does not
// have.
var ErrNoLabel = errors.New("connect: no such label")

// IssueEdit is a change to one issue, for Editor. A nil Title or Body
// leaves it as it is; the label and assignee lists add and remove names
// (label names, account handles).
type IssueEdit struct {
	Title, Body                   *string
	AddLabels, RemoveLabels       []string
	AddAssignees, RemoveAssignees []string
	// LabelColors are as NewIssue's, for the labels AddLabels makes.
	LabelColors map[string]string
}

// OpenTracker is a tracker that people without write on a repo may file
// issues in and comment on, where the repo lets them read: GitStack's own.
// A tracker that is not one takes writes only from people with write, as
// GitHub's does (they post to GitHub as the GitStack App).
type OpenTracker interface {
	OpenToReaders() bool
}

// BuiltinTracker is a tracker every repo has unless its owner turns it
// off: GitStack's own. Turning it off removes the repo's row; turning it
// on adds one answering to DefaultPrefixes.
type BuiltinTracker interface {
	DefaultPrefixes() []string
}

// PublicTracker says whether a tracker's issues are public by default on a
// public repo: GitStack's follow the repo, GitHub's follow the GitHub
// repository. A tracker that is not one shows only to people with write
// until its row's public setting says otherwise.
type PublicTracker interface {
	PublicByDefault(in Integration) bool
}

// NamedTracker is a tracker each of whose integrations has a name of its
// own, as people read it: an HTTP adapter its owner named "Linear". Label
// stays the kind's name.
type NamedTracker interface {
	SourceLabel(in Integration) string
}

// LinkDeliverer is a tracker that hears of each stack that newly names one
// of its issues: core queues a Link call for each new link and delivers it
// as it delivers closes, retrying a failure (the HTTP kind). Core never
// calls Link on a tracker that is not one.
type LinkDeliverer interface {
	DeliversLinks() bool
}

// Trackers are the issue trackers a server runs, by kind.
type Trackers map[string]Tracker

// Get is the tracker of kind, false when the server has none.
func (r Trackers) Get(kind string) (Tracker, bool) {
	t, ok := r[kind]
	return t, ok && t != nil
}

// Actor is who a write to an outside service is made for: a person
// (Handle and ULID), or GitStack itself (only a Handle, such as
// "gitstack-automerge"). The service shows the write as theirs where it
// can.
type Actor struct {
	Handle string
	ULID   string
	// ActingToken, when set, is the person's own token at the service
	// (a GitHub user-to-server token), so the service records the write
	// as theirs rather than the App's. "" writes as the App. It is never
	// stored: a write that waits in a queue is made without it.
	ActingToken string
}

// State is an issue's state.
type State string

const (
	StateOpen   State = "open"
	StateClosed State = "closed"
)

// Close reasons, for Issue.Reason and Pages.SetState. ReasonDuplicate is
// set only through a DuplicateCloser.
const (
	ReasonCompleted  = "completed"
	ReasonNotPlanned = "not_planned"
	ReasonDuplicate  = "duplicate"
)

// DuplicateCloser is a tracker that closes an issue as a duplicate of
// another, which may live in another tracker of the repo: GitStack's own.
type DuplicateCloser interface {
	// CloseAsDuplicate closes key with ReasonDuplicate as actor, keeping
	// of, the issue it repeats as core names it ("<integration id>/<key>"),
	// for Issue.DuplicateOf.
	CloseAsDuplicate(ctx context.Context, in Integration, key, of string, actor Actor) error
}

// Label is a label on an issue: its name and its color as six hex digits
// with no "#" ("d73a4a"), "" when the tracker has none.
type Label struct {
	Name  string
	Color string
}

// Issue is one issue as a tracker reports it.
type Issue struct {
	// Key is the tracker's own key, without the prefix: "12", "ENG-12".
	Key   string
	Title string
	// State is open or closed.
	State State
	// Status is the tracker's own name for where the issue stands ("In
	// Progress", "Done"), "" when it has none beyond State.
	Status string
	// Reason is ReasonCompleted, ReasonNotPlanned or ReasonDuplicate when
	// closed, "" when the tracker does not say.
	Reason string
	// DuplicateOf is, for an issue closed as a duplicate, the issue it
	// repeats as CloseAsDuplicate was given it; "" otherwise.
	DuplicateOf string
	Labels      []Label
	Assignees   []string
	Author      string
	// AuthorAvatarURL is the author's picture, "" when the tracker has
	// none.
	AuthorAvatarURL string
	// Comments counts the issue's comments; -1 when the tracker does not
	// say.
	Comments int
	// Body is the issue's text as Markdown, filled by Pages.Get; a list
	// may leave it out.
	Body string
	// CreatedAt and UpdatedAt are zero when the tracker does not say.
	CreatedAt time.Time
	UpdatedAt time.Time
	// ClosedAt is when a closed issue closed, zero when the tracker does
	// not say.
	ClosedAt time.Time
	// URL is the issue at the tracker.
	URL string
}

// IssueComment is one comment on an issue, for Pages.
type IssueComment struct {
	ID     string
	Author string
	// AuthorAvatarURL is the author's picture, "" when the tracker has
	// none.
	AuthorAvatarURL string
	Body            string
	CreatedAt       time.Time
	// Edited marks a comment changed since it was posted.
	Edited bool
	// ViaGitStack marks a comment written from GitStack.
	ViaGitStack bool
}

// IssueQuery picks the issues one page of a list shows. The zero value
// is every issue, newest update first, with the tracker's own page size.
type IssueQuery struct {
	// State is open, closed, or "" for both.
	State State
	// Title matches the issues whose title contains it, ignoring case.
	Title string
	// Label matches the issues with a label of that name, ignoring case.
	Label string
	// Author keeps the issues filed by the person the tracker names so
	// (an account handle, a GitHub login), ignoring case; "" is anyone's.
	Author string
	// Assignee keeps the issues assigned to an account handle, and
	// Unassigned the ones no one is on. Only an Editor keeps assignees on
	// GitStack, so the combined list asks no other tracker either.
	Assignee   string
	Unassigned bool
	// OnlyKeys keeps only the issues in Keys (none when Keys is empty):
	// a reference typed in the search box, or the In a stack tab.
	OnlyKeys bool
	Keys     []string
	// Cursor is IssuePage.Next of the page before, "" for the first page.
	Cursor string
	// Limit caps the page; 0 is the tracker's own size.
	Limit int
}

// IssuePage is one page of a tracker's list.
type IssuePage struct {
	Issues []Issue
	// Next is the cursor of the page after, "" on the last page.
	Next string
	// Counts is how many issues the query matches in each state,
	// ignoring its State, Cursor and Limit; nil when the tracker cannot
	// count cheaply.
	Counts *IssueCounts
}

// IssueCounts is how many issues a query matches in each state.
type IssueCounts struct {
	Open   int `json:"open"`
	Closed int `json:"closed"`
}

// Stack is a stack that names an issue, for Link.
type Stack struct {
	// Branch is the stack's branch.
	Branch string
	// ReviewID is the stack's top review when the push named the issue,
	// "" when unknown.
	ReviewID string
	// URL is the stack's page on GitStack, "" when unknown.
	URL string
}

// Done is a completed stack, for Close: every review of it landed or was
// abandoned, and at least one landed.
type Done struct {
	// Branch is the stack's branch.
	Branch string
	// Landed is the reviews that landed, in land order.
	Landed []LandedReview
	// By is who completed the stack, with no ActingToken: a close waits
	// in a queue.
	By Actor
}

// LandedReview is one review of a completed stack that landed.
type LandedReview struct {
	ReviewID  string
	CommitSHA string
}

// BackReference is the text a tracker that takes comments posts on an
// issue it closes: the branch and every landed review with its landed
// commit, in land order.
func (d Done) BackReference() string {
	parts := make([]string, 0, len(d.Landed))
	for _, r := range d.Landed {
		ref := r.ReviewID
		if len(r.CommitSHA) >= 8 {
			ref += " (" + r.CommitSHA[:8] + ")"
		}
		parts = append(parts, ref)
	}
	return fmt.Sprintf("Closed by GitStack: stack `%s` is complete (every review landed or abandoned). Landed reviews: %s.",
		d.Branch, strings.Join(parts, ", "))
}

// NewIssue is an issue to file, for Creator.
type NewIssue struct {
	Title     string
	Body      string
	Labels    []string
	Assignees []string
	// LabelColors are colors for labels the tracker makes for this issue,
	// by name (the same label in the repo's other trackers); a label it
	// has keeps its own.
	LabelColors map[string]string
}

// ErrNoIssue: the tracker has no issue with the key.
var ErrNoIssue = errors.New("connect: no such issue")
