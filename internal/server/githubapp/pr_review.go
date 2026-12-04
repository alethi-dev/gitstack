package githubapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// The pull request review events GitStack submits. GitHub also takes
// COMMENT, which GitStack's PR comments already cover.
const (
	PRReviewApprove        = "APPROVE"
	PRReviewRequestChanges = "REQUEST_CHANGES"
)

var (
	// ErrPRReviewOwnPR is GitHub refusing a review because the reviewer
	// wrote the pull request: nobody may approve or request changes on
	// their own.
	ErrPRReviewOwnPR = errors.New("github refuses a review of your own pull request")
	// ErrPRReviewForbidden is GitHub answering 403 or 404: the user's
	// GitHub account cannot review pull requests in the repository (no
	// access, or the app is not installed where they can use it).
	ErrPRReviewForbidden = errors.New("github refused the review: no access to the pull request")
	// ErrPRReviewRejected is any other 422 from GitHub, such as a commit
	// that is not part of the pull request. Its message is GitHub's.
	ErrPRReviewRejected = errors.New("github rejected the review")
)

// PRReviewInput is one pull request review to submit.
type PRReviewInput struct {
	// Event is PRReviewApprove or PRReviewRequestChanges.
	Event string
	// Body is the review's text. GitHub requires one to request changes.
	Body string
	// CommitID is the PR head the reviewer saw. GitHub records the review
	// against it ("" means the PR's current head), so an approval from a
	// stale page says which commit it approved.
	CommitID string
}

// CreatePRReview submits a pull request review as the user whose token
// actingToken is (POST /repos/{owner}/{repo}/pulls/{n}/reviews). It never
// falls back to the installation token: an app's approval is not a
// person's review, so an empty actingToken is ErrUserAuthorizationRequired.
func (p *gitHubProvider) CreatePRReview(ctx context.Context, link registry.GitHubLink, prNumber int, in PRReviewInput, actingToken string) (GitHubPRReview, error) {
	if actingToken == "" {
		return GitHubPRReview{}, ErrUserAuthorizationRequired
	}
	fields := map[string]any{"event": in.Event}
	if in.Body != "" {
		fields["body"] = in.Body
	}
	if in.CommitID != "" {
		fields["commit_id"] = in.CommitID
	}
	payload, _ := json.Marshal(fields)
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/reviews", link.Owner, link.Repo, prNumber)
	req, err := p.tokenRequest(ctx, actingToken, http.MethodPost, path, bytes.NewReader(payload))
	if err != nil {
		return GitHubPRReview{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.do(req)
	if err != nil {
		return GitHubPRReview{}, err
	}
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return GitHubPRReview{}, prReviewError(resp.StatusCode, respBody)
	}
	var r struct {
		ID    int64  `json:"id"`
		State string `json:"state"`
		Body  string `json:"body"`
		User  struct {
			ID        int64  `json:"id"`
			Login     string `json:"login"`
			AvatarURL string `json:"avatar_url"`
		} `json:"user"`
		CommitID    string `json:"commit_id"`
		HTMLURL     string `json:"html_url"`
		SubmittedAt string `json:"submitted_at"`
	}
	if err := json.Unmarshal(respBody, &r); err != nil {
		return GitHubPRReview{}, err
	}
	return GitHubPRReview{
		ID: r.ID, PRNumber: prNumber, State: r.State, Body: r.Body,
		AuthorLogin: r.User.Login, AuthorID: r.User.ID, AuthorAvatarURL: r.User.AvatarURL,
		CommitSHA: r.CommitID, HTMLURL: r.HTMLURL, SubmittedAt: r.SubmittedAt,
	}, nil
}

// prReviewError maps GitHub's refusal of a review onto the errors callers
// branch on, keeping GitHub's own words in the message.
func prReviewError(status int, body []byte) error {
	msg := githubErrorMessage(body)
	switch {
	case status == http.StatusUnauthorized:
		return ErrUserAuthorizationRequired
	case status == http.StatusForbidden || status == http.StatusNotFound:
		return fmt.Errorf("%w (status %d: %s)", ErrPRReviewForbidden, status, msg)
	case status == http.StatusUnprocessableEntity && strings.Contains(strings.ToLower(msg), "own pull request"):
		return fmt.Errorf("%w: %s", ErrPRReviewOwnPR, msg)
	case status == http.StatusUnprocessableEntity:
		return fmt.Errorf("%w: %s", ErrPRReviewRejected, msg)
	default:
		return fmt.Errorf("create pull request review: status %d: %s", status, msg)
	}
}

// githubErrorMessage reads GitHub's error body: its message plus each
// entry of errors, which GitHub sends as strings or as objects with a
// message. Falls back to the raw body.
func githubErrorMessage(body []byte) string {
	var env struct {
		Message string            `json:"message"`
		Errors  []json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return strings.TrimSpace(string(body))
	}
	parts := []string{}
	if env.Message != "" {
		parts = append(parts, env.Message)
	}
	for _, raw := range env.Errors {
		var s string
		if json.Unmarshal(raw, &s) == nil && s != "" {
			parts = append(parts, s)
			continue
		}
		var o struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &o) == nil && o.Message != "" {
			parts = append(parts, o.Message)
		}
	}
	if len(parts) == 0 {
		return strings.TrimSpace(string(body))
	}
	return strings.Join(parts, ": ")
}

func (disabledProvider) CreatePRReview(context.Context, registry.GitHubLink, int, PRReviewInput, string) (GitHubPRReview, error) {
	return GitHubPRReview{}, ErrDisabled
}

// CreatePRReview on a local mirror records nothing on disk: it answers as
// GitHub would, with a fresh review id, so the caller's projection write
// and the review page behave as they do against GitHub.
func (p *localProvider) CreatePRReview(_ context.Context, _ registry.GitHubLink, prNumber int, in PRReviewInput, _ string) (GitHubPRReview, error) {
	state := "APPROVED"
	if in.Event == PRReviewRequestChanges {
		state = "CHANGES_REQUESTED"
	}
	now := time.Now().UTC()
	return GitHubPRReview{
		ID:       localRepoID("pr-review", strconv.Itoa(prNumber)+"/"+strconv.FormatInt(now.UnixNano(), 10)),
		PRNumber: prNumber, State: state, Body: in.Body, AuthorLogin: "gitstack[bot]",
		CommitSHA: in.CommitID, SubmittedAt: now.Format(time.RFC3339),
	}, nil
}
