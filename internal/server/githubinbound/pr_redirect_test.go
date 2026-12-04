package githubinbound_test

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// A newly opened or reopened pull request is offered to the redirect
// (which closes it and points its author at lanes); one the redirect took
// is never materialized into a review. Other actions, and PRs the redirect
// declines, materialize as before.
func TestReceiverRedirectsNewPullRequests(t *testing.T) {
	resolve := func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true }
	for _, tc := range []struct {
		action      string
		take        bool
		redirected  bool
		materialize bool
	}{
		{"opened", true, true, false},
		{"reopened", true, true, false},
		{"opened", false, true, true},
		{"synchronize", true, false, true},
		{"closed", true, false, true},
	} {
		var redirected, materialized bool
		r := githubinbound.NewReceiverWithMaterializer("topsecret", &fakeStore{}, resolve,
			func(context.Context, string, string, int, *gitserver.PullRequestPush) error {
				materialized = true
				return nil
			})
		r.WithPRRedirect(func(_ context.Context, ns, name string, pr githubinbound.PullRequest) bool {
			redirected = true
			if ns != "acme" || name != "site" || pr.Number != 12 || pr.AuthorLogin != "outsider" {
				t.Errorf("redirect got %s/%s %+v", ns, name, pr)
			}
			return tc.take
		})
		body := `{"action":"` + tc.action + `","pull_request":{"number":12,"id":9001,"title":"t","state":"open","user":{"id":7,"login":"outsider"},"head":{"ref":"x","sha":"abc"},"base":{"ref":"main","sha":"def"}},"repository":{"id":42}}`
		status, err := r.Handle(context.Background(), "pull_request", []byte(body), sign("topsecret", body))
		if err != nil || status != 200 {
			t.Fatalf("%s: status=%d err=%v", tc.action, status, err)
		}
		if redirected != tc.redirected || materialized != tc.materialize {
			t.Errorf("%s (take %v): redirected %v materialized %v; want %v %v", tc.action, tc.take, redirected, materialized, tc.redirected, tc.materialize)
		}
	}
}
