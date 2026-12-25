package githubinbound_test

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

type fakeWBProvider struct {
	lastComment           string
	lastState             string
	lastReason            string
	lastPRComment         string
	lastMergeMethod       string
	lastMergeNumber       int
	lastMergeHead         string
	lastCommitTitle       string
	lastCommitMessage     string
	lastCloseNumber       int
	mergeSHA              string
	lastReviewReplyBody   string
	lastReviewReplyTo     int64
	lastReviewCommentBody string
	lastActingToken       string
	lastReview            githubapp.PRReviewInput
	reviewErr             error
}

func (f *fakeWBProvider) CreateIssueComment(_ context.Context, _ registry.GitHubLink, n int, body, actingToken string) (githubapp.GitHubIssueComment, error) {
	f.lastActingToken = actingToken
	f.lastComment = body
	return githubapp.GitHubIssueComment{ID: 555, IssueNumber: n, Body: body, AuthorLogin: "gitstack[bot]", UpdatedAt: "2026-06-13T09:00:00Z"}, nil
}
func (f *fakeWBProvider) CreateIssue(_ context.Context, _ registry.GitHubLink, title, body string, _ []string, _ string) (githubapp.GitHubIssue, error) {
	return githubapp.GitHubIssue{Number: 99, ID: 990, Title: title, Body: body, State: "open"}, nil
}

func (f *fakeWBProvider) SetIssueState(_ context.Context, _ registry.GitHubLink, n int, state, reason, actingToken string) (githubapp.GitHubIssue, error) {
	f.lastState = state
	f.lastReason = reason
	return githubapp.GitHubIssue{Number: n, State: state, StateReason: reason, UpdatedAt: "2026-06-13T09:00:00Z"}, nil
}
func (f *fakeWBProvider) CreatePRComment(_ context.Context, _ registry.GitHubLink, n int, body, actingToken string) (githubapp.GitHubIssueComment, error) {
	f.lastActingToken = actingToken
	f.lastPRComment = body
	return githubapp.GitHubIssueComment{ID: 777, IssueNumber: n, Body: body, AuthorLogin: "gitstack[bot]", UpdatedAt: "2026-06-13T09:00:00Z"}, nil
}
func (f *fakeWBProvider) MergePR(_ context.Context, _ registry.GitHubLink, n int, headSHA, mergeMethod, commitTitle, commitMessage, actingToken string) (string, error) {
	f.lastMergeNumber = n
	f.lastMergeHead = headSHA
	f.lastMergeMethod = mergeMethod
	f.lastCommitTitle = commitTitle
	f.lastCommitMessage = commitMessage
	return f.mergeSHA, nil
}
func (f *fakeWBProvider) ClosePR(_ context.Context, _ registry.GitHubLink, n int, actingToken string) (githubapp.GitHubPullRequest, error) {
	f.lastCloseNumber = n
	return githubapp.GitHubPullRequest{Number: n, State: "closed", UpdatedAt: "2026-06-13T09:00:00Z"}, nil
}
func (f *fakeWBProvider) CreatePRReviewCommentReply(_ context.Context, _ registry.GitHubLink, n int, inReplyToID int64, body, actingToken string) (githubapp.GitHubPRReviewComment, error) {
	f.lastReviewReplyBody = body
	f.lastReviewReplyTo = inReplyToID
	return githubapp.GitHubPRReviewComment{ID: 901, PRNumber: n, InReplyToID: inReplyToID, Body: body, AuthorLogin: "gitstack[bot]", Path: "main.go", Line: 42, Side: "RIGHT", UpdatedAt: "2026-06-15T09:00:00Z"}, nil
}
func (f *fakeWBProvider) CreatePRReviewComment(_ context.Context, _ registry.GitHubLink, n int, body, commitID, path string, line int, side, actingToken string) (githubapp.GitHubPRReviewComment, error) {
	f.lastReviewCommentBody = body
	return githubapp.GitHubPRReviewComment{ID: 902, PRNumber: n, Body: body, AuthorLogin: "gitstack[bot]", Path: path, Line: line, Side: side, CommitSHA: commitID, UpdatedAt: "2026-06-15T09:00:00Z"}, nil
}

func (f *fakeWBProvider) CreatePRReview(_ context.Context, _ registry.GitHubLink, n int, in githubapp.PRReviewInput, actingToken string) (githubapp.GitHubPRReview, error) {
	f.lastActingToken = actingToken
	f.lastReview = in
	if f.reviewErr != nil {
		return githubapp.GitHubPRReview{}, f.reviewErr
	}
	state := "APPROVED"
	if in.Event == githubapp.PRReviewRequestChanges {
		state = "CHANGES_REQUESTED"
	}
	return githubapp.GitHubPRReview{ID: 7001, PRNumber: n, State: state, Body: in.Body, AuthorLogin: "joel", AuthorID: 42,
		CommitSHA: in.CommitID, SubmittedAt: "2026-06-15T09:00:00Z"}, nil
}

func TestWriteBackComment(t *testing.T) {
	store := &fakeStore{}
	prov := &fakeWBProvider{}
	wb := githubinbound.NewWriteBack(prov, store)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}

	err := wb.Comment(context.Background(), rec, 7, "looks good", githubinbound.Actor{Handle: "joel", ULID: "01JOEL"})
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	if prov.lastComment != "looks good" {
		t.Fatalf("comment body = %q; want %q (no attribution suffix)", prov.lastComment, "looks good")
	}
	if len(store.comments) != 1 || store.comments[0].Origin != "gitstack" || store.comments[0].AuthorULID != "01JOEL" {
		t.Fatalf("optimistic upsert wrong: %+v", store.comments)
	}
}

func TestWriteBackPRComment(t *testing.T) {
	store := &fakeStore{}
	prov := &fakeWBProvider{}
	wb := githubinbound.NewWriteBack(prov, store)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}
	if err := wb.CommentPR(context.Background(), rec, 12, "looks good", githubinbound.Actor{Handle: "joel", ULID: "01JOEL"}); err != nil {
		t.Fatalf("comment: %v", err)
	}
	if prov.lastPRComment != "looks good" {
		t.Fatalf("comment body = %q; want %q (no attribution suffix)", prov.lastPRComment, "looks good")
	}
	// echoed to PR conversation; optimistic upsert records gitstack origin + ULID.
	if len(store.comments) != 1 || store.comments[0].Origin != "gitstack" || store.comments[0].AuthorULID != "01JOEL" || store.comments[0].IssueNumber != 12 {
		t.Fatalf("optimistic upsert wrong: %+v", store.comments)
	}
}

func TestWriteBackMergePR(t *testing.T) {
	store := &fakeStore{}
	prov := &fakeWBProvider{mergeSHA: "m999"}
	wb := githubinbound.NewWriteBack(prov, store)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", InstallationID: 9}}
	sha, err := wb.MergePR(context.Background(), rec, 12, "headsha", "squash", "Custom title", "Custom body", githubinbound.Actor{Handle: "joel"})
	if err != nil || sha != "m999" || prov.lastMergeMethod != "squash" || prov.lastMergeHead != "headsha" {
		t.Fatalf("sha=%q method=%q head=%q err=%v", sha, prov.lastMergeMethod, prov.lastMergeHead, err)
	}
	if prov.lastCommitTitle != "Custom title" || prov.lastCommitMessage != "Custom body" {
		t.Fatalf("commit message not threaded: title=%q body=%q", prov.lastCommitTitle, prov.lastCommitMessage)
	}
	// Empty method defaults to squash.
	if _, err := wb.MergePR(context.Background(), rec, 12, "", "", "", "", githubinbound.Actor{}); err != nil {
		t.Fatalf("default merge: %v", err)
	}
	if prov.lastMergeMethod != "squash" {
		t.Fatalf("empty method should default to squash, got %q", prov.lastMergeMethod)
	}
	// An invalid method, and a merge commit (GitStack keeps history
	// linear), are rejected before calling the provider.
	for _, method := range []string{"bogus", "merge"} {
		prov.lastMergeMethod = "untouched"
		if _, err := wb.MergePR(context.Background(), rec, 12, "", method, "", "", githubinbound.Actor{}); err == nil {
			t.Fatalf("expected error on merge method %q", method)
		}
		if prov.lastMergeMethod != "untouched" {
			t.Fatalf("method %q should not reach provider, got %q", method, prov.lastMergeMethod)
		}
	}
}

func TestWriteBackClosePR(t *testing.T) {
	store := &fakeStore{pullRequests: []githubinbound.PullRequest{{Namespace: "acme", Name: "site", Number: 12, State: "open", Title: "wip"}}}
	prov := &fakeWBProvider{}
	wb := githubinbound.NewWriteBack(prov, store)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", InstallationID: 9}}
	if err := wb.ClosePR(context.Background(), rec, 12, githubinbound.Actor{Handle: "joel"}); err != nil {
		t.Fatalf("close: %v", err)
	}
	if prov.lastCloseNumber != 12 {
		t.Fatalf("provider close number = %d", prov.lastCloseNumber)
	}
	// Optimistic read-modify-write flips the existing row to closed (title preserved).
	last := store.pullRequests[len(store.pullRequests)-1]
	if last.State != "closed" || last.Number != 12 || last.Title != "wip" {
		t.Fatalf("optimistic pr upsert wrong: %+v", last)
	}
}

func TestWriteBackSetState(t *testing.T) {
	store := &fakeStore{}
	prov := &fakeWBProvider{}
	wb := githubinbound.NewWriteBack(prov, store)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}

	if err := wb.SetState(context.Background(), rec, 7, "closed", "not_planned", githubinbound.Actor{Handle: "joel", ULID: "01JOEL"}); err != nil {
		t.Fatalf("setstate: %v", err)
	}
	if prov.lastState != "closed" || prov.lastReason != "not_planned" {
		t.Fatalf("provider state = %q reason = %q", prov.lastState, prov.lastReason)
	}
	if len(store.issues) != 1 || store.issues[0].State != "closed" || store.issues[0].StateReason != "not_planned" || store.issues[0].Number != 7 {
		t.Fatalf("optimistic issue upsert wrong: %+v", store.issues)
	}
	// Reopening drops the close reason.
	if err := wb.SetState(context.Background(), rec, 7, "open", "not_planned", githubinbound.Actor{}); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if prov.lastReason != "" {
		t.Fatalf("reopen should clear reason, got %q", prov.lastReason)
	}
	if err := wb.SetState(context.Background(), rec, 7, "bogus", "", githubinbound.Actor{}); err == nil {
		t.Fatalf("expected error on invalid state")
	}
	if err := wb.SetState(context.Background(), rec, 7, "closed", "wontfix", githubinbound.Actor{}); err == nil {
		t.Fatalf("expected error on invalid close reason")
	}
}

func TestWriteBackReplyPRReviewComment(t *testing.T) {
	store := &fakeStore{}
	prov := &fakeWBProvider{}
	wb := githubinbound.NewWriteBack(prov, store)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}

	if err := wb.ReplyPRReviewComment(context.Background(), rec, 12, 555, "on it", githubinbound.Actor{Handle: "joel", ULID: "01JOEL"}); err != nil {
		t.Fatalf("reply: %v", err)
	}
	// Body is sent verbatim — no "via GitStack" attribution suffix.
	if prov.lastReviewReplyBody != "on it" || prov.lastReviewReplyTo != 555 {
		t.Fatalf("provider got body=%q replyTo=%d", prov.lastReviewReplyBody, prov.lastReviewReplyTo)
	}
	if len(store.prReviewComments) != 1 {
		t.Fatalf("want 1 upserted review comment, got %d", len(store.prReviewComments))
	}
	c := store.prReviewComments[0]
	if c.Origin != "gitstack" || c.AuthorULID != "01JOEL" || c.GitHubID != 901 || c.PRNumber != 12 || c.InReplyToID != 555 {
		t.Fatalf("optimistic upsert wrong: %+v", c)
	}
}

func TestWriteBackCommentPRInline(t *testing.T) {
	store := &fakeStore{}
	prov := &fakeWBProvider{}
	wb := githubinbound.NewWriteBack(prov, store)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}

	if err := wb.CommentPRInline(context.Background(), rec, 12, "first comment", "abc123", "main.go", 7, "RIGHT", githubinbound.Actor{Handle: "joel", ULID: "01JOEL"}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if prov.lastReviewCommentBody != "first comment" {
		t.Fatalf("provider got body=%q", prov.lastReviewCommentBody)
	}
	if len(store.prReviewComments) != 1 {
		t.Fatalf("want 1 upserted review comment, got %d", len(store.prReviewComments))
	}
	c := store.prReviewComments[0]
	if c.Origin != "gitstack" || c.AuthorULID != "01JOEL" || c.GitHubID != 902 || c.Path != "main.go" || c.Line != 7 || c.Side != "RIGHT" {
		t.Fatalf("optimistic upsert wrong: %+v", c)
	}
}

func TestCommentNoSuffixForwardsActingToken(t *testing.T) {
	prov := &fakeWBProvider{}
	wb := githubinbound.NewWriteBack(prov, &fakeStore{})
	rec := registry.Repo{ID: repotest.ID("ns", "repo"), Namespace: "ns", Name: "repo"}
	rec.GitHubLink = registry.GitHubLink{Owner: "o", Repo: "r", InstallationID: 1}

	err := wb.Comment(context.Background(), rec, 7, "Hello there.",
		githubinbound.Actor{Handle: "joel", ULID: "u1", ActingToken: "tok-123"})
	if err != nil {
		t.Fatalf("Comment: %v", err)
	}
	if prov.lastComment != "Hello there." {
		t.Fatalf("comment body = %q; want %q (no attribution suffix)", prov.lastComment, "Hello there.")
	}
	if prov.lastActingToken != "tok-123" {
		t.Fatalf("acting token = %q; want %q", prov.lastActingToken, "tok-123")
	}
}

// ReviewPR records GitHub's answer in the projection at once, and the
// pull_request_review webhook for the same review rewrites that row rather
// than adding a second one.
func TestWriteBackReviewPRRecordsAndWebhookIsIdempotent(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	seedRepo(t, db.New(sqlDB))
	store := githubinbound.NewPostgresStore(sqlDB)
	prov := &fakeWBProvider{}
	wb := githubinbound.NewWriteBack(prov, store)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}}

	got, err := wb.ReviewPR(ctx, rec, 12, githubapp.PRReviewInput{Event: githubapp.PRReviewApprove, CommitID: "abc123"},
		githubinbound.Actor{Handle: "joel", ULID: "01JOEL", ActingToken: "user-tok"})
	if err != nil {
		t.Fatalf("ReviewPR: %v", err)
	}
	if prov.lastActingToken != "user-tok" || prov.lastReview.CommitID != "abc123" {
		t.Fatalf("provider saw token %q, input %+v", prov.lastActingToken, prov.lastReview)
	}
	if got.State != "approved" || got.GitHubID != 7001 || got.AuthorID != 42 {
		t.Fatalf("recorded review = %+v; want webhook spelling and GitHub's id", got)
	}
	reviews, err := store.ListPRReviews(ctx, "acme", "site", 12)
	if err != nil || len(reviews) != 1 || reviews[0].State != "approved" || reviews[0].CommitSHA != "abc123" {
		t.Fatalf("projection after ReviewPR = %+v, %v", reviews, err)
	}

	r := githubinbound.NewReceiver("topsecret", store, func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true })
	body := `{"action":"submitted","review":{"id":7001,"state":"approved","commit_id":"abc123","user":{"id":42,"login":"joel"},"submitted_at":"2026-06-15T09:00:00Z"},"pull_request":{"number":12},"repository":{"id":4242}}`
	if status, err := r.Handle(ctx, "pull_request_review", []byte(body), sign("topsecret", body)); err != nil || status != 200 {
		t.Fatalf("webhook status=%d err=%v", status, err)
	}
	reviews, err = store.ListPRReviews(ctx, "acme", "site", 12)
	if err != nil || len(reviews) != 1 || reviews[0].GitHubID != 7001 || reviews[0].State != "approved" {
		t.Fatalf("projection after webhook = %+v, %v; want the one review", reviews, err)
	}
}

func TestWriteBackReviewPRRefusesWithoutUserToken(t *testing.T) {
	store := &fakeStore{}
	prov := &fakeWBProvider{}
	wb := githubinbound.NewWriteBack(prov, store)
	rec := registry.Repo{Namespace: "acme", Name: "site"}
	_, err := wb.ReviewPR(context.Background(), rec, 12, githubapp.PRReviewInput{Event: githubapp.PRReviewApprove},
		githubinbound.Actor{Handle: "joel", ULID: "01JOEL"})
	if !errors.Is(err, githubapp.ErrUserAuthorizationRequired) {
		t.Fatalf("err = %v; want ErrUserAuthorizationRequired", err)
	}
	if prov.lastReview.Event != "" || len(store.prReviews) != 0 {
		t.Fatalf("GitHub was asked (%+v) or the projection written (%+v)", prov.lastReview, store.prReviews)
	}
}

func TestWriteBackReviewPRPassesGitHubRefusalThrough(t *testing.T) {
	store := &fakeStore{}
	prov := &fakeWBProvider{reviewErr: githubapp.ErrPRReviewOwnPR}
	wb := githubinbound.NewWriteBack(prov, store)
	rec := registry.Repo{Namespace: "acme", Name: "site"}
	_, err := wb.ReviewPR(context.Background(), rec, 12, githubapp.PRReviewInput{Event: githubapp.PRReviewApprove},
		githubinbound.Actor{ActingToken: "user-tok"})
	if !errors.Is(err, githubapp.ErrPRReviewOwnPR) || len(store.prReviews) != 0 {
		t.Fatalf("err = %v, recorded %+v; want the refusal and nothing recorded", err, store.prReviews)
	}
}
