package githubinbound

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// WriteBackProvider is the subset of githubapp.Provider write-back needs.
type WriteBackProvider interface {
	CreateIssueComment(ctx context.Context, link registry.GitHubLink, issueNumber int, body, actingToken string) (githubapp.GitHubIssueComment, error)
	SetIssueState(ctx context.Context, link registry.GitHubLink, issueNumber int, state, reason, actingToken string) (githubapp.GitHubIssue, error)
	CreateIssue(ctx context.Context, link registry.GitHubLink, title, body string, labels []string, actingToken string) (githubapp.GitHubIssue, error)
	CreatePRComment(ctx context.Context, link registry.GitHubLink, prNumber int, body, actingToken string) (githubapp.GitHubIssueComment, error)
	MergePR(ctx context.Context, link registry.GitHubLink, prNumber int, headSHA, mergeMethod, commitTitle, commitMessage, actingToken string) (string, error)
	ClosePR(ctx context.Context, link registry.GitHubLink, prNumber int, actingToken string) (githubapp.GitHubPullRequest, error)
	CreatePRReviewCommentReply(ctx context.Context, link registry.GitHubLink, prNumber int, inReplyToID int64, body, actingToken string) (githubapp.GitHubPRReviewComment, error)
	CreatePRReviewComment(ctx context.Context, link registry.GitHubLink, prNumber int, body, commitID, path string, line int, side, actingToken string) (githubapp.GitHubPRReviewComment, error)
	CreatePRReview(ctx context.Context, link registry.GitHubLink, prNumber int, in githubapp.PRReviewInput, actingToken string) (githubapp.GitHubPRReview, error)
}

// Actor is who a write-back is for: the neutral connect.Actor, whose
// ActingToken, when set, is the user's GitHub user-to-server token, so
// GitHub attributes the write to them instead of the GitStack App bot.
type Actor = connect.Actor

type WriteBack struct {
	prov  WriteBackProvider
	store Store
	now   func() time.Time
}

func NewWriteBack(prov WriteBackProvider, store Store) *WriteBack {
	return &WriteBack{prov: prov, store: store, now: time.Now}
}

// Comment posts a comment to GitHub and optimistically upserts the projection
// with the real comment id returned by the API.
func (w *WriteBack) Comment(ctx context.Context, rec registry.Repo, issueNumber int, body string, actor Actor) error {
	created, err := w.prov.CreateIssueComment(ctx, rec.GitHubLink, issueNumber, body, actor.ActingToken)
	if err != nil {
		return fmt.Errorf("github: %w", err)
	}
	return w.recordComment(ctx, rec, issueNumber, created, actor)
}

// recordComment upserts the projection row for a comment GitHub just
// created on issue or PR number, as actor.
func (w *WriteBack) recordComment(ctx context.Context, rec registry.Repo, number int, created githubapp.GitHubIssueComment, actor Actor) error {
	when := w.now().UTC().Format(time.RFC3339)
	return w.store.UpsertComment(ctx, IssueComment{
		Namespace: rec.Namespace, Name: rec.Name, GitHubID: created.ID, IssueNumber: number,
		Body: created.Body, AuthorLogin: created.AuthorLogin, AuthorAvatarURL: created.AuthorAvatarURL,
		HTMLURL: created.HTMLURL, Origin: "gitstack", AuthorULID: actor.ULID,
		CreatedAt: orElse(created.CreatedAt, when), UpdatedAt: orElse(created.UpdatedAt, when),
	})
}

// SetState closes or reopens an issue and optimistically updates the projection.
// reason is the GitHub close reason ("completed" | "not_planned"); it only
// applies when closing and is ignored on reopen.
func (w *WriteBack) SetState(ctx context.Context, rec registry.Repo, issueNumber int, state, reason string, actor Actor) error {
	if state != "open" && state != "closed" {
		return fmt.Errorf("invalid state %q", state)
	}
	if state == "open" {
		reason = ""
	} else if reason != "" && reason != "completed" && reason != "not_planned" {
		return fmt.Errorf("invalid close reason %q", reason)
	}
	updated, err := w.prov.SetIssueState(ctx, rec.GitHubLink, issueNumber, state, reason, actor.ActingToken)
	if err != nil {
		return fmt.Errorf("github: %w", err)
	}
	existing, ok, err := w.store.GetIssue(ctx, rec.Namespace, rec.Name, issueNumber)
	if err != nil {
		return err
	}
	if !ok {
		existing = Issue{Namespace: rec.Namespace, Name: rec.Name, Number: issueNumber}
	}
	existing.State = state
	existing.StateReason = orElse(updated.StateReason, reason)
	existing.UpdatedAt = orElse(updated.UpdatedAt, w.now().UTC().Format(time.RFC3339))
	existing.ClosedAt = updated.ClosedAt
	return w.store.UpsertIssue(ctx, existing)
}

// CreateIssue files an issue on GitHub and optimistically upserts the
// projection with what GitHub answered, so it lists before the webhook
// arrives.
func (w *WriteBack) CreateIssue(ctx context.Context, rec registry.Repo, title, body string, labels []string, actor Actor) (Issue, error) {
	made, err := w.prov.CreateIssue(ctx, rec.GitHubLink, title, body, labels, actor.ActingToken)
	if err != nil {
		return Issue{}, fmt.Errorf("github: %w", err)
	}
	when := w.now().UTC().Format(time.RFC3339)
	iss := Issue{
		Namespace: rec.Namespace, Name: rec.Name, Number: made.Number, GitHubID: made.ID,
		Title: made.Title, Body: made.Body, State: orElse(made.State, "open"), AuthorLogin: made.AuthorLogin,
		AuthorAvatarURL: made.AuthorAvatarURL, HTMLURL: made.HTMLURL,
		CreatedAt: orElse(made.CreatedAt, when), UpdatedAt: orElse(made.UpdatedAt, when),
	}
	for _, l := range made.Labels {
		iss.Labels = append(iss.Labels, Label{Name: l.Name, Color: l.Color})
	}
	return iss, w.store.UpsertIssue(ctx, iss)
}

// CommentPR posts a comment to a PR's conversation (PRs share the
// gh_issue_comments projection) and optimistically upserts the row with the
// real comment id returned by the API.
func (w *WriteBack) CommentPR(ctx context.Context, rec registry.Repo, prNumber int, body string, actor Actor) error {
	created, err := w.prov.CreatePRComment(ctx, rec.GitHubLink, prNumber, body, actor.ActingToken)
	if err != nil {
		return fmt.Errorf("github: %w", err)
	}
	return w.recordComment(ctx, rec, prNumber, created, actor)
}

// MergePR merges a PR via the requested method and returns the merge commit SHA.
// headSHA is the head the caller judged the PR at: GitHub refuses the merge
// once the PR's head is anything else (githubapp.ErrPRHeadMoved).
// mergeMethod defaults to "squash" when empty and must be squash or rebase:
// GitStack never makes a merge commit, on GitHub either. The review transition (merged → landed) is owned by the
// pull_request merged webhook + materializer, so this does NOT optimistically
// touch the projection. The provider error is surfaced verbatim.
func (w *WriteBack) MergePR(ctx context.Context, rec registry.Repo, prNumber int, headSHA, mergeMethod, commitTitle, commitMessage string, actor Actor) (string, error) {
	if mergeMethod == "" {
		mergeMethod = "squash"
	}
	if mergeMethod != "squash" && mergeMethod != "rebase" {
		return "", fmt.Errorf("invalid merge method %q", mergeMethod)
	}
	sha, err := w.prov.MergePR(ctx, rec.GitHubLink, prNumber, headSHA, mergeMethod, commitTitle, commitMessage, actor.ActingToken)
	if err != nil {
		return "", err
	}
	return sha, nil
}

// ClosePR closes a PR on GitHub and optimistically marks the projection row
// closed (read-modify-write, like SetState); the webhook reconciles and the
// materializer prunes the synthetic review's ref.
func (w *WriteBack) ClosePR(ctx context.Context, rec registry.Repo, prNumber int, actor Actor) error {
	updated, err := w.prov.ClosePR(ctx, rec.GitHubLink, prNumber, actor.ActingToken)
	if err != nil {
		return fmt.Errorf("github: %w", err)
	}
	existing, ok, err := w.store.GetPullRequest(ctx, rec.Namespace, rec.Name, prNumber)
	if err != nil {
		return err
	}
	if !ok {
		existing = PullRequest{Namespace: rec.Namespace, Name: rec.Name, Number: prNumber}
	}
	existing.State = "closed"
	existing.UpdatedAt = orElse(updated.UpdatedAt, w.now().UTC().Format(time.RFC3339))
	existing.ClosedAt = orElse(updated.ClosedAt, existing.ClosedAt)
	return w.store.UpsertPullRequest(ctx, existing)
}

// ReplyPRReviewComment posts a reply to an existing inline review-comment thread
// (in_reply_to = the thread root) and optimistically upserts the projection with
// the real comment id. Body is sent verbatim.
func (w *WriteBack) ReplyPRReviewComment(ctx context.Context, rec registry.Repo, prNumber int, inReplyToID int64, body string, actor Actor) error {
	created, err := w.prov.CreatePRReviewCommentReply(ctx, rec.GitHubLink, prNumber, inReplyToID, body, actor.ActingToken)
	if err != nil {
		return fmt.Errorf("github: %w", err)
	}
	return w.upsertReviewComment(ctx, rec, prNumber, created, actor)
}

// CommentPRInline starts a new inline review comment on a PR diff line and
// optimistically upserts the projection. Body is sent verbatim. Named to
// parallel CommentPR; wraps the provider's CreatePRReviewComment.
func (w *WriteBack) CommentPRInline(ctx context.Context, rec registry.Repo, prNumber int, body, commitID, path string, line int, side string, actor Actor) error {
	created, err := w.prov.CreatePRReviewComment(ctx, rec.GitHubLink, prNumber, body, commitID, path, line, side, actor.ActingToken)
	if err != nil {
		return fmt.Errorf("github: %w", err)
	}
	return w.upsertReviewComment(ctx, rec, prNumber, created, actor)
}

// ReviewPR submits a pull request review (approve or request changes) as
// the acting user and records GitHub's answer in the projection at once, so
// the review page shows it before the pull_request_review webhook arrives.
// The webhook carries the same review id and submitted time, so it rewrites
// the same row instead of adding a second. The state is stored in webhook
// spelling ("approved"), as the webhook will store it.
//
// An actor with no ActingToken is refused before GitHub is asked: a review
// from the app's own token would not count as this person's.
func (w *WriteBack) ReviewPR(ctx context.Context, rec registry.Repo, prNumber int, in githubapp.PRReviewInput, actor Actor) (PRReview, error) {
	if actor.ActingToken == "" {
		return PRReview{}, githubapp.ErrUserAuthorizationRequired
	}
	if in.Event != githubapp.PRReviewApprove && in.Event != githubapp.PRReviewRequestChanges {
		return PRReview{}, fmt.Errorf("invalid review event %q", in.Event)
	}
	created, err := w.prov.CreatePRReview(ctx, rec.GitHubLink, prNumber, in, actor.ActingToken)
	if err != nil {
		return PRReview{}, err
	}
	submitted := orElse(created.SubmittedAt, w.now().UTC().Format(time.RFC3339))
	rev := PRReview{
		Namespace: rec.Namespace, Name: rec.Name, GitHubID: created.ID, PRNumber: prNumber,
		State: strings.ToLower(created.State), Body: created.Body,
		AuthorLogin: created.AuthorLogin, AuthorID: created.AuthorID, AuthorAvatarURL: created.AuthorAvatarURL,
		CommitSHA: created.CommitSHA, HTMLURL: created.HTMLURL,
		SubmittedAt: submitted, UpdatedAt: submitted,
	}
	if err := w.store.UpsertPRReview(ctx, rev); err != nil {
		return PRReview{}, err
	}
	return rev, nil
}

// upsertReviewComment records a just-created review comment into the projection,
// stamping gitstack origin + the acting user's ULID. Mirrors CommentPR's
// optimistic write so a same-tab reload shows the comment before the webhook echo.
func (w *WriteBack) upsertReviewComment(ctx context.Context, rec registry.Repo, prNumber int, created githubapp.GitHubPRReviewComment, actor Actor) error {
	when := w.now().UTC().Format(time.RFC3339)
	return w.store.UpsertPRReviewComment(ctx, PRReviewComment{
		Namespace: rec.Namespace, Name: rec.Name, GitHubID: created.ID, PRNumber: prNumber,
		ReviewGitHubID: created.ReviewID, InReplyToID: created.InReplyToID, Body: created.Body,
		AuthorLogin: created.AuthorLogin, AuthorAvatarURL: created.AuthorAvatarURL, Path: created.Path,
		Line: created.Line, Side: created.Side, CommitSHA: created.CommitSHA, DiffHunk: created.DiffHunk,
		HTMLURL: created.HTMLURL, Origin: "gitstack", AuthorULID: actor.ULID,
		CreatedAt: orElse(created.CreatedAt, when), UpdatedAt: orElse(created.UpdatedAt, when),
	})
}

func orElse(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}
