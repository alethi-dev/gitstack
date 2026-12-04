package httpapi

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

// prProvider records the redirect's GitHub calls; every other Provider
// method is the nil embedded interface and panics if called.
type prProvider struct {
	githubapp.Provider
	comments map[int]string
	closed   []int
}

func (p *prProvider) CreatePRComment(_ context.Context, _ registry.GitHubLink, n int, body, _ string) (githubapp.GitHubIssueComment, error) {
	p.comments[n] = body
	return githubapp.GitHubIssueComment{}, nil
}

func (p *prProvider) ClosePR(_ context.Context, _ registry.GitHubLink, n int, _ string) (githubapp.GitHubPullRequest, error) {
	p.closed = append(p.closed, n)
	return githubapp.GitHubPullRequest{Number: n, State: "closed"}, nil
}

// seedPolicy makes ns/name's bare repo a main branch holding policy, or no
// policy.toml when policy is "".
func seedPolicy(t *testing.T, srv *Server, ns, name, policy string) {
	t.Helper()
	bare := registeredBare(t, srv, ns, name)
	if err := os.RemoveAll(bare); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "--quiet", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	files := map[string]string{"README.md": "# " + name + "\n"}
	if policy != "" {
		files[reviewpolicy.PolicyPath] = policy
	}
	gittest.WriteCommits(t, bare, gittest.Commit{Ref: "refs/heads/main", Message: "initial", Files: files})
}

// A pull request opened on a public repo's GitHub mirror is left open and
// imported unless the repo's landing policy says [mirror] pull_requests =
// "close"; then it is closed with a comment pointing at lanes. A private
// repo's pull requests are never closed.
func TestRedirectPullRequest(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	link := registry.GitHubLink{Owner: "alice", Repo: "pub", InstallationID: 1, MirrorEnabled: true}
	repo := func(name string, vis registry.Visibility) registry.Repo {
		return registry.Repo{ID: repotest.ID("alice", name), Namespace: "alice", Name: name, OwnerULID: alice.ULID, CreatedAt: "t",
			Visibility: vis, GitHubLink: link}
	}
	srv, _ := newServerWithUsersAndRepos(t, []users.User{alice}, []registry.Repo{
		repo("pub", registry.VisibilityPublic),
		repo("plain", registry.VisibilityPublic),
		repo("import", registry.VisibilityPublic),
		repo("priv", registry.VisibilityPrivate),
	})
	closePolicy := "[mirror]\npull_requests = \"close\"\n"
	seedPolicy(t, srv, "alice", "pub", closePolicy)
	seedPolicy(t, srv, "alice", "plain", "")
	seedPolicy(t, srv, "alice", "import", "[mirror]\npull_requests = \"import\"\n")
	seedPolicy(t, srv, "alice", "priv", closePolicy)
	srv.cfg.PublicURL = "https://gitstack.example"
	p := &prProvider{comments: map[int]string{}}
	srv.ghAppProvider = p
	ctx := context.Background()

	for _, name := range []string{"plain", "import", "priv"} {
		if srv.redirectPullRequest(ctx, "alice", name, githubinbound.PullRequest{Number: 9}) || len(p.closed) != 0 || len(p.comments) != 0 {
			t.Fatalf("alice/%s: PR closed (%v) or commented (%v); want it left open", name, p.closed, p.comments)
		}
	}

	if !srv.redirectPullRequest(ctx, "alice", "pub", githubinbound.PullRequest{Number: 3, AuthorLogin: "outsider"}) {
		t.Fatal("a PR on a repo with pull_requests = close was not redirected")
	}
	if len(p.closed) != 1 || p.closed[0] != 3 {
		t.Fatalf("closed = %v", p.closed)
	}
	body := p.comments[3]
	for _, want := range []string{"https://gitstack.example/alice/pub", "gs submit", "lane"} {
		if !strings.Contains(body, want) {
			t.Errorf("comment %q lacks %q", body, want)
		}
	}
	if strings.ContainsRune(body, '—') {
		t.Errorf("em dash in %q", body)
	}
}
