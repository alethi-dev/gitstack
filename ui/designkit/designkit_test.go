package designkit_test

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/changelog"
	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/githubissues"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/alethi-dev/gitstack/ui/designkit"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
	"github.com/alethi-dev/gitstack/ui/theme"
)

// outDir is where `mage design kit` asks for the bundle. Unset, the test
// only renders and checks every card.
var outDir = flag.String("designkit.out", "", "write the design-kit bundle to this directory (`mage design kit`)")

// TestMain removes the fixture templates (testutil's empty bare repo) after
// the run, wires review data to a Postgres database of the package's own,
// as the server wires it (reviewdbtest), and
// gives the test server's repo root a storage core of its own, as the
// server runs (repocachetest.Route): the demo seed makes its repo in the
// core's truth and the UI reads it through the core's cache.
func TestMain(m *testing.M) {
	os.Exit(reviewdbtest.Run(func() int {
		return dbtest.Run(func() int { return repocachetest.Route(func() int { return gittest.Run(m) }) })
	}))
}

// TestDesignKit renders every card from the real server in both themes and
// checks each preview. With -designkit.out it also writes the bundle.
func TestDesignKit(t *testing.T) {
	fetch := kitServer(t)
	b, err := designkit.Build(designkit.Cards, fetch, os.DirFS(".."))
	if err != nil {
		t.Fatal(err)
	}

	groups := map[string]bool{"Foundations": true, "Brand": true, "Console": true, "Site": true}
	count := map[string]int{}
	for _, p := range b.Previews {
		count[p.Group+"/"+p.Name]++
		group, ok := designkit.CardGroup(p.HTML)
		if !ok {
			first, _, _ := bytes.Cut(p.HTML, []byte("\n"))
			t.Errorf("%s: first line %q is not a @dsCard marker", p.Path, first)
			continue
		}
		if group != p.Group || !groups[group] {
			t.Errorf("%s: marker group %q, card group %q", p.Path, group, p.Group)
		}
		if p.Theme != "both" && !bytes.Contains(p.HTML, []byte(`data-theme="`+p.Theme+`"`)) {
			t.Errorf("%s: no data-theme=%q", p.Path, p.Theme)
		}
		if bytes.Contains(p.HTML, []byte("<script")) {
			t.Errorf("%s: carries a script; previews must be static", p.Path)
		}
		if !bytes.Contains(p.HTML, []byte(`href="../css/app.css"`)) {
			t.Errorf("%s: does not link app.css", p.Path)
		}
	}
	for _, c := range designkit.Cards {
		want := len(designkit.Themes)
		if c.Generate != nil {
			want = 1
		}
		if got := count[c.Group+"/"+c.Name]; got != want {
			t.Errorf("card %s/%s: %d previews, want %d", c.Group, c.Name, got, want)
		}
	}
	checkButtons(t, b)

	if *outDir == "" {
		return
	}
	conventions, err := os.ReadFile("../.design-sync/conventions.md")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Write(*outDir, fetch, conventions); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %d previews to %s", len(b.Previews), *outDir)
}

// checkButtons fails when buttons.css defines a .gs-btn modifier the Buttons
// card does not show.
func checkButtons(t *testing.T, b *designkit.Bundle) {
	t.Helper()
	css, err := os.ReadFile("../styles/buttons.css")
	if err != nil {
		t.Fatal(err)
	}
	var card []byte
	for _, p := range b.Previews {
		if p.Name == "Buttons" && p.Theme == "dark" {
			card = p.HTML
		}
	}
	for _, m := range regexp.MustCompile(`\.(gs-btn-[a-z-]+)`).FindAllSubmatch(css, -1) {
		if !bytes.Contains(card, append(m[1], ' ')) && !bytes.Contains(card, append(m[1], '"')) {
			t.Errorf("buttons.css defines .%s but the Buttons card does not show it", m[1])
		}
	}
}

// kitServer boots the UI server with the demo repo seeded, the changelog,
// and a fixture GitHub projection (one issue, passing checks), signs in the
// demo repo's owner, and returns a Fetch against it.
func kitServer(t *testing.T) designkit.Fetch {
	t.Helper()
	r, _, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.Changelog = changelog.All()
		o.Issues = kitIssues{}
		o.IssueTrackers = kitTrackers{}
	})
	// The theme cookie is read by middleware the API server wraps around
	// the UI routes (internal/server/httpapi); wrap them the same way.
	hs := httptest.NewServer(theme.Middleware(r))
	t.Cleanup(hs.Close)
	git := local.New(opts.RepoRoot)
	if err := demoseed.Seed(context.Background(), demoseed.Deps{
		Users:   opts.Users.(*users.PostgresStore),
		Repos:   opts.Repos.(*registry.PostgresStore),
		Git:     git,
		Reviews: git,
	}); err != nil {
		t.Fatalf("demoseed.Seed: %v", err)
	}
	// Linked to GitHub, so the repo shows its issues and checks.
	if err := opts.Repos.(*registry.PostgresStore).SetGitHubLink(context.Background(), demoseed.Namespace, demoseed.Name, registry.GitHubLink{
		Owner: "acme", Repo: "acme-pay", RepoID: 1, InstallationID: 1, MirrorEnabled: true,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	const sid = "designkit-session"
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  demoseed.AuthorULID,
		CSRFToken: "designkit-csrf",
		ExpiresAt: time.Now().Add(time.Hour),
	})
	return func(path, th string) ([]byte, error) {
		req, err := http.NewRequest(http.MethodGet, hs.URL+path, nil)
		if err != nil {
			return nil, err
		}
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: sid})
		if th != "" {
			req.AddCookie(&http.Cookie{Name: theme.CookieName, Value: th})
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("GET %s: status %d", path, resp.StatusCode)
		}
		return body, nil
	}
}

// kitIssues is the fixture GitHub projection: one open issue with a short
// thread on the demo repo, and a passing check on every commit.
type kitIssues struct{}

// kitTrackers serves every repo's GitHub issues from kitIssues.
type kitTrackers struct{}

func (kitTrackers) Sources(_ context.Context, rec registry.Repo) ([]issues.Source, error) {
	return []issues.Source{{Tracker: githubissues.Tracker{Issues: kitIssues{}},
		In: connect.Integration{ID: "01KITTRACKER", Kind: githubissues.Kind, Repo: rec, Settings: map[string]string{"prefixes": "#"}}}}, nil
}

var kitIssue = githubinbound.Issue{
	Namespace: demoseed.Namespace, Name: demoseed.Name, Number: designkit.IssueNumber,
	Title:       "Login form drops the CSRF token on retry",
	Body:        "After a failed sign-in the form re-renders without its `csrf_token` field, so the second attempt is rejected with a 403.\n\nSteps:\n\n1. Sign in with a wrong password.\n2. Sign in again with the right one.",
	State:       "open",
	AuthorLogin: "robin",
	Labels:      []githubinbound.Label{{Name: "bug", Color: "d73a4a"}, {Name: "auth", Color: "5319e7"}},
	HTMLURL:     "https://github.com/acme/acme-pay/issues/12",
	CreatedAt:   "2024-01-18T09:12:00Z",
	UpdatedAt:   "2024-01-18T15:40:00Z",
}

var kitComments = []githubinbound.IssueComment{
	{
		GitHubID: 1, AuthorLogin: "demo", Origin: "gitstack",
		Body:      "Reproduced. The retry path renders `loginPage(nil)`, which skips the token. R24 on add-auth fixes it.",
		CreatedAt: "2024-01-18T11:02:00Z",
	},
	{
		GitHubID: 2, AuthorLogin: "robin", Origin: "github",
		Body:      "Confirmed on the branch preview. Closing once the stack lands.",
		CreatedAt: "2024-01-18T15:40:00Z",
	},
}

func (kitIssues) ListIssues(_ context.Context, ns, name string, q githubinbound.IssueQuery) ([]githubinbound.Issue, error) {
	if ns != kitIssue.Namespace || name != kitIssue.Name || (q.State != "" && q.State != "open") {
		return nil, nil
	}
	return []githubinbound.Issue{kitIssue}, nil
}

func (kitIssues) GetIssue(_ context.Context, ns, name string, number int) (githubinbound.Issue, bool, error) {
	ok := ns == kitIssue.Namespace && name == kitIssue.Name && number == kitIssue.Number
	return kitIssue, ok, nil
}

func (kitIssues) ListComments(_ context.Context, ns, name string, number int) ([]githubinbound.IssueComment, error) {
	if number != kitIssue.Number {
		return nil, nil
	}
	return kitComments, nil
}

func (kitIssues) CountIssues(_ context.Context, ns, name string, _ githubinbound.IssueQuery) (githubinbound.IssueCounts, error) {
	if ns == kitIssue.Namespace && name == kitIssue.Name {
		return githubinbound.IssueCounts{Open: 1}, nil
	}
	return githubinbound.IssueCounts{}, nil
}

func (kitIssues) ListPullRequests(context.Context, string, string, string) ([]githubinbound.PullRequest, error) {
	return nil, nil
}

func (kitIssues) GetPullRequest(context.Context, string, string, int) (githubinbound.PullRequest, bool, error) {
	return githubinbound.PullRequest{}, false, nil
}

func (kitIssues) GetPullRequestByReviewID(context.Context, string, string, string) (githubinbound.PullRequest, bool, error) {
	return githubinbound.PullRequest{}, false, nil
}

func (kitIssues) ListPRReviews(context.Context, string, string, int) ([]githubinbound.PRReview, error) {
	return nil, nil
}

func (kitIssues) ListPRReviewComments(context.Context, string, string, int) ([]githubinbound.PRReviewComment, error) {
	return nil, nil
}

func (kitIssues) PRQueueActivity(context.Context, string, string, int64, string) ([]githubinbound.PRQueueActivity, error) {
	return nil, nil
}
