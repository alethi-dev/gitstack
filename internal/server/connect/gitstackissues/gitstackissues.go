// Package gitstackissues is GitStack's own issue tracker behind
// connect.Tracker (docs/design/2026-11-24-issue-trackers.md, GitStack
// issues): a to-do list that lives with the code, with a title, body,
// state, labels, assignees and comments, in the app database (issues,
// issue_comments, issue_labels, issue_label_assignments, issue_assignees).
// Keys are numbers, per repo, from repos.issue_counter; references read
// "I12" with the row's default prefix. Every repo has a gitstack tracker
// row unless its owner turned GitStack issues off.
//
// It renders its issues in full (Pages), files them (Creator) and edits
// them (Editor). Link does nothing: an issue's page reads its stacks from
// issue_links. Close closes as completed and records the stack that closed
// it.
package gitstackissues

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/fnv"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/issueevents"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Kind is the tracker's kind, the kind of its integrations rows.
const Kind = "gitstack"

// pageSize is a page of List when the query sets no limit.
const pageSize = 25

// timeFormat is how the tables keep times: fixed width, so they sort as
// they read.
const timeFormat = "2006-01-02T15:04:05.000000Z"

// People finds accounts: an issue keeps its author, assignees and
// commenters by ULID and shows them by handle.
type People interface {
	ByULIDs(ctx context.Context, ulids []string) (map[string]*users.User, error)
	ByHandle(ctx context.Context, handle string) (*users.User, bool)
}

// Tracker is GitStack's issues over the app database.
type Tracker struct {
	q, qw  *db.Queries
	write  *sql.DB
	people People
	// publicURL is the server's address, for an issue's URL; "" leaves
	// URLs relative.
	publicURL string
	now       func() time.Time
}

// New binds the tracker to the app database's read and write pools, the
// accounts that file and comment, and the server's public address.
func New(readDB, writeDB *sql.DB, people People, publicURL string) *Tracker {
	return &Tracker{q: db.New(readDB), qw: db.New(writeDB), write: writeDB, people: people,
		publicURL: strings.TrimRight(publicURL, "/"), now: time.Now}
}

// WithClock sets the tracker's clock, for tests.
func (t *Tracker) WithClock(now func() time.Time) *Tracker { t.now = now; return t }

var (
	_ connect.Tracker         = (*Tracker)(nil)
	_ connect.Pages           = (*Tracker)(nil)
	_ connect.Creator         = (*Tracker)(nil)
	_ connect.Editor          = (*Tracker)(nil)
	_ connect.OpenTracker     = (*Tracker)(nil)
	_ connect.PublicTracker   = (*Tracker)(nil)
	_ connect.BuiltinTracker  = (*Tracker)(nil)
	_ connect.DuplicateCloser = (*Tracker)(nil)
	_ connect.CommentEditor   = (*Tracker)(nil)
)

// DefaultPrefixes: every repo's GitStack issues read I12.
func (*Tracker) DefaultPrefixes() []string { return []string{"I"} }

func (*Tracker) Kind() string  { return Kind }
func (*Tracker) Label() string { return "GitStack" }

// Setup is nothing: every repo has the tracker.
func (*Tracker) Setup() []connect.Field { return nil }

// Validate is unsupported: there is nothing to connect.
func (*Tracker) Validate(context.Context, map[string]string, map[string]string) (connect.Validated, error) {
	return connect.Validated{}, connect.ErrUnsupported
}

// OpenToReaders: on a public repo anyone signed in files and comments.
func (*Tracker) OpenToReaders() bool { return true }

// PublicByDefault: GitStack issues follow the repo.
func (*Tracker) PublicByDefault(connect.Integration) bool { return true }

// ValidKey: a key is an issue number, digits with no leading zero.
func (*Tracker) ValidKey(_ connect.Integration, key string) bool {
	_, ok := number(key)
	return ok
}

func number(key string) (int64, bool) {
	n, err := strconv.ParseInt(key, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != key {
		return 0, false
	}
	return n, true
}

func (t *Tracker) stamp() string { return t.now().UTC().Format(timeFormat) }

// subscribe follows issue n for each of users (account ULIDs) who filed,
// commented on or were assigned it, on q, the transaction that makes the
// change. Someone who unsubscribed stays unsubscribed.
func subscribe(ctx context.Context, q *db.Queries, in connect.Integration, n int64, now string, users ...string) error {
	for _, u := range users {
		if u == "" {
			continue
		}
		if err := q.AutoSubscribeIssue(ctx, db.AutoSubscribeIssueParams{RepoID: in.Repo.ID, IntegrationID: in.ID,
			IssueKey: strconv.FormatInt(n, 10), UserID: u, Now: now}); err != nil {
			return err
		}
	}
	return nil
}

// event records one change to issue n on q, the transaction that makes it
// (issueevents).
func event(ctx context.Context, q *db.Queries, in connect.Integration, n int64, actorID, kind string, data issueevents.Data, now string) error {
	at, _ := time.Parse(time.RFC3339Nano, now)
	return issueevents.Record(ctx, q, issueevents.Issue{RepoID: in.Repo.ID, IntegrationID: in.ID, Key: strconv.FormatInt(n, 10)}, actorID, kind, data, at)
}

// ErrNoActor is a write with no account to record it as.
var ErrNoActor = errors.New("gitstackissues: a write needs a signed-in account")

// UnknownAccountError is a handle an issue names that has no account.
type UnknownAccountError struct{ Handle string }

func (e *UnknownAccountError) Error() string { return "no account @" + e.Handle }

// List reads one page of the repo's issues, newest update first. The
// cursor is the offset of the page.
func (t *Tracker) List(ctx context.Context, in connect.Integration, q connect.IssueQuery) (connect.IssuePage, error) {
	offset := 0
	if q.Cursor != "" {
		n, err := strconv.Atoi(q.Cursor)
		if err != nil || n < 0 {
			return connect.IssuePage{}, errors.New("gitstackissues: bad cursor")
		}
		offset = n
	}
	limit := q.Limit
	if limit <= 0 {
		limit = pageSize
	}
	nums := db.TextList{}
	for _, k := range q.Keys {
		if _, ok := number(k); ok {
			nums = append(nums, k)
		}
	}
	author, assignee := t.filterAccount(ctx, q.Author), t.filterAccount(ctx, q.Assignee)
	counts, err := t.q.CountGitStackIssues(ctx, db.CountGitStackIssuesParams{
		RepoID: in.Repo.ID, Title: q.Title, Label: q.Label, AuthorID: author, AssigneeID: assignee, Unassigned: q.Unassigned,
		OnlyNumbers: q.OnlyKeys, Numbers: nums,
	})
	if err != nil {
		return connect.IssuePage{}, err
	}
	rows, err := t.q.ListGitStackIssues(ctx, db.ListGitStackIssuesParams{
		RepoID: in.Repo.ID, State: string(q.State), Title: q.Title, Label: q.Label, AuthorID: author, AssigneeID: assignee,
		Unassigned: q.Unassigned, OnlyNumbers: q.OnlyKeys, Numbers: nums,
		MaxRows: int32(limit + 1), Skip: int32(offset),
	})
	if err != nil {
		return connect.IssuePage{}, err
	}
	page := connect.IssuePage{Counts: &connect.IssueCounts{Open: int(counts.Open), Closed: int(counts.Closed)}}
	if len(rows) > limit {
		rows = rows[:limit]
		page.Next = strconv.Itoa(offset + limit)
	}
	issues := make([]db.Issue, len(rows))
	comments := make([]int, len(rows))
	for i, r := range rows {
		issues[i] = db.Issue{RepoID: r.RepoID, Number: r.Number, Title: r.Title, Body: r.Body, State: r.State,
			StateReason: r.StateReason, AuthorID: r.AuthorID, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
			ClosedAt: r.ClosedAt, ClosedBy: r.ClosedBy, ClosedByBranch: r.ClosedByBranch, DuplicateOf: r.DuplicateOf}
		comments[i] = int(r.Comments)
	}
	page.Issues, err = t.issues(ctx, in, issues)
	for i := range page.Issues {
		page.Issues[i].Comments = comments[i]
		page.Issues[i].Body = ""
	}
	return page, err
}

// noAccount is a filter's account when its handle names none: no ULID is
// it, so the filter matches nothing.
const noAccount = "-"

// filterAccount is the ULID of the account a list filter names by handle,
// "" when it names none (no filter), noAccount for a handle with no
// account.
func (t *Tracker) filterAccount(ctx context.Context, handle string) string {
	handle = strings.TrimPrefix(strings.TrimSpace(handle), "@")
	if handle == "" {
		return ""
	}
	if t.people != nil {
		if u, ok := t.people.ByHandle(ctx, handle); ok && u != nil {
			return u.ULID
		}
	}
	return noAccount
}

// Lookup reads the issues keys name.
func (t *Tracker) Lookup(ctx context.Context, in connect.Integration, keys []string) (map[string]connect.Issue, error) {
	out := map[string]connect.Issue{}
	if len(keys) == 0 {
		return out, nil
	}
	p, err := t.List(ctx, in, connect.IssueQuery{OnlyKeys: true, Keys: keys, Limit: len(keys)})
	if err != nil {
		return nil, err
	}
	for _, iss := range p.Issues {
		out[iss.Key] = iss
	}
	return out, nil
}

// Link does nothing: the issue's page reads its stacks from issue_links.
func (*Tracker) Link(context.Context, connect.Integration, string, connect.Stack) error { return nil }

// Close closes key as completed, recording the stack that closed it and
// who completed the stack. An issue already closed is left alone.
func (t *Tracker) Close(ctx context.Context, in connect.Integration, key string, done connect.Done) error {
	n, ok := number(key)
	if !ok {
		return connect.ErrNoIssue
	}
	row, err := t.q.GetGitStackIssue(ctx, db.GetGitStackIssueParams{RepoID: in.Repo.ID, Number: n})
	if errors.Is(err, sql.ErrNoRows) {
		return connect.ErrNoIssue
	}
	if err != nil || row.State == string(connect.StateClosed) {
		return err
	}
	reviews := make([]string, 0, len(done.Landed))
	for _, r := range done.Landed {
		reviews = append(reviews, r.ReviewID)
	}
	return t.tx(ctx, func(q *db.Queries) error {
		now := t.stamp()
		rows, err := q.SetGitStackIssueState(ctx, db.SetGitStackIssueStateParams{
			RepoID: in.Repo.ID, Number: n, State: string(connect.StateClosed), StateReason: connect.ReasonCompleted,
			ClosedAt: now, ClosedBy: done.By.ULID, ClosedByBranch: done.Branch, Now: now,
		})
		if err != nil || rows == 0 {
			return err
		}
		return event(ctx, q, in, n, done.By.ULID, issueevents.Closed,
			issueevents.Data{Reason: connect.ReasonCompleted, Branch: done.Branch, Reviews: reviews}, now)
	})
}

// Get reads one issue and its comments, oldest first.
func (t *Tracker) Get(ctx context.Context, in connect.Integration, key string) (connect.Issue, []connect.IssueComment, error) {
	n, ok := number(key)
	if !ok {
		return connect.Issue{}, nil, connect.ErrNoIssue
	}
	row, err := t.q.GetGitStackIssue(ctx, db.GetGitStackIssueParams{RepoID: in.Repo.ID, Number: n})
	if errors.Is(err, sql.ErrNoRows) {
		return connect.Issue{}, nil, connect.ErrNoIssue
	}
	if err != nil {
		return connect.Issue{}, nil, err
	}
	rows, err := t.q.ListGitStackIssueComments(ctx, db.ListGitStackIssueCommentsParams{RepoID: in.Repo.ID, Number: n})
	if err != nil {
		return connect.Issue{}, nil, err
	}
	ids := []string{row.AuthorID}
	for _, c := range rows {
		ids = append(ids, c.AuthorID)
	}
	people := t.accounts(ctx, ids)
	issues, err := t.issues(ctx, in, []db.Issue{row})
	if err != nil {
		return connect.Issue{}, nil, err
	}
	iss := issues[0]
	iss.Comments = len(rows)
	comments := make([]connect.IssueComment, 0, len(rows))
	for _, c := range rows {
		comments = append(comments, connect.IssueComment{ID: c.ID, Author: people[c.AuthorID].Handle, AuthorAvatarURL: people[c.AuthorID].AvatarURL,
			Body: c.Body, CreatedAt: parseTime(c.CreatedAt), Edited: c.UpdatedAt != c.CreatedAt})
	}
	return iss, comments, nil
}

// Comment adds body to key as actor.
func (t *Tracker) Comment(ctx context.Context, in connect.Integration, key, body string, actor connect.Actor) error {
	n, err := t.exists(ctx, in, key)
	if err != nil {
		return err
	}
	if actor.ULID == "" {
		return ErrNoActor
	}
	id, err := ulid.New()
	if err != nil {
		return err
	}
	return t.tx(ctx, func(q *db.Queries) error {
		now := t.stamp()
		if err := q.InsertGitStackIssueComment(ctx, db.InsertGitStackIssueCommentParams{
			ID: id, RepoID: in.Repo.ID, Number: n, AuthorID: actor.ULID, Body: body, Now: now,
		}); err != nil {
			return err
		}
		if err := event(ctx, q, in, n, actor.ULID, issueevents.Commented, issueevents.Data{Comment: id}, now); err != nil {
			return err
		}
		if err := subscribe(ctx, q, in, n, now, actor.ULID); err != nil {
			return err
		}
		return q.TouchGitStackIssue(ctx, db.TouchGitStackIssueParams{RepoID: in.Repo.ID, Number: n, Now: now})
	})
}

// EditComment changes the text of comment id on key
// (connect.CommentEditor).
func (t *Tracker) EditComment(ctx context.Context, in connect.Integration, key, id, body string, _ connect.Actor) error {
	n, err := t.exists(ctx, in, key)
	if err != nil {
		return err
	}
	rows, err := t.qw.UpdateGitStackIssueComment(ctx, db.UpdateGitStackIssueCommentParams{ID: id, RepoID: in.Repo.ID, Number: n, Body: body, Now: t.stamp()})
	if err == nil && rows == 0 {
		err = connect.ErrNoComment
	}
	return err
}

// DeleteComment hides comment id on key (connect.CommentEditor).
func (t *Tracker) DeleteComment(ctx context.Context, in connect.Integration, key, id string, _ connect.Actor) error {
	n, err := t.exists(ctx, in, key)
	if err != nil {
		return err
	}
	rows, err := t.qw.DeleteGitStackIssueComment(ctx, db.DeleteGitStackIssueCommentParams{ID: id, RepoID: in.Repo.ID, Number: n, Now: t.stamp()})
	if err == nil && rows == 0 {
		err = connect.ErrNoComment
	}
	return err
}

// SetState closes (completed or not planned) or reopens key as actor.
func (t *Tracker) SetState(ctx context.Context, in connect.Integration, key string, state connect.State, reason string, actor connect.Actor) error {
	n, err := t.exists(ctx, in, key)
	if err != nil {
		return err
	}
	now := t.stamp()
	p := db.SetGitStackIssueStateParams{RepoID: in.Repo.ID, Number: n, State: string(state), Now: now}
	kind, data := issueevents.Reopened, issueevents.Data{}
	switch state {
	case connect.StateOpen:
	case connect.StateClosed:
		if reason == "" {
			reason = connect.ReasonCompleted
		}
		if reason != connect.ReasonCompleted && reason != connect.ReasonNotPlanned {
			return fmt.Errorf("gitstackissues: close reason %q (a duplicate closes with CloseAsDuplicate)", reason)
		}
		p.StateReason, p.ClosedAt, p.ClosedBy = reason, now, actor.ULID
		kind, data = issueevents.Closed, issueevents.Data{Reason: reason}
	default:
		return fmt.Errorf("gitstackissues: state %q", state)
	}
	return t.setState(ctx, in, n, p, actor.ULID, kind, data)
}

// setState writes p and its event, unless the issue is in p's state
// already with the same reason: a second close or reopen changes nothing
// and records nothing.
func (t *Tracker) setState(ctx context.Context, in connect.Integration, n int64, p db.SetGitStackIssueStateParams, actorID, kind string, data issueevents.Data) error {
	return t.tx(ctx, func(q *db.Queries) error {
		row, err := q.GetGitStackIssue(ctx, db.GetGitStackIssueParams{RepoID: in.Repo.ID, Number: n})
		if errors.Is(err, sql.ErrNoRows) {
			return connect.ErrNoIssue
		}
		if err != nil {
			return err
		}
		if row.State == p.State && row.StateReason == p.StateReason && row.DuplicateOf == p.DuplicateOf {
			return nil
		}
		if _, err := q.SetGitStackIssueState(ctx, p); err != nil {
			return err
		}
		return event(ctx, q, in, n, actorID, kind, data, p.Now)
	})
}

// CloseAsDuplicate closes key as a duplicate of of (connect.DuplicateCloser).
func (t *Tracker) CloseAsDuplicate(ctx context.Context, in connect.Integration, key, of string, actor connect.Actor) error {
	n, err := t.exists(ctx, in, key)
	if err != nil {
		return err
	}
	if strings.TrimSpace(of) == "" {
		return errors.New("gitstackissues: a duplicate names the issue it repeats")
	}
	now := t.stamp()
	return t.setState(ctx, in, n, db.SetGitStackIssueStateParams{
		RepoID: in.Repo.ID, Number: n, State: string(connect.StateClosed), StateReason: connect.ReasonDuplicate,
		ClosedAt: now, ClosedBy: actor.ULID, DuplicateOf: of, Now: now,
	}, actor.ULID, issueevents.Closed, issueevents.Data{Reason: connect.ReasonDuplicate, DuplicateOf: of})
}

// Create files n as actor under the repo's next number.
func (t *Tracker) Create(ctx context.Context, in connect.Integration, n connect.NewIssue, actor connect.Actor) (connect.Issue, error) {
	if actor.ULID == "" {
		return connect.Issue{}, ErrNoActor
	}
	assignees, err := t.ulidsOf(ctx, n.Assignees)
	if err != nil {
		return connect.Issue{}, err
	}
	var row db.Issue
	err = t.tx(ctx, func(q *db.Queries) error {
		var err error
		now := t.stamp()
		row, err = q.InsertGitStackIssue(ctx, db.InsertGitStackIssueParams{
			RepoID: in.Repo.ID, Title: n.Title, Body: n.Body, AuthorID: actor.ULID, Now: now,
		})
		if err != nil {
			return err
		}
		if err := subscribe(ctx, q, in, row.Number, now, actor.ULID); err != nil {
			return err
		}
		return t.tag(ctx, q, in, row.Number, actor.ULID, cleanNames(n.Labels), nil, assignees, nil, n.LabelColors, now)
	})
	if err != nil {
		return connect.Issue{}, err
	}
	issues, err := t.issues(ctx, in, []db.Issue{row})
	if err != nil {
		return connect.Issue{}, err
	}
	return issues[0], nil
}

// Edit changes key's title, body, labels and assignees as e says.
func (t *Tracker) Edit(ctx context.Context, in connect.Integration, key string, e connect.IssueEdit, actor connect.Actor) (connect.Issue, error) {
	n, ok := number(key)
	if !ok {
		return connect.Issue{}, connect.ErrNoIssue
	}
	add, err := t.ulidsOf(ctx, e.AddAssignees)
	if err != nil {
		return connect.Issue{}, err
	}
	remove, err := t.ulidsOf(ctx, e.RemoveAssignees)
	if err != nil {
		return connect.Issue{}, err
	}
	var row db.Issue
	err = t.tx(ctx, func(q *db.Queries) error {
		var err error
		row, err = q.GetGitStackIssue(ctx, db.GetGitStackIssueParams{RepoID: in.Repo.ID, Number: n})
		if errors.Is(err, sql.ErrNoRows) {
			return connect.ErrNoIssue
		}
		if err != nil {
			return err
		}
		now := t.stamp()
		if e.Title != nil || e.Body != nil {
			was := row.Title
			if e.Title != nil {
				row.Title = *e.Title
			}
			if e.Body != nil {
				row.Body = *e.Body
			}
			if _, err := q.UpdateGitStackIssueText(ctx, db.UpdateGitStackIssueTextParams{
				RepoID: in.Repo.ID, Number: n, Title: row.Title, Body: row.Body, Now: now,
			}); err != nil {
				return err
			}
			if row.Title != was {
				if err := event(ctx, q, in, n, actor.ULID, issueevents.Retitled, issueevents.Data{From: was, To: row.Title}, now); err != nil {
					return err
				}
			}
		}
		if err := t.tag(ctx, q, in, n, actor.ULID, cleanNames(e.AddLabels), cleanNames(e.RemoveLabels), add, remove, e.LabelColors, now); err != nil {
			return err
		}
		row.UpdatedAt = now
		return q.TouchGitStackIssue(ctx, db.TouchGitStackIssueParams{RepoID: in.Repo.ID, Number: n, Now: now})
	})
	if err != nil {
		return connect.Issue{}, err
	}
	issues, err := t.issues(ctx, in, []db.Issue{row})
	if err != nil {
		return connect.Issue{}, err
	}
	return issues[0], nil
}

// Labels is the repo's labels, by name.
func (t *Tracker) Labels(ctx context.Context, in connect.Integration) ([]connect.Label, error) {
	rows, err := t.q.ListRepoIssueLabels(ctx, in.Repo.ID)
	if err != nil {
		return nil, err
	}
	out := make([]connect.Label, len(rows))
	for i, r := range rows {
		out[i] = connect.Label{Name: r.Name, Color: r.Color}
	}
	return out, nil
}

// SetLabelColor gives the repo's label name the color (connect.LabelPainter).
func (t *Tracker) SetLabelColor(ctx context.Context, in connect.Integration, name, color string) error {
	color = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(color), "#"))
	if !validColor(color) {
		return fmt.Errorf("gitstackissues: color %q is not six hex digits", color)
	}
	n, err := t.qw.SetIssueLabelColor(ctx, db.SetIssueLabelColorParams{RepoID: in.Repo.ID, Name: name, Color: color})
	if err != nil {
		return err
	}
	if n == 0 {
		return connect.ErrNoLabel
	}
	return nil
}

// validColor reports whether c is six hex digits.
func validColor(c string) bool {
	if len(c) != 6 {
		return false
	}
	_, err := strconv.ParseUint(c, 16, 32)
	return err == nil
}

// exists is key's number when the repo has that issue.
func (t *Tracker) exists(ctx context.Context, in connect.Integration, key string) (int64, error) {
	n, ok := number(key)
	if !ok {
		return 0, connect.ErrNoIssue
	}
	_, err := t.q.GetGitStackIssue(ctx, db.GetGitStackIssueParams{RepoID: in.Repo.ID, Number: n})
	if errors.Is(err, sql.ErrNoRows) {
		return 0, connect.ErrNoIssue
	}
	return n, err
}

func (t *Tracker) tx(ctx context.Context, fn func(q *db.Queries) error) error {
	tx, err := t.write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(t.qw.WithTx(tx)); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// issues is rows as the tracker reports them, with their labels,
// assignees and author handles.
func (t *Tracker) issues(ctx context.Context, in connect.Integration, rows []db.Issue) ([]connect.Issue, error) {
	out := make([]connect.Issue, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	nums := db.TextList{}
	ids := []string{}
	for _, r := range rows {
		nums = append(nums, strconv.FormatInt(r.Number, 10))
		ids = append(ids, r.AuthorID)
	}
	labels, err := t.q.ListIssueLabelsFor(ctx, db.ListIssueLabelsForParams{RepoID: in.Repo.ID, Numbers: nums})
	if err != nil {
		return nil, err
	}
	assignees, err := t.q.ListIssueAssigneesFor(ctx, db.ListIssueAssigneesForParams{RepoID: in.Repo.ID, Numbers: nums})
	if err != nil {
		return nil, err
	}
	for _, a := range assignees {
		ids = append(ids, a.UserID)
	}
	people := t.accounts(ctx, ids)
	byNum := map[int64]int{}
	for i, r := range rows {
		byNum[r.Number] = i
		key := strconv.FormatInt(r.Number, 10)
		iss := connect.Issue{
			Key: key, Title: r.Title, State: connect.State(r.State), Author: people[r.AuthorID].Handle, AuthorAvatarURL: people[r.AuthorID].AvatarURL, Body: r.Body,
			CreatedAt: parseTime(r.CreatedAt), UpdatedAt: parseTime(r.UpdatedAt), URL: t.url(in, key), Comments: -1,
			Labels: []connect.Label{}, Assignees: []string{},
		}
		if iss.State == connect.StateClosed {
			iss.Reason, iss.ClosedAt = r.StateReason, parseTime(r.ClosedAt)
			if iss.Reason == connect.ReasonDuplicate {
				iss.DuplicateOf = r.DuplicateOf
			}
		}
		out[i] = iss
	}
	for _, l := range labels {
		i := byNum[l.Number]
		out[i].Labels = append(out[i].Labels, connect.Label{Name: l.Name, Color: l.Color})
	}
	for _, a := range assignees {
		if h := people[a.UserID].Handle; h != "" {
			i := byNum[a.Number]
			out[i].Assignees = append(out[i].Assignees, h)
		}
	}
	for i := range out {
		slices.Sort(out[i].Assignees)
	}
	return out, nil
}

// url is key's page on GitStack: the issues page under the tracker's
// canonical prefix.
func (t *Tracker) url(in connect.Integration, key string) string {
	prefix := "I"
	if f := strings.Fields(in.Settings["prefixes"]); len(f) > 0 {
		prefix = f[0]
	}
	return t.publicURL + "/" + in.Repo.Namespace + "/" + in.Repo.Name + "/issues/" + url.PathEscape(prefix+key)
}

// person is an account as an issue shows it: its handle and its picture.
type person struct {
	Handle, AvatarURL string
}

// accounts is each account by ULID; an account that is gone has none.
func (t *Tracker) accounts(ctx context.Context, ids []string) map[string]person {
	out := map[string]person{}
	if t.people == nil || len(ids) == 0 {
		return out
	}
	slices.Sort(ids)
	us, err := t.people.ByULIDs(ctx, slices.Compact(ids))
	if err != nil {
		return out
	}
	for id, u := range us {
		if u != nil {
			out[id] = person{Handle: u.Handle, AvatarURL: u.GitHubAvatarURL}
		}
	}
	return out
}

// ulidsOf is the account of each handle, or an *UnknownAccountError.
func (t *Tracker) ulidsOf(ctx context.Context, handles []string) ([]string, error) {
	var out []string
	for _, h := range cleanNames(handles) {
		h = strings.TrimPrefix(h, "@")
		var u *users.User
		if t.people != nil {
			u, _ = t.people.ByHandle(ctx, h)
		}
		if u == nil {
			return nil, &UnknownAccountError{Handle: h}
		}
		out = append(out, u.ULID)
	}
	return out, nil
}

// cleanNames drops blank and repeated names.
func cleanNames(names []string) []string {
	var out []string
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// addLabel puts name on an issue, making the label the first time the
// repo uses it: in its color from colors (by name, case aside) when that
// holds a valid one, else LabelColor's.
func addLabel(ctx context.Context, q *db.Queries, repoID string, n int64, name string, colors map[string]string) (bool, error) {
	color := LabelColor(name)
	for k, c := range colors {
		c = strings.ToLower(strings.TrimPrefix(c, "#"))
		if strings.EqualFold(k, name) && validColor(c) {
			color = c
		}
	}
	if err := q.EnsureIssueLabel(ctx, db.EnsureIssueLabelParams{RepoID: repoID, Name: name, Color: color}); err != nil {
		return false, err
	}
	rows, err := q.AddIssueLabel(ctx, db.AddIssueLabelParams{RepoID: repoID, Number: n, Name: name})
	return rows > 0, err
}

// tag puts labels on issue n and takes them off, and assigns and
// unassigns accounts (ULIDs), recording what actually changed: one
// Labeled and one Assigned event at most, so a picker's one save reads as
// one line.
func (t *Tracker) tag(ctx context.Context, q *db.Queries, in connect.Integration, n int64, actorID string,
	addLabels, removeLabels, addPeople, removePeople []string, colors map[string]string, now string,
) error {
	var labels, people issueevents.Data
	for _, name := range addLabels {
		added, err := addLabel(ctx, q, in.Repo.ID, n, name, colors)
		if err != nil {
			return err
		}
		if added {
			labels.Added = append(labels.Added, name)
		}
	}
	for _, name := range removeLabels {
		rows, err := q.RemoveIssueLabel(ctx, db.RemoveIssueLabelParams{RepoID: in.Repo.ID, Number: n, Name: name})
		if err != nil {
			return err
		}
		if rows > 0 {
			labels.Removed = append(labels.Removed, name)
		}
	}
	for _, u := range addPeople {
		rows, err := q.AddIssueAssignee(ctx, db.AddIssueAssigneeParams{RepoID: in.Repo.ID, Number: n, UserID: u})
		if err != nil {
			return err
		}
		if rows > 0 {
			people.Added = append(people.Added, u)
		}
	}
	for _, u := range removePeople {
		rows, err := q.RemoveIssueAssignee(ctx, db.RemoveIssueAssigneeParams{RepoID: in.Repo.ID, Number: n, UserID: u})
		if err != nil {
			return err
		}
		if rows > 0 {
			people.Removed = append(people.Removed, u)
		}
	}
	if len(labels.Added)+len(labels.Removed) > 0 {
		if err := event(ctx, q, in, n, actorID, issueevents.Labeled, labels, now); err != nil {
			return err
		}
	}
	if len(people.Added)+len(people.Removed) > 0 {
		if err := event(ctx, q, in, n, actorID, issueevents.Assigned, people, now); err != nil {
			return err
		}
	}
	return subscribe(ctx, q, in, n, now, people.Added...)
}

// labelColors are the colors a new label takes, by its name.
var labelColors = []string{"d73a4a", "a2eeef", "7057ff", "008672", "e4e669", "d876e3", "0075ca", "cfd3d7", "fbca04", "0e8a16"}

// LabelColor is the color a label named name takes when it is made: one of
// a fixed set, picked by the name, so "bug" is always the same red.
func LabelColor(name string) string {
	if strings.EqualFold(name, "bug") {
		return labelColors[0]
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(name)))
	return labelColors[1+int(h.Sum32()%uint32(len(labelColors)-1))]
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}
