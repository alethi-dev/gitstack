package githubinbound

import "testing"

const issuesOpenedPayload = `{
  "action":"opened",
  "issue":{"number":7,"id":1001,"title":"Bug","body":"boom","state":"open",
    "user":{"login":"octocat","avatar_url":"https://a/u"},
    "labels":[{"name":"bug","color":"d73a4a"}],"comments":0,
    "html_url":"https://github.com/acme/site/issues/7",
    "created_at":"2026-06-13T01:00:00Z","updated_at":"2026-06-13T01:00:00Z"},
  "repository":{"id":4242,"name":"site","owner":{"login":"acme"}},
  "installation":{"id":9}
}`

func TestParseIssueEvent(t *testing.T) {
	repoID, issue, err := parseIssueEvent([]byte(issuesOpenedPayload))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if repoID != 4242 {
		t.Fatalf("repoID=%d", repoID)
	}
	if issue.Number != 7 || issue.State != "open" || issue.Title != "Bug" {
		t.Fatalf("issue=%+v", issue)
	}
	if len(issue.Labels) != 1 || issue.Labels[0] != (Label{Name: "bug", Color: "d73a4a"}) {
		t.Fatalf("labels=%+v", issue.Labels)
	}
}

func TestParseIssueEventDeleted(t *testing.T) {
	payload := `{"action":"deleted","issue":{"number":7,"updated_at":"2026-06-13T03:00:00Z"},"repository":{"id":4242}}`
	_, issue, err := parseIssueEvent([]byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	if !issue.Deleted {
		t.Fatalf("expected deleted=true")
	}
}

func TestParseIssueCommentEvent(t *testing.T) {
	prComment := `{"action":"created","issue":{"number":8,"pull_request":{"url":"https://api.github.com/repos/acme/site/pulls/8"}},"comment":{"id":99,"body":"hi"},"repository":{"id":4242}}`
	_, c, err := parseIssueCommentEvent([]byte(prComment))
	if err != nil {
		t.Fatal(err)
	}
	if c.IssueNumber != 8 || c.GitHubID != 99 {
		t.Fatalf("PR comment mismapped: %+v", c)
	}
	issueComment := `{"action":"created","issue":{"number":7},"comment":{"id":100,"body":"yo"},"repository":{"id":4242}}`
	_, c, err = parseIssueCommentEvent([]byte(issueComment))
	if err != nil {
		t.Fatal(err)
	}
	if c.IssueNumber != 7 || c.GitHubID != 100 {
		t.Fatalf("comment mismapped: %+v", c)
	}
}

const prOpenedPayload = `{
  "action":"opened",
  "pull_request":{"number":12,"id":9001,"title":"Add widget","body":"x","state":"open","draft":false,
    "merged":false,
    "user":{"login":"octocat","id":583231,"avatar_url":"https://a/u"},
    "labels":[{"name":"feature"}],
    "head":{"ref":"feature/widget","sha":"abc123","repo":{"full_name":"fork/site"}},
    "base":{"ref":"main","sha":"def456"},
    "comments":1,"review_comments":0,
    "html_url":"https://github.com/acme/site/pull/12",
    "created_at":"2026-06-13T01:00:00Z","updated_at":"2026-06-13T01:00:00Z"},
  "repository":{"id":4242},"installation":{"id":9}
}`

func TestParsePullRequestEvent(t *testing.T) {
	repoID, pr, err := parsePullRequestEvent([]byte(prOpenedPayload))
	if err != nil || repoID != 4242 {
		t.Fatalf("repoID=%d err=%v", repoID, err)
	}
	if pr.Number != 12 || pr.HeadSHA != "abc123" || pr.BaseRef != "main" || pr.HeadRepoFullName != "fork/site" {
		t.Fatalf("pr=%+v", pr)
	}
	if pr.HeadRef != "feature/widget" || pr.BaseSHA != "def456" || pr.GitHubID != 9001 {
		t.Fatalf("pr=%+v", pr)
	}
	if pr.CommentsCount != 1 || pr.Title != "Add widget" || pr.AuthorLogin != "octocat" || pr.AuthorID != 583231 {
		t.Fatalf("pr=%+v", pr)
	}
	if len(pr.Labels) != 1 || pr.Labels[0] != "feature" {
		t.Fatalf("labels=%+v", pr.Labels)
	}
}

func TestParsePullRequestEventRequestedReviewers(t *testing.T) {
	// review_requested is an ordinary pull_request action; the PR object
	// carries the full current list. Teams are ignored.
	payload := `{"action":"review_requested",
	  "requested_reviewer":{"login":"hubot","id":2},
	  "pull_request":{"number":12,"state":"open","updated_at":"2026-06-13T02:00:00Z",
	    "requested_reviewers":[{"login":"octocat","id":583231},{"login":"hubot","id":2}],
	    "requested_teams":[{"slug":"core","id":77}]},
	  "repository":{"id":4242}}`
	_, pr, err := parsePullRequestEvent([]byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	want := []PRReviewer{{ID: 583231, Login: "octocat"}, {ID: 2, Login: "hubot"}}
	if len(pr.RequestedReviewers) != len(want) {
		t.Fatalf("requested reviewers = %+v; want %+v", pr.RequestedReviewers, want)
	}
	for i := range want {
		if pr.RequestedReviewers[i] != want[i] {
			t.Fatalf("requested reviewers = %+v; want %+v", pr.RequestedReviewers, want)
		}
	}

	// review_request_removed carries the shrunken list; an empty list means
	// nobody is requested any more.
	removed := `{"action":"review_request_removed","pull_request":{"number":12,"state":"open","requested_reviewers":[]},"repository":{"id":4242}}`
	_, pr, err = parsePullRequestEvent([]byte(removed))
	if err != nil || len(pr.RequestedReviewers) != 0 {
		t.Fatalf("after removal: reviewers=%+v err=%v; want none", pr.RequestedReviewers, err)
	}

	// The opened fixture has no requested_reviewers field at all.
	_, pr, _ = parsePullRequestEvent([]byte(prOpenedPayload))
	if len(pr.RequestedReviewers) != 0 {
		t.Fatalf("opened fixture reviewers = %+v; want none", pr.RequestedReviewers)
	}
}

func TestParseReviewEventReviewers(t *testing.T) {
	// A submitted review takes its author off the PR's requested list.
	payload := `{"action":"submitted","review":{"id":7001,"state":"approved","user":{"login":"octocat","id":583231}},
	  "pull_request":{"number":12,"updated_at":"2026-06-13T04:00:00Z","requested_reviewers":[{"login":"hubot","id":2}]},
	  "repository":{"id":4242}}`
	got, updatedAt, ok := parseReviewEventReviewers([]byte(payload))
	if !ok || updatedAt != "2026-06-13T04:00:00Z" || len(got) != 1 || got[0] != (PRReviewer{ID: 2, Login: "hubot"}) {
		t.Fatalf("got %+v %q ok=%v; want [hubot 2] at 2026-06-13T04:00:00Z", got, updatedAt, ok)
	}

	empty := `{"action":"submitted","pull_request":{"number":12,"requested_reviewers":[]},"repository":{"id":4242}}`
	if got, _, ok := parseReviewEventReviewers([]byte(empty)); !ok || len(got) != 0 {
		t.Fatalf("empty list: got %+v ok=%v; want ok with none", got, ok)
	}

	// No field: not a statement that nobody is requested.
	absent := `{"action":"submitted","pull_request":{"number":12},"repository":{"id":4242}}`
	if _, _, ok := parseReviewEventReviewers([]byte(absent)); ok {
		t.Fatalf("absent field reported ok")
	}
}

func TestParsePullRequestEventMerged(t *testing.T) {
	payload := `{"action":"closed","pull_request":{"number":12,"merged":true,"state":"closed","merge_commit_sha":"m111","updated_at":"2026-06-13T05:00:00Z"},"repository":{"id":4242}}`
	_, pr, err := parsePullRequestEvent([]byte(payload))
	if err != nil || !pr.Merged || pr.State != "closed" {
		t.Fatalf("pr=%+v err=%v", pr, err)
	}
}

func TestParsePullRequestReviewEvent(t *testing.T) {
	payload := `{"action":"submitted","review":{"id":7001,"state":"approved","body":"lgtm","commit_id":"abc123","submitted_at":"2026-06-13T04:00:00Z","user":{"id":583231,"login":"octocat","avatar_url":"https://a/u"},"html_url":"https://github.com/acme/site/pull/12#review-7001"},"pull_request":{"number":12},"repository":{"id":4242}}`
	repoID, rev, err := parsePullRequestReviewEvent([]byte(payload))
	if err != nil || repoID != 4242 {
		t.Fatalf("repoID=%d err=%v", repoID, err)
	}
	if rev.GitHubID != 7001 || rev.State != "approved" || rev.PRNumber != 12 {
		t.Fatalf("rev=%+v", rev)
	}
	if rev.Body != "lgtm" || rev.CommitSHA != "abc123" || rev.AuthorLogin != "octocat" || rev.AuthorID != 583231 {
		t.Fatalf("rev=%+v", rev)
	}
	if rev.SubmittedAt != "2026-06-13T04:00:00Z" {
		t.Fatalf("rev=%+v", rev)
	}
}

func TestParsePullRequestReviewCommentEvent(t *testing.T) {
	payload := `{"action":"created","comment":{"id":8001,"pull_request_review_id":7001,"in_reply_to_id":0,"path":"main.go","line":42,"side":"RIGHT","commit_id":"abc123","diff_hunk":"@@ -1 +1 @@","body":"nit","user":{"login":"octocat","avatar_url":"https://a/u"},"html_url":"https://github.com/acme/site/pull/12#discussion_r8001","created_at":"2026-06-13T04:30:00Z","updated_at":"2026-06-13T04:30:00Z"},"pull_request":{"number":12},"repository":{"id":4242}}`
	repoID, c, err := parsePullRequestReviewCommentEvent([]byte(payload))
	if err != nil || repoID != 4242 {
		t.Fatalf("repoID=%d err=%v", repoID, err)
	}
	if c.GitHubID != 8001 || c.PRNumber != 12 || c.Path != "main.go" || c.Line != 42 {
		t.Fatalf("c=%+v", c)
	}
	if c.DiffHunk != "@@ -1 +1 @@" || c.Side != "RIGHT" || c.CommitSHA != "abc123" {
		t.Fatalf("c=%+v", c)
	}
	if c.ReviewGitHubID != 7001 || c.Body != "nit" || c.Origin != "github" {
		t.Fatalf("c=%+v", c)
	}
}
