package githubissues_test

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/githubissues"
	"github.com/alethi-dev/gitstack/internal/server/connect/trackertest"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

// fakeGitHub is GitHub's issue API as the write-back calls it: it answers
// each comment and state change as GitHub would, and fails every call
// while down is set.
type fakeGitHub struct {
	mu   sync.Mutex
	next int64
	down error
	// writes counts the calls that reached it.
	writes int
}

func (f *fakeGitHub) call() (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down != nil {
		return 0, f.down
	}
	f.writes++
	f.next++
	return f.next, nil
}

func (f *fakeGitHub) CreateIssueComment(_ context.Context, _ registry.GitHubLink, n int, body, _ string) (githubapp.GitHubIssueComment, error) {
	id, err := f.call()
	return githubapp.GitHubIssueComment{ID: id, IssueNumber: n, Body: body, AuthorLogin: "gitstack[bot]"}, err
}

func (f *fakeGitHub) SetIssueState(_ context.Context, _ registry.GitHubLink, n int, state, reason, _ string) (githubapp.GitHubIssue, error) {
	_, err := f.call()
	return githubapp.GitHubIssue{Number: n, State: state, StateReason: reason}, err
}

func (f *fakeGitHub) CreateIssue(_ context.Context, _ registry.GitHubLink, title, body string, _ []string, _ string) (githubapp.GitHubIssue, error) {
	id, err := f.call()
	return githubapp.GitHubIssue{Number: int(1000 + id), ID: 1000 + id, Title: title, Body: body, State: "open",
		CreatedAt: "2026-11-24T00:00:00Z", UpdatedAt: "2026-11-24T00:00:00Z"}, err
}

func (f *fakeGitHub) CreatePRComment(context.Context, registry.GitHubLink, int, string, string) (githubapp.GitHubIssueComment, error) {
	return githubapp.GitHubIssueComment{}, errors.New("not issues")
}
func (f *fakeGitHub) MergePR(context.Context, registry.GitHubLink, int, string, string, string, string, string) (string, error) {
	return "", errors.New("not issues")
}
func (f *fakeGitHub) ClosePR(context.Context, registry.GitHubLink, int, string) (githubapp.GitHubPullRequest, error) {
	return githubapp.GitHubPullRequest{}, errors.New("not issues")
}
func (f *fakeGitHub) CreatePRReviewCommentReply(context.Context, registry.GitHubLink, int, int64, string, string) (githubapp.GitHubPRReviewComment, error) {
	return githubapp.GitHubPRReviewComment{}, errors.New("not issues")
}
func (f *fakeGitHub) CreatePRReviewComment(context.Context, registry.GitHubLink, int, string, string, string, int, string, string) (githubapp.GitHubPRReviewComment, error) {
	return githubapp.GitHubPRReviewComment{}, errors.New("not issues")
}
func (f *fakeGitHub) CreatePRReview(context.Context, registry.GitHubLink, int, githubapp.PRReviewInput, string) (githubapp.GitHubPRReview, error) {
	return githubapp.GitHubPRReview{}, errors.New("not issues")
}

// service is the fake service the suite drives: the projection, filled as
// GitHub's webhooks fill it.
type service struct {
	store *githubinbound.PostgresStore
	n     int
	at    time.Time
}

func (s *service) Add(t *testing.T, title string, state connect.State) string {
	t.Helper()
	s.n++
	s.at = s.at.Add(time.Minute)
	iss := githubinbound.Issue{Namespace: "acme", Name: "site", Number: s.n, GitHubID: int64(s.n), Title: title, State: string(state),
		AuthorLogin: "octo", CreatedAt: s.at.Format(time.RFC3339), UpdatedAt: s.at.Format(time.RFC3339)}
	if state == connect.StateClosed {
		iss.StateReason, iss.ClosedAt = "completed", iss.UpdatedAt
	}
	if err := s.store.UpsertIssue(context.Background(), iss); err != nil {
		t.Fatal(err)
	}
	return strconv.Itoa(s.n)
}

func (s *service) issue(t *testing.T, key string) githubinbound.Issue {
	t.Helper()
	n, _ := strconv.Atoi(key)
	iss, ok, err := s.store.GetIssue(context.Background(), "acme", "site", n)
	if err != nil || !ok {
		t.Fatalf("issue %s: %v, %v", key, ok, err)
	}
	return iss
}

func (s *service) State(t *testing.T, key string) connect.State {
	return connect.State(s.issue(t, key).State)
}

func (s *service) Comments(t *testing.T, key string) int {
	t.Helper()
	n, _ := strconv.Atoi(key)
	c, err := s.store.ListComments(context.Background(), "acme", "site", n)
	if err != nil {
		t.Fatal(err)
	}
	return len(c)
}

type fixture struct {
	trackertest.Fixture
	gh  *fakeGitHub
	svc *service
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	sqlDB := dbtest.Open(t)
	rec := registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site",
		GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 1, InstallationID: 2}}
	if err := db.New(sqlDB).InsertRepo(context.Background(), db.InsertRepoParams{
		ID: rec.ID, Namespace: "acme", Name: "site", OwnerULID: "01OWNER", CreatedAt: "t", Visibility: "public", DefaultBranch: "main",
	}); err != nil {
		t.Fatal(err)
	}
	store := githubinbound.NewPostgresStore(sqlDB)
	gh := &fakeGitHub{}
	svc := &service{store: store, at: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
	return fixture{
		Fixture: trackertest.Fixture{
			Tracker:  githubissues.Tracker{Issues: store, Write: githubinbound.NewWriteBack(gh, store)},
			In:       connect.Integration{ID: "01TRACKER", Kind: githubissues.Kind, Repo: rec},
			Service:  svc,
			Missing:  "999",
			GoodKeys: []string{"1", "12", "4096"},
			BadKeys:  []string{"", "0", "-3", "012", "#12", "12a", "ENG-12", " 12"},
		},
		gh: gh, svc: svc,
	}
}

func TestConformance(t *testing.T) {
	trackertest.Run(t, func(t *testing.T) trackertest.Fixture { return newFixture(t).Fixture })
}

// A close whose comment reached GitHub but whose state change failed is
// retried without posting the back-reference twice.
func TestCloseRetryPostsOneBackReference(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	key := f.svc.Add(t, "flaky", connect.StateOpen)
	done := connect.Done{Branch: "fix", Landed: []connect.LandedReview{{ReviewID: "R1", CommitSHA: "0123456789"}}, By: connect.Actor{Handle: "alice"}}
	// The comment lands; the state change does not.
	wb := githubinbound.NewWriteBack(f.gh, f.svc.store)
	n, _ := strconv.Atoi(key)
	if err := wb.Comment(ctx, f.In.Repo, n, done.BackReference(), connect.Actor{}); err != nil {
		t.Fatal(err)
	}
	f.gh.down = errors.New("status 502")
	if err := f.Tracker.Close(ctx, f.In, key, done); err == nil {
		t.Fatal("Close while GitHub is down succeeded")
	}
	f.gh.down = nil
	if err := f.Tracker.Close(ctx, f.In, key, done); err != nil {
		t.Fatal(err)
	}
	if c := f.svc.Comments(t, key); c != 1 {
		t.Fatalf("comments = %d, want the one back-reference", c)
	}
	if st := f.svc.State(t, key); st != connect.StateClosed {
		t.Fatalf("state = %q", st)
	}
	if iss := f.svc.issue(t, key); iss.StateReason != connect.ReasonCompleted {
		t.Fatalf("close reason = %q", iss.StateReason)
	}
}

// A repo whose link was removed keeps its tracker row, whose writes are
// refused as broken; reading still works.
func TestUnlinkedRepoRefusesWrites(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	key := f.svc.Add(t, "old", connect.StateOpen)
	in := f.In
	in.Repo.GitHubLink = registry.GitHubLink{}
	var ce *connect.Error
	if err := f.Tracker.Close(ctx, in, key, connect.Done{Branch: "fix"}); !errors.As(err, &ce) || !ce.Broken {
		t.Fatalf("Close on an unlinked repo = %v, want a broken refusal", err)
	}
	if err := f.Tracker.(connect.Pages).Comment(ctx, in, key, "hi", connect.Actor{}); !errors.As(err, &ce) {
		t.Fatalf("Comment on an unlinked repo = %v", err)
	}
	if got, err := f.Tracker.Lookup(ctx, in, []string{key}); err != nil || got[key].Title != "old" {
		t.Fatalf("Lookup on an unlinked repo = %+v, %v", got, err)
	}
	if f.gh.writes != 0 {
		t.Fatalf("GitHub saw %d writes", f.gh.writes)
	}
}
