// Package githubissues is a linked repo's GitHub issues behind
// connect.Tracker (docs/design/2026-11-24-issue-trackers.md, GitHub as one
// implementation). It wraps what exists: package githubinbound projects
// the issues and their comments from GitHub's webhooks and a poll, and its
// WriteBack writes comments and state changes to GitHub and the
// projection. Keys are issue numbers; List, Lookup and Get read the
// projection, with no call to GitHub; Link does nothing; Close comments the
// back-reference and closes as completed, skipping an issue already
// closed. The tracker's integration is the repo's GitHub tracker row,
// which linking the repo adds; it holds no secrets and uses the App
// installation the link names.
package githubissues

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Kind is the tracker's kind, the kind of its integrations rows.
const Kind = "github"

// pageSize is a page of List when the query sets no limit.
const pageSize = 25

// Projection is the part of the GitHub issue projection the tracker reads
// (githubinbound.Reader).
type Projection interface {
	ListIssues(ctx context.Context, ns, name string, q githubinbound.IssueQuery) ([]githubinbound.Issue, error)
	GetIssue(ctx context.Context, ns, name string, number int) (githubinbound.Issue, bool, error)
	ListComments(ctx context.Context, ns, name string, number int) ([]githubinbound.IssueComment, error)
	CountIssues(ctx context.Context, ns, name string, q githubinbound.IssueQuery) (githubinbound.IssueCounts, error)
}

// Writer writes to GitHub and the projection (githubinbound.WriteBack).
type Writer interface {
	Comment(ctx context.Context, rec registry.Repo, issueNumber int, body string, actor connect.Actor) error
	SetState(ctx context.Context, rec registry.Repo, issueNumber int, state, reason string, actor connect.Actor) error
	CreateIssue(ctx context.Context, rec registry.Repo, title, body string, labels []string, actor connect.Actor) (githubinbound.Issue, error)
}

// Tracker is GitHub's issues. Write is nil on a server that writes
// nothing back to GitHub (no GitHub App), which then only reads.
type Tracker struct {
	Issues Projection
	Write  Writer
}

// New is the tracker over a server's projection and write-back, either of
// which may be nil (a server with no GitHub App writes nothing back).
func New(issues Projection, wb *githubinbound.WriteBack) Tracker {
	t := Tracker{Issues: issues}
	if wb != nil {
		t.Write = wb
	}
	return t
}

var (
	_ connect.Tracker       = Tracker{}
	_ connect.Pages         = Tracker{}
	_ connect.Creator       = Tracker{}
	_ connect.PublicTracker = Tracker{}
	_ connect.LabelLister   = Tracker{}
)

// labelLister is a projection that lists a repo's labels
// (githubinbound.PostgresStore).
type labelLister interface {
	ListIssueLabels(ctx context.Context, ns, name string) ([]githubinbound.Label, error)
}

// Labels is the labels on the repo's GitHub issues with their colors, for
// a picker; none when the projection cannot list them.
func (t Tracker) Labels(ctx context.Context, in connect.Integration) ([]connect.Label, error) {
	l, ok := t.Issues.(labelLister)
	if !ok {
		return nil, nil
	}
	all, err := l.ListIssueLabels(ctx, in.Repo.Namespace, in.Repo.Name)
	if err != nil {
		return nil, err
	}
	out := make([]connect.Label, 0, len(all))
	for _, x := range all {
		out = append(out, connect.Label{Name: x.Name, Color: x.Color})
	}
	return out, nil
}

// PublicByDefault: a GitHub issue is public when the GitHub repository is,
// as GitHub last reported it. A public GitStack repo mirrored to a private
// GitHub repository shows its GitHub issues only to people with write.
func (Tracker) PublicByDefault(in connect.Integration) bool { return in.Repo.GitHubLink.Public }

func (Tracker) Kind() string  { return Kind }
func (Tracker) Label() string { return "GitHub" }

// Setup is nothing: the tracker comes with the GitHub link.
func (Tracker) Setup() []connect.Field { return nil }

// Validate is unsupported: there is nothing to connect beyond the link.
func (Tracker) Validate(context.Context, map[string]string, map[string]string) (connect.Validated, error) {
	return connect.Validated{}, connect.ErrUnsupported
}

// ValidKey: a key is an issue number, digits with no leading zero.
func (Tracker) ValidKey(_ connect.Integration, key string) bool {
	_, ok := number(key)
	return ok
}

func number(key string) (int, bool) {
	n, err := strconv.Atoi(key)
	if err != nil || n <= 0 || strconv.Itoa(n) != key {
		return 0, false
	}
	return n, true
}

// List reads one page of the projection, newest update first. The cursor
// is the offset of the page.
func (t Tracker) List(ctx context.Context, in connect.Integration, q connect.IssueQuery) (connect.IssuePage, error) {
	if t.Issues == nil {
		return connect.IssuePage{}, errNoProjection
	}
	gq := githubinbound.IssueQuery{State: string(q.State), Title: q.Title, Label: q.Label, Author: q.Author, OnlyNumbers: q.OnlyKeys}
	for _, k := range q.Keys {
		if n, ok := number(k); ok {
			gq.Numbers = append(gq.Numbers, n)
		}
	}
	offset := 0
	if q.Cursor != "" {
		n, err := strconv.Atoi(q.Cursor)
		if err != nil || n < 0 {
			return connect.IssuePage{}, errors.New("githubissues: bad cursor")
		}
		offset = n
	}
	limit := q.Limit
	if limit <= 0 {
		limit = pageSize
	}
	counts, err := t.Issues.CountIssues(ctx, in.Repo.Namespace, in.Repo.Name, gq)
	if err != nil {
		return connect.IssuePage{}, err
	}
	gq.Limit, gq.Offset = limit+1, offset
	rows, err := t.Issues.ListIssues(ctx, in.Repo.Namespace, in.Repo.Name, gq)
	if err != nil {
		return connect.IssuePage{}, err
	}
	page := connect.IssuePage{Counts: &connect.IssueCounts{Open: counts.Open, Closed: counts.Closed}}
	if len(rows) > limit {
		rows = rows[:limit]
		page.Next = strconv.Itoa(offset + limit)
	}
	for _, r := range rows {
		page.Issues = append(page.Issues, issueOf(r))
	}
	return page, nil
}

// Lookup reads the projection's issues keys name.
func (t Tracker) Lookup(ctx context.Context, in connect.Integration, keys []string) (map[string]connect.Issue, error) {
	out := map[string]connect.Issue{}
	if t.Issues == nil {
		return out, errNoProjection
	}
	gq := githubinbound.IssueQuery{OnlyNumbers: true}
	for _, k := range keys {
		if n, ok := number(k); ok {
			gq.Numbers = append(gq.Numbers, n)
		}
	}
	if len(gq.Numbers) == 0 {
		return out, nil
	}
	rows, err := t.Issues.ListIssues(ctx, in.Repo.Namespace, in.Repo.Name, gq)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		iss := issueOf(r)
		out[iss.Key] = iss
	}
	return out, nil
}

// Link does nothing: a GitHub issue shows its stacks on GitStack's page.
func (Tracker) Link(context.Context, connect.Integration, string, connect.Stack) error { return nil }

// Close comments the back-reference and closes key as completed. An issue
// the projection shows closed is left alone, and a back-reference already
// posted (a retry after the close failed) is not posted again.
func (t Tracker) Close(ctx context.Context, in connect.Integration, key string, done connect.Done) error {
	n, err := t.writable(in, key)
	if err != nil {
		return err
	}
	ns, name := in.Repo.Namespace, in.Repo.Name
	iss, found, err := t.Issues.GetIssue(ctx, ns, name, n)
	if err != nil {
		return err
	}
	if found && iss.State == string(connect.StateClosed) {
		return nil
	}
	body := done.BackReference()
	comments, err := t.Issues.ListComments(ctx, ns, name, n)
	if err != nil {
		return err
	}
	posted := false
	for _, c := range comments {
		posted = posted || (c.Origin == "gitstack" && c.Body == body)
	}
	by := connect.Actor{Handle: done.By.Handle, ULID: done.By.ULID}
	if !posted {
		if err := t.Write.Comment(ctx, in.Repo, n, body, by); err != nil {
			return refusal(err)
		}
	}
	return refusal(t.Write.SetState(ctx, in.Repo, n, string(connect.StateClosed), connect.ReasonCompleted, by))
}

// Get reads one issue and its comments from the projection.
func (t Tracker) Get(ctx context.Context, in connect.Integration, key string) (connect.Issue, []connect.IssueComment, error) {
	n, ok := number(key)
	if !ok {
		return connect.Issue{}, nil, connect.ErrNoIssue
	}
	if t.Issues == nil {
		return connect.Issue{}, nil, errNoProjection
	}
	r, found, err := t.Issues.GetIssue(ctx, in.Repo.Namespace, in.Repo.Name, n)
	if err != nil {
		return connect.Issue{}, nil, err
	}
	if !found {
		return connect.Issue{}, nil, connect.ErrNoIssue
	}
	rows, err := t.Issues.ListComments(ctx, in.Repo.Namespace, in.Repo.Name, n)
	if err != nil {
		return connect.Issue{}, nil, err
	}
	comments := make([]connect.IssueComment, 0, len(rows))
	for _, c := range rows {
		comments = append(comments, connect.IssueComment{ID: strconv.FormatInt(c.GitHubID, 10), Author: c.AuthorLogin, AuthorAvatarURL: c.AuthorAvatarURL, Body: c.Body,
			CreatedAt: parseTime(c.CreatedAt), ViaGitStack: c.Origin == "gitstack"})
	}
	return issueOf(r), comments, nil
}

// Comment posts body on key as actor.
func (t Tracker) Comment(ctx context.Context, in connect.Integration, key, body string, actor connect.Actor) error {
	n, err := t.writable(in, key)
	if err != nil {
		return err
	}
	return refusal(t.Write.Comment(ctx, in.Repo, n, body, actor))
}

// SetState closes or reopens key as actor.
func (t Tracker) SetState(ctx context.Context, in connect.Integration, key string, state connect.State, reason string, actor connect.Actor) error {
	n, err := t.writable(in, key)
	if err != nil {
		return err
	}
	return refusal(t.Write.SetState(ctx, in.Repo, n, string(state), reason, actor))
}

// Create files n on GitHub as actor (the App, or the person through their
// GitHub authorization) and answers the issue as the projection now holds
// it. GitHub issues are assigned on GitHub: GitStack handles are not
// GitHub logins.
func (t Tracker) Create(ctx context.Context, in connect.Integration, n connect.NewIssue, actor connect.Actor) (connect.Issue, error) {
	if len(n.Assignees) > 0 {
		return connect.Issue{}, &connect.Error{Message: "GitHub issues are assigned on GitHub"}
	}
	if _, err := t.writable(in, "1"); err != nil {
		return connect.Issue{}, err
	}
	made, err := t.Write.CreateIssue(ctx, in.Repo, n.Title, n.Body, n.Labels, actor)
	if err != nil {
		return connect.Issue{}, refusal(err)
	}
	return issueOf(made), nil
}

var errNoProjection = errors.New("githubissues: this server keeps no GitHub issues")

// ErrNotLinked is a write to the issues of a repo whose GitHub link was
// removed: its tracker stays as the history of its links, and is broken
// until the repo links again.
var ErrNotLinked = &connect.Error{Message: "the repo is not linked to GitHub", Broken: true}

// writable is key's number when the tracker can write to it.
func (t Tracker) writable(in connect.Integration, key string) (int, error) {
	n, ok := number(key)
	switch {
	case !ok:
		return 0, connect.ErrNoIssue
	case !in.Repo.GitHubLink.Configured():
		return 0, ErrNotLinked
	case t.Write == nil || t.Issues == nil:
		return 0, &connect.Error{Message: "this server writes nothing back to GitHub"}
	}
	return n, nil
}

// refusal marks a write GitHub cannot take for the integration as
// broken: the server's App is off, or the link lost its installation.
func refusal(err error) error {
	if errors.Is(err, githubapp.ErrDisabled) || errors.Is(err, githubapp.ErrInstallationRequired) {
		return &connect.Error{Message: err.Error(), Broken: true}
	}
	return err
}

func issueOf(r githubinbound.Issue) connect.Issue {
	iss := connect.Issue{
		Key: strconv.Itoa(r.Number), Title: r.Title, State: connect.State(r.State), Author: r.AuthorLogin, AuthorAvatarURL: r.AuthorAvatarURL, Body: r.Body,
		CreatedAt: parseTime(r.CreatedAt), UpdatedAt: parseTime(r.UpdatedAt), URL: r.HTMLURL, Comments: r.CommentsCount,
	}
	if iss.State == connect.StateClosed {
		iss.ClosedAt = parseTime(r.ClosedAt)
	}
	if iss.State == connect.StateClosed && (r.StateReason == connect.ReasonCompleted || r.StateReason == connect.ReasonNotPlanned) {
		iss.Reason = r.StateReason
	}
	for _, l := range r.Labels {
		iss.Labels = append(iss.Labels, connect.Label{Name: l.Name, Color: l.Color})
	}
	return iss
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}
