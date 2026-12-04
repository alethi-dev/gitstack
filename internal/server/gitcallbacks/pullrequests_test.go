package gitcallbacks

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// fakeAccounts is a GitHubAccounts over a fixed user list.
type fakeAccounts struct {
	users  []users.User
	err    error
	allHit int
}

func (f *fakeAccounts) ByGitHubID(ctx context.Context, id int64) (*users.User, bool, error) {
	if f.err != nil {
		return nil, false, f.err
	}
	for i := range f.users {
		if f.users[i].GitHubID == id {
			return &f.users[i], true, nil
		}
	}
	return nil, false, nil
}

func (f *fakeAccounts) All(ctx context.Context) ([]users.User, error) {
	f.allHit++
	return f.users, f.err
}

func TestRequestedReviewerAccounts(t *testing.T) {
	accounts := &fakeAccounts{users: []users.User{
		// Joel's handle is not his GitHub login: handles are fixed at
		// signup, and he has since renamed on GitHub.
		{ULID: "01JOEL", Handle: "joel", GitHubID: 1001, GitHubLogin: "grindlemire"},
		{ULID: "01DEV2", Handle: "dev2", GitHubID: 1002, GitHubLogin: "dev-two"},
		{ULID: "01GONE", Handle: "gone", GitHubID: 1003, GitHubLogin: "gone", Disabled: true},
		// Two accounts once saw the same login: a login-only match is
		// ambiguous and must not pick either.
		{ULID: "01OLD1", Handle: "old1", GitHubLogin: "recycled"},
		{ULID: "01OLD2", Handle: "old2", GitHubLogin: "recycled"},
		{ULID: "01DEVA", Handle: "deva", GitHubLogin: "DevAuth"},
	}}

	for _, tt := range []struct {
		name string
		in   []githubinbound.PRReviewer
		want []gitserver.PullRequestReviewer
	}{
		{
			name: "matched on the GitHub id whatever the login says",
			in:   []githubinbound.PRReviewer{{ID: 1001, Login: "joel"}},
			want: []gitserver.PullRequestReviewer{{ULID: "01JOEL", Handle: "joel"}},
		},
		{
			name: "an id with no account is skipped, never retried by login",
			in:   []githubinbound.PRReviewer{{ID: 9999, Login: "grindlemire"}},
			want: nil,
		},
		{
			name: "GitHub order kept, each account once",
			in: []githubinbound.PRReviewer{
				{ID: 1002, Login: "dev-two"}, {ID: 1001, Login: "grindlemire"}, {ID: 1002, Login: "dev-two"},
			},
			want: []gitserver.PullRequestReviewer{{ULID: "01DEV2", Handle: "dev2"}, {ULID: "01JOEL", Handle: "joel"}},
		},
		{
			name: "a disabled account is skipped",
			in:   []githubinbound.PRReviewer{{ID: 1003, Login: "gone"}},
			want: nil,
		},
		{
			name: "no id falls back to a unique login match, case-insensitively",
			in:   []githubinbound.PRReviewer{{Login: "devauth"}},
			want: []gitserver.PullRequestReviewer{{ULID: "01DEVA", Handle: "deva"}},
		},
		{
			name: "no id and an ambiguous login is skipped",
			in:   []githubinbound.PRReviewer{{Login: "recycled"}},
			want: nil,
		},
		{
			name: "no id and no login match is skipped",
			in:   []githubinbound.PRReviewer{{Login: "stranger"}},
			want: nil,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := requestedReviewerAccounts(context.Background(), accounts, tt.in)
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("got %+v; want %+v", got, tt.want)
			}
		})
	}
}

func TestRequestedReviewerAccountsReadsAllOnlyForLogins(t *testing.T) {
	accounts := &fakeAccounts{users: []users.User{{ULID: "01JOEL", Handle: "joel", GitHubID: 1001}}}
	if _, err := requestedReviewerAccounts(context.Background(), accounts, []githubinbound.PRReviewer{{ID: 1001}, {ID: 1002}}); err != nil {
		t.Fatal(err)
	}
	if accounts.allHit != 0 {
		t.Fatalf("All() read %d times for id-only reviewers; want 0", accounts.allHit)
	}
	if _, err := requestedReviewerAccounts(context.Background(), accounts, []githubinbound.PRReviewer{{Login: "a"}, {Login: "b"}}); err != nil {
		t.Fatal(err)
	}
	if accounts.allHit != 1 {
		t.Fatalf("All() read %d times for two login-only reviewers; want 1", accounts.allHit)
	}
}

// prProjection is a PRProjection over one PR row.
type prProjection struct{ pr githubinbound.PullRequest }

func (p *prProjection) GetPullRequest(_ context.Context, _, _ string, number int) (githubinbound.PullRequest, bool, error) {
	return p.pr, p.pr.Number == number, nil
}

func (p *prProjection) SetPullRequestReviewID(context.Context, string, string, int, string) error {
	return nil
}

func TestPullRequestFactsCarryReviewersAndAuthor(t *testing.T) {
	proj := &prProjection{pr: githubinbound.PullRequest{
		Number: 12, State: "open", AuthorLogin: "octocat",
		RequestedReviewers: []githubinbound.PRReviewer{{ID: 1001, Login: "grindlemire"}, {ID: 4242, Login: "outsider"}},
	}}
	cb := NewPullRequests(proj, nil)
	repo := repotest.RepoID("acme", "app")

	// No account lookup wired: no reviewers, author still carried.
	facts, ok, err := cb.PullRequest(context.Background(), repo, 12)
	if err != nil || !ok {
		t.Fatalf("PullRequest: ok=%v err=%v", ok, err)
	}
	if facts.AuthorLogin != "octocat" || len(facts.Reviewers) != 0 {
		t.Fatalf("facts = %+v; want author octocat and no reviewers", facts)
	}

	accounts := &fakeAccounts{users: []users.User{{ULID: "01JOEL", Handle: "joel", GitHubID: 1001}}}
	cb.SetAccounts(accounts)
	facts, _, err = cb.PullRequest(context.Background(), repo, 12)
	if err != nil {
		t.Fatal(err)
	}
	if want := []gitserver.PullRequestReviewer{{ULID: "01JOEL", Handle: "joel"}}; !slices.Equal(facts.Reviewers, want) {
		t.Fatalf("reviewers = %+v; want %+v", facts.Reviewers, want)
	}

	// A failed account read fails the call instead of dropping reviewers.
	accounts.err = errors.New("db down")
	if _, _, err := cb.PullRequest(context.Background(), repo, 12); err == nil {
		t.Fatal("PullRequest with a failing account read = nil error; want an error")
	}
}
