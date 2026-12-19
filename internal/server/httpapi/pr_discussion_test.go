package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
)

// submitComment posts one comment_created op, as gs review comment does.
func submitComment(t *testing.T, url, anchor string) *http.Response {
	t.Helper()
	body := `{"ops":[{"op":"comment_created","comment_id":"01JFZ0000000000000000000AA","body":"please rename","anchor":` + anchor + `}]}`
	return authedPost(t, url+"/api/v1/repos/root/site/reviews/R1/submit", body)
}

// reviewComments reads R1's comments as gs does, with or without the pull
// request's discussion.
func reviewComments(t *testing.T, url string, withPR bool) []struct {
	CommentID string `json:"comment_id"`
	ParentID  string `json:"parent_id"`
	Body      string `json:"body"`
	Author    struct {
		Handle string `json:"handle"`
	} `json:"author"`
} {
	t.Helper()
	u := url + "/api/v1/repos/root/site/reviews/R1"
	if withPR {
		u += "?pr_comments=1"
	}
	res := authedGetWithETag(t, u, "")
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET R1: %d", res.StatusCode)
	}
	var agg struct {
		Comments []struct {
			CommentID string `json:"comment_id"`
			ParentID  string `json:"parent_id"`
			Body      string `json:"body"`
			Author    struct {
				Handle string `json:"handle"`
			} `json:"author"`
		} `json:"comments"`
	}
	if err := json.NewDecoder(res.Body).Decode(&agg); err != nil {
		t.Fatal(err)
	}
	return agg.Comments
}

// A comment gs sends to a review that mirrors a pull request goes to the
// pull request on GitHub, never into the review's own comments.
func TestSubmitCommentOnPRSyncedReviewPostsToGitHub(t *testing.T) {
	t.Parallel()
	f := newPRCLAFixture(t, "")

	res := submitComment(t, f.ts.URL, `{"kind":"review"}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d (%s); want 200", res.StatusCode, errCode(t, res))
	}
	var out struct {
		PRComment struct {
			PRNumber int    `json:"pr_number"`
			Kind     string `json:"kind"`
		} `json:"pr_comment"`
	}
	_ = json.NewDecoder(res.Body).Decode(&out)
	if out.PRComment.PRNumber != 12 || out.PRComment.Kind != "comment" {
		t.Errorf("pr_comment = %+v", out.PRComment)
	}
	if f.wb.lastPRCommentBody != "please rename" {
		t.Errorf("GitHub got %q", f.wb.lastPRCommentBody)
	}
	if got := reviewComments(t, f.ts.URL, false); len(got) != 0 {
		t.Errorf("review kept a comment of its own: %+v", got)
	}
}

func TestSubmitLineCommentOnPRSyncedReviewIsInline(t *testing.T) {
	t.Parallel()
	f := newPRCLAFixture(t, "")

	res := submitComment(t, f.ts.URL, `{"kind":"line","commit_sha":"`+f.head+`","file":"feature.txt","start_line":1,"end_line":1}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("new side status = %d (%s)", res.StatusCode, errCode(t, res))
	}
	if in := f.wb.lastInline; in.commit != f.head || in.path != "feature.txt" || in.line != 1 || in.side != "RIGHT" {
		t.Errorf("new side inline = %+v", in)
	}

	// An old-side line counts in the base GitHub shows for the PR's head.
	res = submitComment(t, f.ts.URL, `{"kind":"line","commit_sha":"0123456789012345678901234567890123456789","file":"README.md","start_line":1,"end_line":1,"side":"old"}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("old side status = %d (%s)", res.StatusCode, errCode(t, res))
	}
	if in := f.wb.lastInline; in.commit != f.head || in.side != "LEFT" || in.path != "README.md" {
		t.Errorf("old side inline = %+v", in)
	}
}

func TestSubmitOnPRSyncedReviewRefusesWhatGitHubCannotHold(t *testing.T) {
	t.Parallel()
	f := newPRCLAFixture(t, "")
	cases := map[string]string{
		"range":            `{"ops":[{"op":"comment_created","body":"x","anchor":{"kind":"range","commit_sha":"` + f.head + `","file":"feature.txt","start_line":1,"end_line":2}}]}`,
		"file":             `{"ops":[{"op":"comment_created","body":"x","anchor":{"kind":"file","commit_sha":"` + f.head + `","file":"feature.txt"}}]}`,
		"with an approval": `{"verdict":"lgtm","view_patchset":1,"ops":[{"op":"comment_created","body":"x","anchor":{"kind":"review"}}]}`,
		"two comments": `{"ops":[{"op":"comment_created","body":"x","anchor":{"kind":"review"}},` +
			`{"op":"comment_created","body":"y","anchor":{"kind":"review"}}]}`,
	}
	for name, body := range cases {
		res := authedPost(t, f.ts.URL+"/api/v1/repos/root/site/reviews/R1/submit", body)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status = %d; want 400", name, res.StatusCode)
		}
		if code := errCode(t, res); code != "pr_comment_unsupported" {
			t.Errorf("%s: code = %q", name, code)
		}
	}
	if f.wb.lastPRCommentBody != "" || f.wb.lastReviewCommentBody != "" {
		t.Errorf("GitHub was written to: %q %q", f.wb.lastPRCommentBody, f.wb.lastReviewCommentBody)
	}
	if got := reviewComments(t, f.ts.URL, false); len(got) != 0 {
		t.Errorf("review kept a comment of its own: %+v", got)
	}
}

// An approval alone still records the LGTM on the review, as before.
func TestSubmitVerdictOnPRSyncedReviewStaysNative(t *testing.T) {
	t.Parallel()
	f := newPRCLAFixture(t, "")
	res := authedPost(t, f.ts.URL+"/api/v1/repos/root/site/reviews/R1/submit", `{"verdict":"lgtm","view_patchset":1}`)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d (%s); want 200", res.StatusCode, errCode(t, res))
	}
	if f.wb.lastReview.Event != "" {
		t.Errorf("a bare approval went to GitHub: %+v", f.wb.lastReview)
	}
}

// gs asks for the pull request's discussion with ?pr_comments=1; the
// review page, which shows it from its own endpoint, does not get it twice.
func TestReviewGetAddsPRDiscussionOnRequest(t *testing.T) {
	t.Parallel()
	f := newPRCLAFixture(t, "")
	ctx := context.Background()
	if err := f.gstore.UpsertComment(ctx, githubinbound.IssueComment{
		Namespace: "root", Name: "site", GitHubID: 31, IssueNumber: 12, Body: "summary",
		AuthorLogin: "greptile", Origin: "github", CreatedAt: "2026-06-13T01:00:00Z", UpdatedAt: "2026-06-13T01:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []githubinbound.PRReviewComment{
		{GitHubID: 41, Body: "P2: ignore build/", AuthorLogin: "greptile", Path: ".gitignore", Line: 2, Side: "RIGHT", CreatedAt: "2026-06-13T02:00:00Z"},
		{GitHubID: 42, InReplyToID: 41, Body: "Valid, fixed", AuthorLogin: "eve-gh", Path: ".gitignore", Line: 2, Side: "RIGHT", CreatedAt: "2026-06-13T03:00:00Z"},
	} {
		c.Namespace, c.Name, c.PRNumber, c.Origin, c.UpdatedAt = "root", "site", 12, "github", c.CreatedAt
		if err := f.gstore.UpsertPRReviewComment(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.gstore.UpsertPRReview(ctx, githubinbound.PRReview{
		Namespace: "root", Name: "site", GitHubID: 51, PRNumber: 12, State: "changes_requested", Body: "see inline",
		AuthorLogin: "rootgh", SubmittedAt: "2026-06-13T04:00:00Z", UpdatedAt: "2026-06-13T04:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}

	if got := reviewComments(t, f.ts.URL, false); len(got) != 0 {
		t.Fatalf("without pr_comments: %+v", got)
	}
	got := reviewComments(t, f.ts.URL, true)
	var ids, bodies []string
	for _, c := range got {
		ids = append(ids, c.CommentID)
		bodies = append(bodies, c.Body)
	}
	if strings.Join(ids, " ") != "gh-conv-31 gh-rc-41 gh-rc-42 gh-rev-51" {
		t.Fatalf("ids = %v", ids)
	}
	if got[2].ParentID != "gh-rc-41" || got[0].Author.Handle != "greptile" {
		t.Errorf("comments = %+v", got)
	}
	if bodies[3] != "[changes requested] see inline" {
		t.Errorf("review body = %q", bodies[3])
	}

	// The ETag covers the discussion: a new GitHub comment changes it.
	first := authedGetWithETag(t, f.ts.URL+"/api/v1/repos/root/site/reviews/R1?pr_comments=1", "")
	etag := first.Header.Get("ETag")
	first.Body.Close()
	if err := f.gstore.UpsertComment(ctx, githubinbound.IssueComment{
		Namespace: "root", Name: "site", GitHubID: 32, IssueNumber: 12, Body: "thanks",
		AuthorLogin: "root", Origin: "github", CreatedAt: "2026-06-13T05:00:00Z", UpdatedAt: "2026-06-13T05:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	again := authedGetWithETag(t, f.ts.URL+"/api/v1/repos/root/site/reviews/R1?pr_comments=1", etag)
	again.Body.Close()
	if again.StatusCode != http.StatusOK {
		t.Errorf("after a new GitHub comment: status = %d; want 200", again.StatusCode)
	}
}
