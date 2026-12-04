package githubinbound_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

type fakeStore struct {
	issues           []githubinbound.Issue
	comments         []githubinbound.IssueComment
	checks           []githubinbound.Check
	pullRequests     []githubinbound.PullRequest
	prReviews        []githubinbound.PRReview
	prReviewComments []githubinbound.PRReviewComment
}

func (f *fakeStore) UpsertIssue(_ context.Context, in githubinbound.Issue) error {
	f.issues = append(f.issues, in)
	return nil
}
func (f *fakeStore) UpsertComment(_ context.Context, in githubinbound.IssueComment) error {
	f.comments = append(f.comments, in)
	return nil
}
func (f *fakeStore) UpsertCheck(_ context.Context, in githubinbound.Check) error {
	f.checks = append(f.checks, in)
	return nil
}
func (f *fakeStore) GetCheck(_ context.Context, ns, name, commitSHA, checkName string) (githubinbound.Check, bool, error) {
	// Last write wins, matching the real upsert's current-state semantics.
	for i := len(f.checks) - 1; i >= 0; i-- {
		c := f.checks[i]
		if c.Namespace == ns && c.Name == name && c.CommitSHA == commitSHA && c.CheckName == checkName {
			return c, true, nil
		}
	}
	return githubinbound.Check{}, false, nil
}
func (f *fakeStore) PruneChecksNotIn(_ context.Context, ns, name, commitSHA string, keepNames []string) error {
	keep := map[string]bool{}
	for _, n := range keepNames {
		keep[n] = true
	}
	kept := f.checks[:0]
	for _, c := range f.checks {
		if c.Namespace == ns && c.Name == name && c.CommitSHA == commitSHA && !keep[c.CheckName] {
			continue
		}
		kept = append(kept, c)
	}
	f.checks = kept
	return nil
}
func (f *fakeStore) MaxIssueUpdatedAt(context.Context, string, string) (string, error) {
	return "", nil
}
func (f *fakeStore) ListIssues(context.Context, string, string, githubinbound.IssueQuery) ([]githubinbound.Issue, error) {
	return nil, nil
}
func (f *fakeStore) GetIssue(context.Context, string, string, int) (githubinbound.Issue, bool, error) {
	return githubinbound.Issue{}, false, nil
}
func (f *fakeStore) ListComments(context.Context, string, string, int) ([]githubinbound.IssueComment, error) {
	return nil, nil
}
func (f *fakeStore) CountIssues(context.Context, string, string, githubinbound.IssueQuery) (githubinbound.IssueCounts, error) {
	return githubinbound.IssueCounts{}, nil
}
func (f *fakeStore) UpsertPullRequest(_ context.Context, in githubinbound.PullRequest) error {
	f.pullRequests = append(f.pullRequests, in)
	return nil
}
func (f *fakeStore) SetPullRequestReviewID(_ context.Context, ns, name string, number int, reviewID string) error {
	for i := range f.pullRequests {
		pr := &f.pullRequests[i]
		if pr.Namespace == ns && pr.Name == name && pr.Number == number {
			pr.ReviewID = reviewID
		}
	}
	return nil
}
func (f *fakeStore) SetPullRequestRequestedReviewers(_ context.Context, ns, name string, number int, reviewers []githubinbound.PRReviewer, updatedAt string) (bool, error) {
	for i := range f.pullRequests {
		pr := &f.pullRequests[i]
		if pr.Namespace == ns && pr.Name == name && pr.Number == number && updatedAt >= pr.UpdatedAt {
			if slices.Equal(pr.RequestedReviewers, reviewers) {
				return false, nil
			}
			pr.RequestedReviewers = slices.Clone(reviewers)
			return true, nil
		}
	}
	return false, nil
}
func (f *fakeStore) UpsertPRReview(_ context.Context, in githubinbound.PRReview) error {
	f.prReviews = append(f.prReviews, in)
	return nil
}
func (f *fakeStore) UpsertPRReviewComment(_ context.Context, in githubinbound.PRReviewComment) error {
	f.prReviewComments = append(f.prReviewComments, in)
	return nil
}
func (f *fakeStore) MaxPullRequestUpdatedAt(context.Context, string, string) (string, error) {
	latest := ""
	for _, pr := range f.pullRequests {
		if pr.UpdatedAt > latest {
			latest = pr.UpdatedAt
		}
	}
	return latest, nil
}
func (f *fakeStore) ListPullRequests(context.Context, string, string, string) ([]githubinbound.PullRequest, error) {
	return f.pullRequests, nil
}
func (f *fakeStore) GetPullRequest(_ context.Context, ns, name string, number int) (githubinbound.PullRequest, bool, error) {
	for _, pr := range f.pullRequests {
		if pr.Namespace == ns && pr.Name == name && pr.Number == number {
			return pr, true, nil
		}
	}
	return githubinbound.PullRequest{}, false, nil
}
func (f *fakeStore) GetPullRequestByReviewID(_ context.Context, ns, name, reviewID string) (githubinbound.PullRequest, bool, error) {
	for _, pr := range f.pullRequests {
		if pr.Namespace == ns && pr.Name == name && pr.ReviewID == reviewID {
			return pr, true, nil
		}
	}
	return githubinbound.PullRequest{}, false, nil
}
func (f *fakeStore) ListPRReviews(context.Context, string, string, int) ([]githubinbound.PRReview, error) {
	return f.prReviews, nil
}
func (f *fakeStore) ListPRReviewComments(context.Context, string, string, int) ([]githubinbound.PRReviewComment, error) {
	return f.prReviewComments, nil
}

func (f *fakeStore) PRQueueActivity(context.Context, string, string, int64, string) ([]githubinbound.PRQueueActivity, error) {
	return nil, nil
}

func sign(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestReceiverDispatchesIssue(t *testing.T) {
	store := &fakeStore{}
	resolve := func(_ context.Context, repoID, _ int64) (ns, name string, ok bool) {
		if repoID == 4242 {
			return "acme", "site", true
		}
		return "", "", false
	}
	r := githubinbound.NewReceiver("topsecret", store, resolve)

	body := `{"action":"opened","issue":{"number":7,"id":1001,"title":"Bug","state":"open","updated_at":"2026-06-13T01:00:00Z"},"repository":{"id":4242}}`
	status, err := r.Handle(context.Background(), "issues", []byte(body), sign("topsecret", body))
	if err != nil {
		t.Fatalf("handle: %v", err)
	}
	if status != 200 {
		t.Fatalf("status=%d", status)
	}
	if len(store.issues) != 1 || store.issues[0].Namespace != "acme" || store.issues[0].Number != 7 {
		t.Fatalf("issue not upserted: %+v", store.issues)
	}
}

func TestReceiverRejectsBadSignature(t *testing.T) {
	r := githubinbound.NewReceiver("topsecret", &fakeStore{}, func(context.Context, int64, int64) (string, string, bool) { return "", "", false })
	status, err := r.Handle(context.Background(), "issues", []byte(`{}`), "sha256=deadbeef")
	if err == nil {
		t.Fatalf("expected error on bad signature")
	}
	if status != 401 {
		t.Fatalf("status=%d, want 401", status)
	}
}

const prOpenedBody = `{"action":"opened","pull_request":{"number":12,"id":9001,"title":"Add widget","state":"open","head":{"ref":"feature/widget","sha":"abc123","repo":{"full_name":"fork/site"}},"base":{"ref":"main","sha":"def456"},"html_url":"https://github.com/acme/site/pull/12","updated_at":"2026-06-13T01:00:00Z"},"repository":{"id":4242},"installation":{"id":9}}`

func TestReceiverDispatchesPullRequest(t *testing.T) {
	store := &fakeStore{}
	resolve := func(_ context.Context, repoID, _ int64) (ns, name string, ok bool) {
		if repoID == 4242 {
			return "acme", "site", true
		}
		return "", "", false
	}
	var materialized []int
	r := githubinbound.NewReceiverWithMaterializer("topsecret", store, resolve,
		func(_ context.Context, ns, name string, number int, _ *gitserver.PullRequestPush) error {
			materialized = append(materialized, number)
			return nil
		})
	status, err := r.Handle(context.Background(), "pull_request", []byte(prOpenedBody), sign("topsecret", prOpenedBody))
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	if len(store.pullRequests) != 1 || store.pullRequests[0].Namespace != "acme" || store.pullRequests[0].Number != 12 {
		t.Fatalf("pr not upserted: %+v", store.pullRequests)
	}
	if len(materialized) != 1 || materialized[0] != 12 {
		t.Fatalf("pr not materialized: %v", materialized)
	}
}

// TestReceiverPassesThePush: a pull_request event that moves the head
// hands the materializer who sent it and how the head moved: "opened" with
// its first head, "synchronize" with the before and after heads. Any other
// action reports no push, so what it syncs has no pusher GitStack can name.
// pull_request webhook bodies for PR #12: opened by eve (77), a push by
// wes (501), and a reopen, which reports no push.
const (
	pushOpenedBody = `{"action":"opened","sender":{"login":"eve-gh","id":77,"type":"User"},` +
		`"pull_request":{"number":12,"state":"open","user":{"login":"eve-gh","id":77},"head":{"sha":"aaa1"},"base":{"ref":"main","sha":"bbb1"},"updated_at":"2026-06-13T01:00:00Z"},"repository":{"id":4242}}`
	pushSynchronizeBody = `{"action":"synchronize","before":"aaa1","after":"ccc1","sender":{"login":"wes-gh","id":501,"type":"User"},` +
		`"pull_request":{"number":12,"state":"open","user":{"login":"eve-gh","id":77},"head":{"sha":"ccc1"},"base":{"ref":"main","sha":"bbb1"},"updated_at":"2026-06-13T02:00:00Z"},"repository":{"id":4242}}`
	pushReopenedBody = `{"action":"reopened","sender":{"login":"wes-gh","id":501,"type":"User"},` +
		`"pull_request":{"number":12,"state":"open","user":{"login":"eve-gh","id":77},"head":{"sha":"ccc1"},"base":{"ref":"main","sha":"bbb1"},"updated_at":"2026-06-13T03:00:00Z"},"repository":{"id":4242}}`
)

func TestReceiverPassesThePush(t *testing.T) {
	resolve := func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true }
	for _, tt := range []struct {
		name, body string
		want       *gitserver.PullRequestPush
	}{
		{"opened", pushOpenedBody, &gitserver.PullRequestPush{SenderID: 77, Opened: true, After: "aaa1"}},
		{"synchronize", pushSynchronizeBody, &gitserver.PullRequestPush{SenderID: 501, Before: "aaa1", After: "ccc1"}},
		{"reopened", pushReopenedBody, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got []*gitserver.PullRequestPush
			r := githubinbound.NewReceiverWithMaterializer("topsecret", &fakeStore{}, resolve,
				func(_ context.Context, _, _ string, _ int, push *gitserver.PullRequestPush) error {
					got = append(got, push)
					return nil
				})
			if status, err := r.Handle(context.Background(), "pull_request", []byte(tt.body), sign("topsecret", tt.body)); err != nil || status != 200 {
				t.Fatalf("status=%d err=%v", status, err)
			}
			if len(got) != 1 || !reflect.DeepEqual(got[0], tt.want) {
				t.Fatalf("push = %+v; want %+v", got, tt.want)
			}
		})
	}
}

// TestReceiverRetriesAReportedPushWhoseMaterializeFails: the webhook for a
// push is the only record of who pushed it, so a materialize that fails on
// one is handed back to the queue to retry, and metered only once it
// lands. Any other pull_request event stays best-effort.
func TestReceiverRetriesAReportedPushWhoseMaterializeFails(t *testing.T) {
	resolve := func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true }
	recv := func(fail bool, metered *int) *githubinbound.Receiver {
		return githubinbound.NewReceiverWithMaterializer("topsecret", &fakeStore{}, resolve,
			func(context.Context, string, string, int, *gitserver.PullRequestPush) error {
				if fail {
					return errors.New("github fetch failed")
				}
				return nil
			}).WithApplied(func(string, string) { *metered++ })
	}
	ctx := context.Background()

	var metered int
	if _, err := recv(true, &metered).Process(ctx, "pull_request", []byte(pushSynchronizeBody)); err == nil {
		t.Fatal("synchronize: Process = nil; want the materialize error, so the queue retries")
	}
	if metered != 0 {
		t.Fatalf("synchronize: metered %d; want 0 for a delivery that did not land", metered)
	}

	metered = 0
	if status, err := recv(true, &metered).Process(ctx, "pull_request", []byte(pushReopenedBody)); err != nil || status != 200 {
		t.Fatalf("reopened: status=%d err=%v; want 200, nil", status, err)
	}
	if metered != 1 {
		t.Fatalf("reopened: metered %d; want 1", metered)
	}

	metered = 0
	if status, err := recv(false, &metered).Process(ctx, "pull_request", []byte(pushSynchronizeBody)); err != nil || status != 200 {
		t.Fatalf("synchronize retried: status=%d err=%v; want 200, nil", status, err)
	}
	if metered != 1 {
		t.Fatalf("synchronize retried: metered %d; want 1", metered)
	}
}

func TestReceiverRoutesPRCommentToConversation(t *testing.T) {
	store := &fakeStore{}
	resolve := func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true }
	r := githubinbound.NewReceiver("topsecret", store, resolve) // materializer nil
	// issue_comment payload WITH a non-null pull_request field on the issue object.
	body := `{"action":"created","issue":{"number":12,"pull_request":{"url":"x"}},"comment":{"id":555,"body":"hi","updated_at":"2026-06-13T03:00:00Z"},"repository":{"id":4242}}`
	status, err := r.Handle(context.Background(), "issue_comment", []byte(body), sign("topsecret", body))
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	// PREVIOUSLY this was dropped; now it must be stored as a PR conversation
	// comment via the shared UpsertComment path (gh_issue_comments keyed by number).
	if len(store.comments) != 1 || store.comments[0].IssueNumber != 12 || store.comments[0].Namespace != "acme" {
		t.Fatalf("pr comment not routed to conversation: %+v", store.comments)
	}
}

func TestReceiverDispatchesPRReview(t *testing.T) {
	store := &fakeStore{}
	resolve := func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true }
	r := githubinbound.NewReceiver("topsecret", store, resolve)
	body := `{"action":"submitted","review":{"id":7001,"state":"approved","commit_id":"abc123","submitted_at":"2026-06-13T04:00:00Z"},"pull_request":{"number":12},"repository":{"id":4242}}`
	status, err := r.Handle(context.Background(), "pull_request_review", []byte(body), sign("topsecret", body))
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	if len(store.prReviews) != 1 || store.prReviews[0].Namespace != "acme" || store.prReviews[0].GitHubID != 7001 || store.prReviews[0].PRNumber != 12 {
		t.Fatalf("pr review not upserted: %+v", store.prReviews)
	}
}

func TestReceiverPRReviewRefreshesRequestedReviewers(t *testing.T) {
	store := &fakeStore{}
	_ = store.UpsertPullRequest(context.Background(), githubinbound.PullRequest{
		Namespace: "acme", Name: "site", Number: 12, State: "open", UpdatedAt: "2026-06-13T01:00:00Z",
		RequestedReviewers: []githubinbound.PRReviewer{{ID: 583231, Login: "octocat"}, {ID: 2, Login: "hubot"}},
	})
	resolve := func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true }
	var materialized []int
	r := githubinbound.NewReceiverWithMaterializer("topsecret", store, resolve,
		func(_ context.Context, _, _ string, number int, push *gitserver.PullRequestPush) error {
			if push != nil {
				t.Errorf("a review event reported a push: %+v", push)
			}
			materialized = append(materialized, number)
			return nil
		})

	// octocat approves: GitHub drops them from the PR's requested list.
	body := `{"action":"submitted","review":{"id":7001,"state":"approved","user":{"login":"octocat","id":583231},"submitted_at":"2026-06-13T04:00:00Z"},` +
		`"pull_request":{"number":12,"updated_at":"2026-06-13T04:00:00Z","requested_reviewers":[{"login":"hubot","id":2}]},"repository":{"id":4242}}`
	status, err := r.Handle(context.Background(), "pull_request_review", []byte(body), sign("topsecret", body))
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	pr, _, _ := store.GetPullRequest(context.Background(), "acme", "site", 12)
	if len(pr.RequestedReviewers) != 1 || pr.RequestedReviewers[0].Login != "hubot" {
		t.Fatalf("requested reviewers = %+v; want [hubot]", pr.RequestedReviewers)
	}
	if len(materialized) != 1 || materialized[0] != 12 {
		t.Fatalf("materialized = %v; want [12]", materialized)
	}

	// A redelivery changes nothing and does not materialize again.
	if status, err := r.Handle(context.Background(), "pull_request_review", []byte(body), sign("topsecret", body)); err != nil || status != 200 {
		t.Fatalf("redelivery status=%d err=%v", status, err)
	}
	if len(materialized) != 1 {
		t.Fatalf("redelivery materialized again: %v", materialized)
	}
}

func TestReceiverDispatchesPRReviewComment(t *testing.T) {
	store := &fakeStore{}
	resolve := func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true }
	r := githubinbound.NewReceiver("topsecret", store, resolve)
	body := `{"action":"created","comment":{"id":8001,"path":"main.go","line":42,"diff_hunk":"@@","commit_id":"abc123","updated_at":"2026-06-13T04:30:00Z"},"pull_request":{"number":12},"repository":{"id":4242}}`
	status, err := r.Handle(context.Background(), "pull_request_review_comment", []byte(body), sign("topsecret", body))
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	if len(store.prReviewComments) != 1 || store.prReviewComments[0].Namespace != "acme" || store.prReviewComments[0].GitHubID != 8001 || store.prReviewComments[0].PRNumber != 12 {
		t.Fatalf("pr review comment not upserted: %+v", store.prReviewComments)
	}
}

func TestReceiverUnknownRepoAcks(t *testing.T) {
	store := &fakeStore{}
	r := githubinbound.NewReceiver("topsecret", store, func(context.Context, int64, int64) (string, string, bool) { return "", "", false })
	body := `{"action":"opened","issue":{"number":7},"repository":{"id":1}}`
	status, err := r.Handle(context.Background(), "issues", []byte(body), sign("topsecret", body))
	if err != nil || status != 200 {
		t.Fatalf("unknown repo should ack 200, got status=%d err=%v", status, err)
	}
	if len(store.issues) != 0 {
		t.Fatalf("should not upsert for unknown repo")
	}
}

func TestReceiverNotifiesReviewActivityOnComments(t *testing.T) {
	resolve := func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true }
	type hit struct {
		ns, name string
		number   int
	}
	cases := []struct {
		name  string
		event string
		body  string
		want  hit
	}{
		{
			name:  "pr conversation comment",
			event: "issue_comment",
			body:  `{"action":"created","issue":{"number":12,"pull_request":{"url":"x"}},"comment":{"id":555,"body":"hi","updated_at":"2026-06-13T03:00:00Z"},"repository":{"id":4242}}`,
			want:  hit{"acme", "site", 12},
		},
		{
			name:  "pr review",
			event: "pull_request_review",
			body:  `{"action":"submitted","review":{"id":7001,"state":"approved","commit_id":"abc123","submitted_at":"2026-06-13T04:00:00Z"},"pull_request":{"number":12},"repository":{"id":4242}}`,
			want:  hit{"acme", "site", 12},
		},
		{
			name:  "pr review comment",
			event: "pull_request_review_comment",
			body:  `{"action":"created","comment":{"id":8001,"path":"main.go","line":42,"diff_hunk":"@@","commit_id":"abc123","updated_at":"2026-06-13T04:30:00Z"},"pull_request":{"number":12},"repository":{"id":4242}}`,
			want:  hit{"acme", "site", 12},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got []hit
			r := githubinbound.NewReceiver("topsecret", &fakeStore{}, resolve).
				WithReviewActivity(func(_ context.Context, ns, name string, number int) {
					got = append(got, hit{ns, name, number})
				})
			status, err := r.Handle(context.Background(), tc.event, []byte(tc.body), sign("topsecret", tc.body))
			if err != nil || status != 200 {
				t.Fatalf("status=%d err=%v", status, err)
			}
			if len(got) != 1 || got[0] != tc.want {
				t.Fatalf("review activity = %+v; want one %+v", got, tc.want)
			}
		})
	}
}

func TestReceiverNoReviewActivityForNonComment(t *testing.T) {
	resolve := func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true }
	fired := 0
	r := githubinbound.NewReceiver("topsecret", &fakeStore{}, resolve).
		WithReviewActivity(func(context.Context, string, string, int) { fired++ })
	// A plain "issues" event is not a PR comment; the callback must not fire.
	body := `{"action":"opened","issue":{"number":7,"id":1001,"updated_at":"2026-06-13T01:00:00Z"},"repository":{"id":4242}}`
	if _, err := r.Handle(context.Background(), "issues", []byte(body), sign("topsecret", body)); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if fired != 0 {
		t.Fatalf("review activity fired %d times for non-comment event", fired)
	}
}

func TestReceiverReportsRepoStats(t *testing.T) {
	resolve := func(_ context.Context, repoID, _ int64) (string, string, bool) {
		if repoID == 4242 {
			return "acme", "site", true
		}
		return "", "", false
	}
	type report struct {
		ns, name string
		stats    githubapp.RepoStats
	}
	cases := []struct {
		name  string
		event string
		body  string
		want  []report
	}{
		{
			name:  "star event",
			event: "star",
			body:  `{"action":"created","repository":{"id":4242,"stargazers_count":11,"private":false}}`,
			want:  []report{{"acme", "site", githubapp.RepoStats{Stars: 11, Public: true}}},
		},
		{
			name:  "push to a private repo",
			event: "push",
			body:  `{"ref":"refs/heads/main","before":"a","after":"b","repository":{"id":4242,"stargazers_count":2,"private":true}}`,
			want:  []report{{"acme", "site", githubapp.RepoStats{Stars: 2, Public: false}}},
		},
		{
			name:  "payload without the counts",
			event: "issues",
			body:  `{"action":"opened","issue":{"number":7,"id":1001,"title":"Bug","state":"open"},"repository":{"id":4242}}`,
		},
		{
			name:  "unlinked repo",
			event: "star",
			body:  `{"action":"created","repository":{"id":9999,"stargazers_count":5,"private":false}}`,
		},
		{
			name:  "installation event",
			event: "installation",
			body:  `{"action":"created","installation":{"id":9}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got []report
			r := githubinbound.NewReceiver("topsecret", &fakeStore{}, resolve)
			r.WithRepoStats(func(_ context.Context, ns, name string, stats githubapp.RepoStats) {
				got = append(got, report{ns, name, stats})
			})
			status, err := r.Process(context.Background(), tc.event, []byte(tc.body))
			if err != nil || status != 200 {
				t.Fatalf("Process = %d, %v; want 200, nil", status, err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("repo stats reports = %+v; want %+v", got, tc.want)
			}
		})
	}
}
