package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

func TestGitHubProviderCreatePRReview(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/app/installations/9/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("a PR review must never mint the installation token")
	})
	var gotAuth string
	var got map[string]any
	mux.HandleFunc("/repos/acme/site/pulls/12/reviews", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("method = %s; want POST", r.Method)
		}
		gotAuth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatalf("body %q: %v", b, err)
		}
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"id":80,"state":"CHANGES_REQUESTED","body":"rename it",
			"user":{"id":42,"login":"joel","avatar_url":"https://a/j"},"commit_id":"abc123",
			"html_url":"https://github.com/acme/site/pull/12#pullrequestreview-80",
			"submitted_at":"2026-06-15T01:00:00Z"}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	p := newTestGHProvider(t, ts.URL)
	link := registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}
	rev, err := p.CreatePRReview(context.Background(), link, 12,
		PRReviewInput{Event: PRReviewRequestChanges, Body: "rename it", CommitID: "abc123"}, "user-tok")
	if err != nil {
		t.Fatalf("CreatePRReview: %v", err)
	}
	if gotAuth != "Bearer user-tok" {
		t.Fatalf("Authorization = %q; want the user's token", gotAuth)
	}
	if got["event"] != "REQUEST_CHANGES" || got["body"] != "rename it" || got["commit_id"] != "abc123" {
		t.Fatalf("request body = %v", got)
	}
	if rev.ID != 80 || rev.State != "CHANGES_REQUESTED" || rev.AuthorLogin != "joel" || rev.AuthorID != 42 ||
		rev.CommitSHA != "abc123" || rev.PRNumber != 12 || rev.SubmittedAt != "2026-06-15T01:00:00Z" {
		t.Fatalf("decoded review wrong: %+v", rev)
	}
}

// A bare approval sends no body and no commit_id: GitHub then reviews the
// PR's current head.
func TestGitHubProviderCreatePRReviewOmitsEmptyFields(t *testing.T) {
	mux := http.NewServeMux()
	var got map[string]any
	mux.HandleFunc("/repos/acme/site/pulls/12/reviews", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		_, _ = w.Write([]byte(`{"id":81,"state":"APPROVED","user":{"login":"joel"}}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	p := newTestGHProvider(t, ts.URL)
	link := registry.GitHubLink{Owner: "acme", Repo: "site", InstallationID: 9}
	if _, err := p.CreatePRReview(context.Background(), link, 12, PRReviewInput{Event: PRReviewApprove}, "user-tok"); err != nil {
		t.Fatalf("CreatePRReview: %v", err)
	}
	if len(got) != 1 || got["event"] != "APPROVE" {
		t.Fatalf("request body = %v; want only the event", got)
	}
}

func TestGitHubProviderCreatePRReviewNeedsUserToken(t *testing.T) {
	p := newTestGHProvider(t, "http://127.0.0.1:1")
	link := registry.GitHubLink{Owner: "acme", Repo: "site", InstallationID: 9}
	_, err := p.CreatePRReview(context.Background(), link, 12, PRReviewInput{Event: PRReviewApprove}, "")
	if !errors.Is(err, ErrUserAuthorizationRequired) {
		t.Fatalf("err = %v; want ErrUserAuthorizationRequired (never the app's token)", err)
	}
}

func TestGitHubProviderCreatePRReviewErrors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   error
		inMsg  string
	}{
		{"own pull request", 422,
			`{"message":"Unprocessable Entity","errors":["Can not approve your own pull request"]}`,
			ErrPRReviewOwnPR, "Can not approve your own pull request"},
		{"other 422", 422,
			`{"message":"Unprocessable Entity","errors":[{"message":"Commit not found"}]}`,
			ErrPRReviewRejected, "Commit not found"},
		{"forbidden", 403, `{"message":"Resource not accessible by integration"}`,
			ErrPRReviewForbidden, "Resource not accessible by integration"},
		{"not found", 404, `{"message":"Not Found"}`, ErrPRReviewForbidden, "Not Found"},
		{"expired token", 401, `{"message":"Bad credentials"}`, ErrUserAuthorizationRequired, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/repos/acme/site/pulls/12/reviews", func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			})
			ts := httptest.NewServer(mux)
			defer ts.Close()
			p := newTestGHProvider(t, ts.URL)
			link := registry.GitHubLink{Owner: "acme", Repo: "site", InstallationID: 9}
			_, err := p.CreatePRReview(context.Background(), link, 12, PRReviewInput{Event: PRReviewApprove}, "user-tok")
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v; want %v", err, c.want)
			}
			if c.inMsg != "" && !strings.Contains(err.Error(), c.inMsg) {
				t.Fatalf("err = %q; want GitHub's words %q in it", err, c.inMsg)
			}
		})
	}
}

func TestLocalProviderCreatePRReview(t *testing.T) {
	p := &localProvider{}
	a, err := p.CreatePRReview(context.Background(), registry.GitHubLink{}, 3,
		PRReviewInput{Event: PRReviewRequestChanges, Body: "no", CommitID: "c1"}, "local")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := p.CreatePRReview(context.Background(), registry.GitHubLink{}, 3, PRReviewInput{Event: PRReviewApprove}, "local")
	if a.State != "CHANGES_REQUESTED" || b.State != "APPROVED" || a.CommitSHA != "c1" || a.SubmittedAt == "" {
		t.Fatalf("local reviews = %+v, %+v", a, b)
	}
	if a.ID == 0 || a.ID == b.ID {
		t.Fatalf("local review ids %d, %d; want distinct ids like GitHub's", a.ID, b.ID)
	}
}
