package githubinbound

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

type PostgresStore struct {
	q  *db.Queries // reads (read pool)
	qw *db.Queries // writes (write pool)
}

// NewPostgresStore binds one handle for both reads and writes.
func NewPostgresStore(sqlDB *sql.DB) *PostgresStore {
	return NewPostgresStoreRW(sqlDB, sqlDB)
}

// NewPostgresStoreRW splits reads onto readDB and writes onto writeDB.
func NewPostgresStoreRW(readDB, writeDB *sql.DB) *PostgresStore {
	return &PostgresStore{q: db.New(readDB), qw: db.New(writeDB)}
}

func marshalLabels(labels []string) string {
	if len(labels) == 0 {
		return "[]"
	}
	b, err := json.Marshal(labels)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func unmarshalLabels(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	_ = json.Unmarshal([]byte(s), &out)
	return out
}

// marshalIssueLabels stores an issue's labels as a JSON array of
// {"name","color"} objects.
func marshalIssueLabels(labels []Label) string {
	if len(labels) == 0 {
		return "[]"
	}
	b, err := json.Marshal(labels)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// unmarshalIssueLabels reads an issue's stored labels. Rows written before
// colors were kept hold a plain array of names; those read back with no
// color.
func unmarshalIssueLabels(s string) []Label {
	if s == "" {
		return nil
	}
	var out []Label
	if err := json.Unmarshal([]byte(s), &out); err == nil {
		return out
	}
	names := unmarshalLabels(s)
	if len(names) == 0 {
		return nil
	}
	out = make([]Label, 0, len(names))
	for _, n := range names {
		out = append(out, Label{Name: n})
	}
	return out
}

func boolToInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func (s *PostgresStore) UpsertIssue(ctx context.Context, in Issue) error {
	return s.qw.UpsertGitHubIssue(ctx, db.UpsertGitHubIssueParams{
		Namespace: in.Namespace, Name: in.Name, Number: int64(in.Number),
		GitHubID: in.GitHubID, Title: in.Title, Body: in.Body, State: in.State,
		StateReason: in.StateReason,
		AuthorLogin: in.AuthorLogin, AuthorAvatarURL: in.AuthorAvatarURL,
		Labels: marshalIssueLabels(in.Labels), CommentsCount: int64(in.CommentsCount),
		HTMLURL: in.HTMLURL, CreatedAt: in.CreatedAt, UpdatedAt: in.UpdatedAt,
		ClosedAt: in.ClosedAt, Deleted: boolToInt(in.Deleted),
	})
}

func issueFromRow(r db.GhIssue) Issue {
	return Issue{
		Namespace: r.Namespace, Name: r.Name, Number: int(r.Number), GitHubID: r.GitHubID,
		Title: r.Title, Body: r.Body, State: r.State, StateReason: r.StateReason, AuthorLogin: r.AuthorLogin,
		AuthorAvatarURL: r.AuthorAvatarURL, Labels: unmarshalIssueLabels(r.Labels),
		CommentsCount: int(r.CommentsCount), HTMLURL: r.HTMLURL, CreatedAt: r.CreatedAt,
		UpdatedAt: r.UpdatedAt, ClosedAt: r.ClosedAt, Deleted: r.Deleted != 0,
	}
}

func mapIssues(rows []db.GhIssue) []Issue {
	out := make([]Issue, 0, len(rows))
	for _, r := range rows {
		out = append(out, issueFromRow(r))
	}
	return out
}

func (s *PostgresStore) ListIssues(ctx context.Context, ns, name string, q IssueQuery) ([]Issue, error) {
	p := db.ListGitHubIssuesParams{
		Namespace: ns, Name: name, State: q.State, Title: q.Title, Number: int64(q.Number), Label: q.Label, Author: q.Author,
		OnlyNumbers: q.OnlyNumbers, Numbers: issueNumberList(q.Numbers), RowOffset: int64(max(q.Offset, 0)),
	}
	if q.Limit > 0 {
		p.RowLimit = sql.NullInt64{Int64: int64(q.Limit), Valid: true}
	}
	rows, err := s.q.ListGitHubIssues(ctx, p)
	if err != nil {
		return nil, err
	}
	return mapIssues(rows), nil
}

func (s *PostgresStore) CountIssues(ctx context.Context, ns, name string, q IssueQuery) (IssueCounts, error) {
	rows, err := s.q.CountGitHubIssuesByState(ctx, db.CountGitHubIssuesByStateParams{
		Namespace: ns, Name: name, Title: q.Title, Number: int64(q.Number), Label: q.Label, Author: q.Author,
		OnlyNumbers: q.OnlyNumbers, Numbers: issueNumberList(q.Numbers),
	})
	if err != nil {
		return IssueCounts{}, err
	}
	var c IssueCounts
	for _, r := range rows {
		switch r.State {
		case "open":
			c.Open = int(r.N)
		case "closed":
			c.Closed = int(r.N)
		}
	}
	return c, nil
}

// issueNumberList is numbers as the queries take a list.
func issueNumberList(numbers []int) db.TextList {
	out := make(db.TextList, 0, len(numbers))
	for _, n := range numbers {
		out = append(out, strconv.Itoa(n))
	}
	return out
}

func (s *PostgresStore) GetIssue(ctx context.Context, ns, name string, number int) (Issue, bool, error) {
	row, err := s.q.GetGitHubIssue(ctx, db.GetGitHubIssueParams{Namespace: ns, Name: name, Number: int64(number)})
	if errors.Is(err, sql.ErrNoRows) {
		return Issue{}, false, nil
	}
	if err != nil {
		return Issue{}, false, err
	}
	return issueFromRow(row), true, nil
}

// ListIssueLabels is the labels on the repo's issues, one per name, each
// with its color.
func (s *PostgresStore) ListIssueLabels(ctx context.Context, ns, name string) ([]Label, error) {
	rows, err := s.q.ListGitHubIssueLabels(ctx, db.ListGitHubIssueLabelsParams{Namespace: ns, Name: name})
	if err != nil {
		return nil, err
	}
	out := make([]Label, 0, len(rows))
	for _, r := range rows {
		out = append(out, Label{Name: r.LabelName, Color: r.LabelColor})
	}
	return out, nil
}

// IssueLabelsMissingColor reports whether an issue of the repo still holds
// a label stored before label colors were kept (LabelColorFiller).
func (s *PostgresStore) IssueLabelsMissingColor(ctx context.Context, ns, name string) (bool, error) {
	return s.q.GitHubIssueLabelsMissingColor(ctx, db.GitHubIssueLabelsMissingColorParams{Namespace: ns, Name: name})
}

func (s *PostgresStore) MaxIssueUpdatedAt(ctx context.Context, ns, name string) (string, error) {
	v, err := s.q.MaxGitHubIssueUpdatedAt(ctx, db.MaxGitHubIssueUpdatedAtParams{Namespace: ns, Name: name})
	if err != nil {
		return "", err
	}
	if v == nil {
		return "", nil
	}
	switch t := v.(type) {
	case string:
		return t, nil
	case []byte:
		return string(t), nil
	default:
		return fmt.Sprintf("%v", v), nil
	}
}

func (s *PostgresStore) UpsertComment(ctx context.Context, in IssueComment) error {
	origin := in.Origin
	if origin == "" {
		origin = "github"
	}
	return s.qw.UpsertGitHubIssueComment(ctx, db.UpsertGitHubIssueCommentParams{
		Namespace: in.Namespace, Name: in.Name, GitHubID: in.GitHubID,
		IssueNumber: int64(in.IssueNumber), Body: in.Body, AuthorLogin: in.AuthorLogin,
		AuthorAvatarURL: in.AuthorAvatarURL, HTMLURL: in.HTMLURL, Origin: origin,
		AuthorULID: in.AuthorULID, CreatedAt: in.CreatedAt, UpdatedAt: in.UpdatedAt,
		Deleted: boolToInt(in.Deleted),
	})
}

func commentFromRow(r db.GhIssueComment) IssueComment {
	return IssueComment{
		Namespace: r.Namespace, Name: r.Name, GitHubID: r.GitHubID, IssueNumber: int(r.IssueNumber),
		Body: r.Body, AuthorLogin: r.AuthorLogin, AuthorAvatarURL: r.AuthorAvatarURL,
		HTMLURL: r.HTMLURL, Origin: r.Origin, AuthorULID: r.AuthorULID,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, Deleted: r.Deleted != 0,
	}
}

func (s *PostgresStore) ListComments(ctx context.Context, ns, name string, number int) ([]IssueComment, error) {
	rows, err := s.q.ListGitHubIssueComments(ctx, db.ListGitHubIssueCommentsParams{Namespace: ns, Name: name, IssueNumber: int64(number)})
	if err != nil {
		return nil, err
	}
	out := make([]IssueComment, 0, len(rows))
	for _, r := range rows {
		out = append(out, commentFromRow(r))
	}
	return out, nil
}

func (s *PostgresStore) UpsertCheck(ctx context.Context, in Check) error {
	kind := in.Kind
	if kind == "" {
		kind = "check_run"
	}
	return s.qw.UpsertGitHubCheck(ctx, db.UpsertGitHubCheckParams{
		Namespace: in.Namespace, Name: in.Name, CommitSHA: in.CommitSHA, CheckName: in.CheckName,
		GitHubID: in.GitHubID, Kind: kind, Status: in.Status, Conclusion: in.Conclusion,
		DetailsURL: in.DetailsURL, StartedAt: in.StartedAt, CompletedAt: in.CompletedAt,
		UpdatedAt: in.UpdatedAt, FromFork: in.FromFork,
	})
}

// PruneChecksNotIn deletes rows for one commit whose check_name is not in
// keepNames (the set GitHub currently reports). It clears orphans the
// upsert-by-(commit,check_name) path can never overwrite: a check whose job was
// renamed or removed. An empty keepNames is a no-op, never a mass delete.
func (s *PostgresStore) PruneChecksNotIn(ctx context.Context, ns, name, commitSHA string, keepNames []string) error {
	if len(keepNames) == 0 {
		return nil
	}
	return s.qw.DeleteGitHubChecksNotIn(ctx, db.DeleteGitHubChecksNotInParams{
		Namespace: ns, Name: name, CommitSHA: commitSHA, KeepNames: keepNames,
	})
}

func (s *PostgresStore) GetCheck(ctx context.Context, ns, name, commitSHA, checkName string) (Check, bool, error) {
	row, err := s.q.GetGitHubCheck(ctx, db.GetGitHubCheckParams{
		Namespace: ns, Name: name, CommitSHA: commitSHA, CheckName: checkName,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Check{}, false, nil
	}
	if err != nil {
		return Check{}, false, err
	}
	return checkFromRow(row), true, nil
}

func checkFromRow(r db.GhCheck) Check {
	return Check{
		Namespace: r.Namespace, Name: r.Name, CommitSHA: r.CommitSHA, CheckName: r.CheckName,
		GitHubID: r.GitHubID, Kind: r.Kind, Status: r.Status, Conclusion: r.Conclusion,
		DetailsURL: r.DetailsURL, StartedAt: r.StartedAt, CompletedAt: r.CompletedAt, UpdatedAt: r.UpdatedAt,
		FromFork: r.FromFork,
	}
}

func (s *PostgresStore) ChecksForCommits(ctx context.Context, ns, name string, shas []string) (map[string][]Check, error) {
	out := map[string][]Check{}
	if len(shas) == 0 {
		return out, nil
	}
	rows, err := s.q.ListGitHubChecksForCommits(ctx, db.ListGitHubChecksForCommitsParams{Namespace: ns, Name: name, CommitShas: shas})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		c := checkFromRow(r)
		out[c.CommitSHA] = append(out[c.CommitSHA], c)
	}
	return out, nil
}

func (s *PostgresStore) UpsertPullRequest(ctx context.Context, in PullRequest) error {
	return s.qw.UpsertGitHubPullRequest(ctx, db.UpsertGitHubPullRequestParams{
		Namespace: in.Namespace, Name: in.Name, Number: int64(in.Number), GitHubID: in.GitHubID,
		Title: in.Title, Body: in.Body, State: in.State, Merged: boolToInt(in.Merged), Draft: boolToInt(in.Draft),
		AuthorLogin: in.AuthorLogin, AuthorID: in.AuthorID, AuthorAvatarURL: in.AuthorAvatarURL, Labels: marshalLabels(in.Labels),
		HeadRef: in.HeadRef, HeadSHA: in.HeadSHA, HeadRepoFullName: in.HeadRepoFullName,
		BaseRef: in.BaseRef, BaseSHA: in.BaseSHA, CommentsCount: int64(in.CommentsCount),
		ReviewCommentsCount: int64(in.ReviewCommentsCount), HTMLURL: in.HTMLURL,
		CreatedAt: in.CreatedAt, UpdatedAt: in.UpdatedAt, ClosedAt: in.ClosedAt, MergedAt: in.MergedAt,
		Deleted: boolToInt(in.Deleted), RequestedReviewers: marshalPRReviewers(in.RequestedReviewers),
	})
}

func (s *PostgresStore) SetPullRequestRequestedReviewers(ctx context.Context, ns, name string, number int, reviewers []PRReviewer, updatedAt string) (bool, error) {
	n, err := s.qw.SetGitHubPullRequestRequestedReviewers(ctx, db.SetGitHubPullRequestRequestedReviewersParams{
		RequestedReviewers: marshalPRReviewers(reviewers),
		Namespace:          ns, Name: name, Number: int64(number), UpdatedAt: updatedAt,
	})
	return n > 0, err
}

// marshalPRReviewers encodes requested reviewers for the
// requested_reviewers column. None encodes as "[]", the column default, so
// an unchanged empty list compares equal to a row that never had one.
func marshalPRReviewers(in []PRReviewer) string {
	if len(in) == 0 {
		return "[]"
	}
	b, err := json.Marshal(in)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func unmarshalPRReviewers(s string) []PRReviewer {
	if s == "" {
		return nil
	}
	var out []PRReviewer
	_ = json.Unmarshal([]byte(s), &out)
	return out
}

func pullRequestFromRow(r db.GhPullRequest) PullRequest {
	return PullRequest{
		Namespace: r.Namespace, Name: r.Name, Number: int(r.Number), GitHubID: r.GitHubID,
		Title: r.Title, Body: r.Body, State: r.State, Merged: r.Merged != 0, Draft: r.Draft != 0,
		AuthorLogin: r.AuthorLogin, AuthorID: r.AuthorID, AuthorAvatarURL: r.AuthorAvatarURL, Labels: unmarshalLabels(r.Labels),
		HeadRef: r.HeadRef, HeadSHA: r.HeadSHA, HeadRepoFullName: r.HeadRepoFullName,
		BaseRef: r.BaseRef, BaseSHA: r.BaseSHA, CommentsCount: int(r.CommentsCount),
		ReviewCommentsCount: int(r.ReviewCommentsCount), HTMLURL: r.HTMLURL, ReviewID: r.ReviewID,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, ClosedAt: r.ClosedAt, MergedAt: r.MergedAt,
		Deleted: r.Deleted != 0, RequestedReviewers: unmarshalPRReviewers(r.RequestedReviewers),
	}
}

func mapPullRequests(rows []db.GhPullRequest) []PullRequest {
	out := make([]PullRequest, 0, len(rows))
	for _, r := range rows {
		out = append(out, pullRequestFromRow(r))
	}
	return out
}

func (s *PostgresStore) ListPullRequests(ctx context.Context, ns, name, state string) ([]PullRequest, error) {
	if state == "" {
		rows, err := s.q.ListGitHubPullRequests(ctx, db.ListGitHubPullRequestsParams{Namespace: ns, Name: name})
		if err != nil {
			return nil, err
		}
		return mapPullRequests(rows), nil
	}
	rows, err := s.q.ListGitHubPullRequestsByState(ctx, db.ListGitHubPullRequestsByStateParams{Namespace: ns, Name: name, State: state})
	if err != nil {
		return nil, err
	}
	return mapPullRequests(rows), nil
}

func (s *PostgresStore) GetPullRequest(ctx context.Context, ns, name string, number int) (PullRequest, bool, error) {
	row, err := s.q.GetGitHubPullRequest(ctx, db.GetGitHubPullRequestParams{Namespace: ns, Name: name, Number: int64(number)})
	if errors.Is(err, sql.ErrNoRows) {
		return PullRequest{}, false, nil
	}
	if err != nil {
		return PullRequest{}, false, err
	}
	return pullRequestFromRow(row), true, nil
}

func (s *PostgresStore) GetPullRequestByReviewID(ctx context.Context, ns, name, reviewID string) (PullRequest, bool, error) {
	row, err := s.q.GetGitHubPullRequestByReviewID(ctx, db.GetGitHubPullRequestByReviewIDParams{Namespace: ns, Name: name, ReviewID: reviewID})
	if errors.Is(err, sql.ErrNoRows) {
		return PullRequest{}, false, nil
	}
	if err != nil {
		return PullRequest{}, false, err
	}
	return pullRequestFromRow(row), true, nil
}

func (s *PostgresStore) SetPullRequestReviewID(ctx context.Context, ns, name string, number int, reviewID string) error {
	return s.qw.SetGitHubPullRequestReviewID(ctx, db.SetGitHubPullRequestReviewIDParams{
		ReviewID: reviewID, Namespace: ns, Name: name, Number: int64(number),
	})
}

func (s *PostgresStore) MaxPullRequestUpdatedAt(ctx context.Context, ns, name string) (string, error) {
	v, err := s.q.MaxGitHubPullRequestUpdatedAt(ctx, db.MaxGitHubPullRequestUpdatedAtParams{Namespace: ns, Name: name})
	if err != nil {
		return "", err
	}
	if v == nil {
		return "", nil
	}
	switch t := v.(type) {
	case string:
		return t, nil
	case []byte:
		return string(t), nil
	default:
		return fmt.Sprintf("%v", v), nil
	}
}

func (s *PostgresStore) UpsertPRReview(ctx context.Context, in PRReview) error {
	return s.qw.UpsertGitHubPRReview(ctx, db.UpsertGitHubPRReviewParams{
		Namespace: in.Namespace, Name: in.Name, GitHubID: in.GitHubID, PRNumber: int64(in.PRNumber),
		State: in.State, Body: in.Body, AuthorLogin: in.AuthorLogin, AuthorAvatarURL: in.AuthorAvatarURL,
		CommitSHA: in.CommitSHA, HTMLURL: in.HTMLURL, SubmittedAt: in.SubmittedAt, UpdatedAt: in.UpdatedAt,
		Deleted: boolToInt(in.Deleted), AuthorID: in.AuthorID,
	})
}

func prReviewFromRow(r db.GhPrReview) PRReview {
	return PRReview{
		Namespace: r.Namespace, Name: r.Name, GitHubID: r.GitHubID, PRNumber: int(r.PRNumber),
		State: r.State, Body: r.Body, AuthorLogin: r.AuthorLogin, AuthorAvatarURL: r.AuthorAvatarURL,
		CommitSHA: r.CommitSHA, HTMLURL: r.HTMLURL, SubmittedAt: r.SubmittedAt, UpdatedAt: r.UpdatedAt,
		Deleted: r.Deleted != 0, AuthorID: r.AuthorID,
	}
}

// PRQueueActivity implements Reader with the one ListPRQueueActivity query.
// A viewer with neither a GitHub id nor a login matches no reviews.
func (s *PostgresStore) PRQueueActivity(ctx context.Context, ns, name string, viewerID int64, viewerLogin string) ([]PRQueueActivity, error) {
	rows, err := s.q.ListPRQueueActivity(ctx, db.ListPRQueueActivityParams{
		ViewerID: viewerID, ViewerLogin: viewerLogin, Namespace: ns, Name: name,
	})
	if err != nil {
		return nil, err
	}
	out := make([]PRQueueActivity, 0, len(rows))
	for _, r := range rows {
		a := PRQueueActivity{Number: int(r.Number), ReviewID: r.ReviewID, AuthorActiveAt: r.AuthorActiveAt}
		var raw [][3]string
		if err := json.Unmarshal([]byte(r.ViewerReviews), &raw); err != nil {
			return nil, fmt.Errorf("githubinbound: pr %d viewer reviews: %w", r.Number, err)
		}
		for _, v := range raw {
			a.ViewerReviews = append(a.ViewerReviews, PRQueueReview{State: v[0], SubmittedAt: v[1], CommitSHA: v[2]})
		}
		sort.SliceStable(a.ViewerReviews, func(i, j int) bool {
			return a.ViewerReviews[i].SubmittedAt < a.ViewerReviews[j].SubmittedAt
		})
		out = append(out, a)
	}
	return out, nil
}

func (s *PostgresStore) ListPRReviews(ctx context.Context, ns, name string, number int) ([]PRReview, error) {
	rows, err := s.q.ListGitHubPRReviews(ctx, db.ListGitHubPRReviewsParams{Namespace: ns, Name: name, PRNumber: int64(number)})
	if err != nil {
		return nil, err
	}
	out := make([]PRReview, 0, len(rows))
	for _, r := range rows {
		out = append(out, prReviewFromRow(r))
	}
	return out, nil
}

func (s *PostgresStore) UpsertPRReviewComment(ctx context.Context, in PRReviewComment) error {
	origin := in.Origin
	if origin == "" {
		origin = "github"
	}
	return s.qw.UpsertGitHubPRReviewComment(ctx, db.UpsertGitHubPRReviewCommentParams{
		Namespace: in.Namespace, Name: in.Name, GitHubID: in.GitHubID, PRNumber: int64(in.PRNumber),
		ReviewGitHubID: in.ReviewGitHubID, InReplyToID: in.InReplyToID, Body: in.Body,
		AuthorLogin: in.AuthorLogin, AuthorAvatarURL: in.AuthorAvatarURL, Path: in.Path,
		Line: int64(in.Line), Side: in.Side, CommitSHA: in.CommitSHA, DiffHunk: in.DiffHunk,
		HTMLURL: in.HTMLURL, Origin: origin, AuthorULID: in.AuthorULID,
		CreatedAt: in.CreatedAt, UpdatedAt: in.UpdatedAt, Deleted: boolToInt(in.Deleted),
	})
}

func prReviewCommentFromRow(r db.GhPrReviewComment) PRReviewComment {
	return PRReviewComment{
		Namespace: r.Namespace, Name: r.Name, GitHubID: r.GitHubID, PRNumber: int(r.PRNumber),
		ReviewGitHubID: r.ReviewGitHubID, InReplyToID: r.InReplyToID, Body: r.Body,
		AuthorLogin: r.AuthorLogin, AuthorAvatarURL: r.AuthorAvatarURL, Path: r.Path,
		Line: int(r.Line), Side: r.Side, CommitSHA: r.CommitSHA, DiffHunk: r.DiffHunk,
		HTMLURL: r.HTMLURL, Origin: r.Origin, AuthorULID: r.AuthorULID,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, Deleted: r.Deleted != 0,
	}
}

func (s *PostgresStore) ListPRReviewComments(ctx context.Context, ns, name string, number int) ([]PRReviewComment, error) {
	rows, err := s.q.ListGitHubPRReviewComments(ctx, db.ListGitHubPRReviewCommentsParams{Namespace: ns, Name: name, PRNumber: int64(number)})
	if err != nil {
		return nil, err
	}
	out := make([]PRReviewComment, 0, len(rows))
	for _, r := range rows {
		out = append(out, prReviewCommentFromRow(r))
	}
	return out, nil
}

// compile-time interface check
var _ Store = (*PostgresStore)(nil)
