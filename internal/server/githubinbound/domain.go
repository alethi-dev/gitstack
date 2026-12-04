// Package githubinbound owns the local projection of GitHub issues, comments,
// and CI checks for linked repos, plus the write-back path back to GitHub.
package githubinbound

import (
	"context"
	"strings"
)

type Issue struct {
	Namespace       string
	Name            string
	Number          int
	GitHubID        int64
	Title           string
	Body            string
	State           string
	StateReason     string // "completed" | "not_planned" | "reopened" | ""
	AuthorLogin     string
	AuthorAvatarURL string
	Labels          []Label
	CommentsCount   int
	HTMLURL         string
	CreatedAt       string
	UpdatedAt       string
	ClosedAt        string
	Deleted         bool
}

// IssueQuery picks the issues a list shows. The zero value matches every
// issue, with no limit.
type IssueQuery struct {
	// State is "open", "closed", or "" for both.
	State string
	// Title matches the issues whose title contains it, ignoring case.
	Title string
	// Label matches the issues with a label of that name, ignoring case.
	Label string
	// Author matches the issues their author's login names, ignoring case.
	Author string
	// Number, when above 0, matches that issue alone.
	Number int
	// OnlyNumbers keeps only the issues in Numbers (none when it is empty).
	OnlyNumbers bool
	Numbers     []int
	// Limit caps how many issues a list reads (0 is no cap), after
	// skipping Offset of them.
	Limit, Offset int
}

// IssueCounts is how many issues a query matches in each state.
type IssueCounts struct {
	Open, Closed int
}

// Label is a label on an issue: its name and the color GitHub gives it, six
// hex digits with no "#" ("d73a4a"). Color is "" for a label stored before
// colors were kept, until GitHub next sends the issue.
type Label struct {
	Name  string `json:"name"`
	Color string `json:"color,omitempty"`
}

type IssueComment struct {
	Namespace       string
	Name            string
	GitHubID        int64
	IssueNumber     int
	Body            string
	AuthorLogin     string
	AuthorAvatarURL string
	HTMLURL         string
	Origin          string
	AuthorULID      string
	CreatedAt       string
	UpdatedAt       string
	Deleted         bool
}

type Check struct {
	Namespace   string
	Name        string
	CommitSHA   string
	CheckName   string
	GitHubID    int64
	Kind        string
	Status      string
	Conclusion  string
	DetailsURL  string
	StartedAt   string
	CompletedAt string
	UpdatedAt   string
	// FromFork: a check run that ran a fork's code. For GitHub Actions its
	// workflow run's head repository is not the repo
	// (githubapp.ActionsProvenance); for another app its check suite is on
	// no branch of the repo (githubapp.CheckSuiteRef.FromFork). Kept for
	// display; it never answers for a required check. Never set on a
	// commit status.
	FromFork bool
	// ActionsSuiteID is a GitHub Actions check run's check suite, which a
	// webhook delivery names but can't place: the receiver looks up its
	// workflow run to set FromFork (Receiver.WithActionsProvenance). Not
	// stored.
	ActionsSuiteID int64
}

// PullRequest is a mirrored GitHub pull request.
type PullRequest struct {
	Namespace           string
	Name                string
	Number              int
	GitHubID            int64
	Title               string
	Body                string
	State               string // "open" | "closed"
	Merged              bool
	Draft               bool
	AuthorLogin         string
	AuthorID            int64 // the author's GitHub user id, which a rename keeps; 0 when none was recorded
	AuthorAvatarURL     string
	Labels              []string
	HeadRef             string
	HeadSHA             string
	HeadRepoFullName    string
	BaseRef             string
	BaseSHA             string
	CommentsCount       int
	ReviewCommentsCount int
	HTMLURL             string
	ReviewID            string // synthetic review pointer; "" until materialized, "" again after eject
	CreatedAt           string
	UpdatedAt           string
	ClosedAt            string
	MergedAt            string
	Deleted             bool
	// RequestedReviewers are the users GitHub lists as asked to review the
	// PR and not yet reviewed (GitHub drops a reviewer from the list once
	// they submit a review). Team requests are not carried: see
	// requestedReviewers.
	RequestedReviewers []PRReviewer
}

// FromFork reports whether the pull request's head lives outside the
// GitHub repo owner/repo it was opened against, compared without case as
// GitHub does. An empty head repo counts as a fork: GitHub sends none once
// the fork is deleted. Ejecting a fork's pull request is refused, since
// the native branch it becomes would carry the fork's code to GitHub as a
// branch of the base repo.
func (p PullRequest) FromFork(owner, repo string) bool {
	return !strings.EqualFold(p.HeadRepoFullName, owner+"/"+repo)
}

// PRReviewer is a GitHub user asked to review a pull request. ID is
// GitHub's stable user id and the key a GitStack account is matched on;
// Login is the login GitHub sent with the request, kept for display and
// as a fallback match only when no ID came with it (a login can be renamed
// and later reused by someone else).
type PRReviewer struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

// PRReview is a mirrored formal PR review (approve / changes-requested / etc.).
type PRReview struct {
	Namespace   string
	Name        string
	GitHubID    int64
	PRNumber    int
	State       string // "approved" | "changes_requested" | "commented" | "dismissed"
	Body        string
	AuthorLogin string
	// AuthorID is the author's GitHub user id, 0 when the source did not
	// carry one (rows stored before it was recorded).
	AuthorID        int64
	AuthorAvatarURL string
	CommitSHA       string
	HTMLURL         string
	SubmittedAt     string
	UpdatedAt       string
	Deleted         bool
}

// PRQueueActivity is what the dashboard queue needs about one open pull
// request with an imported review, from one viewer's seat: their own
// reviews of it and when the PR's author was last active on it.
type PRQueueActivity struct {
	Number   int
	ReviewID string
	// ViewerReviews are the viewer's reviews of the PR, oldest first.
	ViewerReviews []PRQueueReview
	// AuthorActiveAt is when the PR's author last commented on the PR (a
	// conversation or inline comment) or reviewed it, RFC 3339; "" when
	// they never have.
	AuthorActiveAt string
}

// PRQueueReview is one of the viewer's reviews in a PRQueueActivity.
type PRQueueReview struct {
	// State is GitHub's review state, in whichever case the source sent it
	// (webhooks say "approved", the REST API "APPROVED").
	State       string
	SubmittedAt string
	// CommitSHA is the PR head the review was submitted against.
	CommitSHA string
}

// PRReviewComment is a mirrored inline review comment on a PR diff.
type PRReviewComment struct {
	Namespace       string
	Name            string
	GitHubID        int64
	PRNumber        int
	ReviewGitHubID  int64
	InReplyToID     int64
	Body            string
	AuthorLogin     string
	AuthorAvatarURL string
	Path            string
	Line            int
	Side            string
	CommitSHA       string
	DiffHunk        string
	HTMLURL         string
	Origin          string // "github" | "gitstack"
	AuthorULID      string
	CreatedAt       string
	UpdatedAt       string
	Deleted         bool
}

// Reader is the read surface used by SSR pages.
type Reader interface {
	// ListIssues reads the issues q matches, newest update first.
	ListIssues(ctx context.Context, ns, name string, q IssueQuery) ([]Issue, error)
	GetIssue(ctx context.Context, ns, name string, number int) (Issue, bool, error)
	ListComments(ctx context.Context, ns, name string, number int) ([]IssueComment, error)
	// CountIssues counts the issues q matches in each state; it ignores
	// q's State, Limit and Offset.
	CountIssues(ctx context.Context, ns, name string, q IssueQuery) (IssueCounts, error)
	ListPullRequests(ctx context.Context, ns, name, state string) ([]PullRequest, error)
	GetPullRequest(ctx context.Context, ns, name string, number int) (PullRequest, bool, error)
	GetPullRequestByReviewID(ctx context.Context, ns, name, reviewID string) (PullRequest, bool, error)
	ListPRReviews(ctx context.Context, ns, name string, number int) ([]PRReview, error)
	ListPRReviewComments(ctx context.Context, ns, name string, number int) ([]PRReviewComment, error)
	// PRQueueActivity reads every open, imported pull request in one repo
	// with one query, matching the viewer's reviews on their GitHub user
	// id (viewerID), or on viewerLogin for a review stored without an id.
	PRQueueActivity(ctx context.Context, ns, name string, viewerID int64, viewerLogin string) ([]PRQueueActivity, error)
}

// Store is the full read/write projection surface.
type Store interface {
	Reader
	UpsertIssue(ctx context.Context, in Issue) error
	UpsertComment(ctx context.Context, in IssueComment) error
	UpsertCheck(ctx context.Context, in Check) error
	// GetCheck reads one check row by its full key, reporting found=false (nil
	// error) when absent. The reconcile backstop uses it to read prior local
	// state before upserting.
	GetCheck(ctx context.Context, ns, name, commitSHA, checkName string) (Check, bool, error)
	PruneChecksNotIn(ctx context.Context, ns, name, commitSHA string, keepNames []string) error
	MaxIssueUpdatedAt(ctx context.Context, ns, name string) (string, error)
	UpsertPullRequest(ctx context.Context, in PullRequest) error
	SetPullRequestReviewID(ctx context.Context, ns, name string, number int, reviewID string) error
	// SetPullRequestRequestedReviewers replaces PR number's requested
	// reviewers from an event that is no older than the stored row
	// (updatedAt is the PR's updated_at as that event saw it). It reports
	// whether the list changed; an older event or an identical list
	// changes nothing.
	SetPullRequestRequestedReviewers(ctx context.Context, ns, name string, number int, reviewers []PRReviewer, updatedAt string) (bool, error)
	UpsertPRReview(ctx context.Context, in PRReview) error
	UpsertPRReviewComment(ctx context.Context, in PRReviewComment) error
	MaxPullRequestUpdatedAt(ctx context.Context, ns, name string) (string, error)
}
