package server_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// failingFacts is the git side with RepoFacts unable to read any repo.
type failingFacts struct{ gitserver.ReviewReads }

func (failingFacts) RepoFacts(_ context.Context, reqs []gitserver.RepoFactsRequest) ([]gitserver.RepoFacts, error) {
	out := make([]gitserver.RepoFacts, len(reqs))
	for i, r := range reqs {
		out[i] = gitserver.RepoFacts{Repo: r.Repo, Err: errors.New("facts unavailable")}
	}
	return out, nil
}

// repoHomePages serves the fixture repo (public) and returns its repo home
// pages and lazy fragments, with the server's own address taken out.
func repoHomePages(t *testing.T, failFacts bool) map[string]string {
	t.Helper()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *uiserver.Options) {
		if failFacts {
			o.Reviews = failingFacts{local.New(o.RepoRoot)}
		}
	})
	fx := reviewfixture.Build(t, opts.RepoRoot)
	rec := fx.Rec
	rec.Visibility = registry.VisibilityPublic
	if err := opts.Repos.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, path := range []string{
		"/acme/site",
		"/acme/site?branch=stack",
		"/acme/site?branch=landed-top",
		"/acme/site/-/repo-branch-menu?branch=solo",
		"/acme/site/-/stack-cards?b=stack&b=solo&b=landed-top",
	} {
		res, err := http.Get(hs.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d (facts failing: %v); want 200\n%s", path, res.StatusCode, failFacts, body)
		}
		out[path] = strings.ReplaceAll(string(body), strings.TrimPrefix(hs.URL, "http://"), "HOST")
	}
	return out
}

// TestRepoHomeRendersWhenFactsFail: a repo home whose facts can't be read
// still renders, and so do its lazy fragments, with the stack rows,
// uncovered commits and stack descriptions they show when the facts are
// readable; only the approval verdicts (best effort, logged) drop out,
// which an anonymous viewer of this fixture does not see.
func TestRepoHomeRendersWhenFactsFail(t *testing.T) {
	t.Parallel()
	want := repoHomePages(t, false)
	got := repoHomePages(t, true)
	for path, page := range want {
		if got[path] != page {
			t.Errorf("GET %s with failed facts differs from the page with readable facts", path)
		}
	}
	if !strings.Contains(got["/acme/site?branch=stack"], "notes: wip") {
		t.Error("stack branch page lost its uncovered commits")
	}
}
