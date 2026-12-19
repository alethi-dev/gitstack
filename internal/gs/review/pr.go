package review

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/render"
)

// A review that mirrors a GitHub pull request keeps its discussion on
// GitHub: the server lists it among the review's comments with GitHub ids
// under prThreadPrefix (gh-conv-, gh-rc-, gh-rev-), and gs sends comments,
// replies, approvals and change requests on it to the pull request.

// prOrigin is a review's origin when it mirrors a GitHub pull request.
const prOrigin = "github-pr"

// prThreadPrefix starts the id of every comment of a pull request's
// discussion; a review's own comment ids are ULIDs.
const prThreadPrefix = "gh-"

// prInlinePrefix starts the id of an inline comment on the pull request's
// diff, the only kind of GitHub comment with threads.
const prInlinePrefix = "gh-rc-"

// isPRThread reports whether a thread id names a comment of a pull
// request's discussion.
func isPRThread(id string) bool { return strings.HasPrefix(id, prThreadPrefix) }

// isPR reports whether the review mirrors a GitHub pull request.
func (a *aggregateView) isPR() bool { return a.Origin == prOrigin }

// prName is the pull request a PR-synced review mirrors, for a message.
func (a *aggregateView) prName() string {
	if a.OriginRef == "" {
		return "its GitHub pull request"
	}
	return "GitHub pull request #" + render.SafeLine(a.OriginRef)
}

// withGitHubAuthNext adds where to connect GitHub to an error the server
// refused because GitStack cannot act on GitHub as the caller.
func withGitHubAuthNext(c *client, err error) error {
	var apiErr *apiResponseError
	if !errors.As(err, &apiErr) || apiErr.authURL == "" {
		return err
	}
	return fmt.Errorf("%w\nnext: open %s%s in a browser, then run this again", err, strings.TrimRight(c.cfg.Server, "/"), apiErr.authURL)
}

// runRequestChanges asks for changes on the pull request a PR-synced
// review mirrors, with opts.Message as the review's text, and withdraws
// the caller's LGTM on the review. A review of GitStack's own has no
// change requests: its threads say what to change.
func runRequestChanges(ctx context.Context, c *client, opts Options) error {
	if strings.TrimSpace(opts.Message) == "" {
		return fmt.Errorf("say what needs to change with -m: GitHub needs a comment to request changes")
	}
	agg, err := fetchAggregate(ctx, c, opts)
	if err != nil {
		return err
	}
	if !agg.isPR() {
		return fmt.Errorf("%s is not a pull request: say what to change with gs review comment, and withdraw an approval with gs review unapprove", opts.ReviewID)
	}
	if _, err := postPRReview(ctx, c, opts, agg, "REQUEST_CHANGES", opts.Message); err != nil {
		return err
	}
	fmt.Fprintf(opts.Stdout, "requested changes on %s (%s)\n", opts.ReviewID, agg.prName())
	return nil
}

// runPRApprove approves the pull request a PR-synced review mirrors, at
// its latest commits, which also gives the caller's LGTM on the review:
// GitHub's approvals do not count toward landing.
func runPRApprove(ctx context.Context, c *client, opts Options, agg *aggregateView) error {
	if n := len(agg.Patchsets); opts.Patchset > 0 && n > 0 && opts.Patchset != agg.Patchsets[n-1].Num {
		return fmt.Errorf("--patchset %d: %s is approved on GitHub at the pull request's latest commits (patchset %d)", opts.Patchset, opts.ReviewID, agg.Patchsets[n-1].Num)
	}
	lgtmErr, err := postPRReview(ctx, c, opts, agg, "APPROVE", "")
	if err != nil {
		return err
	}
	fmt.Fprintf(opts.Stdout, "approved %s (%s)\n", opts.ReviewID, agg.prName())
	if lgtmErr != "" {
		fmt.Fprintf(os.Stderr, "warning: %s\n", render.SafeLine(lgtmErr))
	}
	return nil
}

// postPRReview submits a review of the pull request agg mirrors at its
// latest patchset's tip. It answers the server's lgtm_error: GitHub has
// the review, but GitStack could not change the caller's LGTM.
func postPRReview(ctx context.Context, c *client, opts Options, agg *aggregateView, event, body string) (string, error) {
	commit := ""
	if n := len(agg.Patchsets); n > 0 {
		commit = agg.Patchsets[n-1].TipSHA
	}
	var out struct {
		LGTMError string `json:"lgtm_error"`
	}
	req := map[string]any{"event": event, "body": body, "commit_id": commit}
	if err := c.do(ctx, "POST", "/repos/"+opts.RepoName+"/reviews/"+opts.ReviewID+"/pr/review", req, &out); err != nil {
		return "", withGitHubAuthNext(c, err)
	}
	return out.LGTMError, nil
}

// runPRReply replies in a thread of a pull request's discussion. GitHub
// threads only its inline comments; its conversation is one flat list, so
// a reply to a conversation comment or a review is a new comment there.
func runPRReply(ctx context.Context, c *client, opts Options) error {
	base := "/repos/" + opts.RepoName + "/reviews/" + opts.ReviewID + "/pr/"
	if strings.HasPrefix(opts.ThreadID, prInlinePrefix) {
		body := map[string]any{"root_id": opts.ThreadID, "body": opts.Message}
		if err := c.do(ctx, "POST", base+"reply", body, nil); err != nil {
			return withGitHubAuthNext(c, err)
		}
		fmt.Fprintf(opts.Stdout, "replied on %s on GitHub\n", render.SafeLine(opts.ThreadID))
		return nil
	}
	if err := c.do(ctx, "POST", base+"comment", map[string]any{"body": opts.Message}, nil); err != nil {
		return withGitHubAuthNext(c, err)
	}
	fmt.Fprintf(opts.Stdout, "commented on the pull request's conversation on GitHub, which has no threads\n")
	return nil
}
