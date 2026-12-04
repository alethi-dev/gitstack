package gitcallbacks

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// The commits the server writes for a user are authored by them, post as
// self or not: their display name (else handle) at their GitHub noreply
// address when GitHub is connected, else GitStack's noreply address on
// the public URL's host.
func TestResolveIdentityCommitAuthor(t *testing.T) {
	us := users.NewSQLiteStore(dbtest.Open(t))
	for _, u := range []users.User{
		{ULID: "01HAAAAAAAAAAAAAAAAAAAAAA1", Handle: "joel", DisplayName: "Joel Holsteen", GitHubID: 4242, GitHubLogin: "grindlemire", PostAsSelf: true, CreatedAt: "t"},
		{ULID: "01HAAAAAAAAAAAAAAAAAAAAAA2", Handle: "nodisplay", GitHubID: 7, GitHubLogin: "octo", PostAsSelf: true, CreatedAt: "t"},
		{ULID: "01HAAAAAAAAAAAAAAAAAAAAAA3", Handle: "quiet", DisplayName: "Q", GitHubID: 8, GitHubLogin: "q", CreatedAt: "t"},
		{ULID: "01HAAAAAAAAAAAAAAAAAAAAAA4", Handle: "nogh", DisplayName: "N", PostAsSelf: true, CreatedAt: "t", IsAdmin: true},
	} {
		if err := us.Add(context.Background(), u); err != nil {
			t.Fatal(err)
		}
	}
	c := New(&config.Config{PublicURL: "https://git.example.com:8443"}, Deps{Users: us})
	for ulid, want := range map[string]gitserver.Identity{
		"01HAAAAAAAAAAAAAAAAAAAAAA1": {Handle: "joel", Name: "Joel Holsteen", Email: "4242+grindlemire@users.noreply.github.com"},
		"01HAAAAAAAAAAAAAAAAAAAAAA2": {Handle: "nodisplay", Name: "nodisplay", Email: "7+octo@users.noreply.github.com"},
		"01HAAAAAAAAAAAAAAAAAAAAAA3": {Handle: "quiet", Name: "Q", Email: "8+q@users.noreply.github.com"},
		"01HAAAAAAAAAAAAAAAAAAAAAA4": {Handle: "nogh", Name: "N", Email: "nogh@users.noreply.git.example.com", IsAdmin: true},
	} {
		got, err := c.ResolveIdentity(context.Background(), ulid)
		if err != nil || got != want {
			t.Errorf("%s: got %+v, %v; want %+v", ulid, got, err, want)
		}
	}
	if _, err := c.ResolveIdentity(context.Background(), "01HAAAAAAAAAAAAAAAAAAAAAA9"); err == nil {
		t.Error("an unknown user must be an error")
	}
}

type gateFunc func(context.Context, gitserver.LandPlan) (gitserver.Verdict, error)

func (f gateFunc) ApproveLand(ctx context.Context, plan gitserver.LandPlan) (gitserver.Verdict, error) {
	return f(ctx, plan)
}

// ApproveLand is the land gate's answer; with no gate wired, an error, so
// the land fails closed.
func TestApproveLandDelegatesAndFailsClosed(t *testing.T) {
	ctx := context.Background()
	if _, err := New(&config.Config{}, Deps{}).ApproveLand(ctx, gitserver.LandPlan{}); !errors.Is(err, errNotWired) {
		t.Fatalf("no gate: err = %v; want errNotWired", err)
	}
	want := gitserver.Verdict{Status: 409, Code: "no_lgtm", Message: "m"}
	c := New(&config.Config{}, Deps{Lands: gateFunc(func(_ context.Context, p gitserver.LandPlan) (gitserver.Verdict, error) {
		if p.Stage != gitserver.LandPlanned {
			t.Errorf("stage = %q", p.Stage)
		}
		return want, nil
	})})
	if got, err := c.ApproveLand(ctx, gitserver.LandPlan{Stage: gitserver.LandPlanned}); err != nil || got.Code != want.Code || got.Status != 409 {
		t.Fatalf("got %+v, %v", got, err)
	}
}

// A stack operation's branch moves retire stale CI requests (without a
// mirror, by dropping their refs), except a repair or a land's catch-up to
// GitHub, which only mirror.
func TestStackMovedRetiresCIRequestsExceptOnRepair(t *testing.T) {
	onCore(t)
	ctx := context.Background()
	root := t.TempDir()
	if err := repotest.Create(root, "dev", "repo"); err != nil {
		t.Fatal(err)
	}
	bare := repotest.Path(root, "dev", "repo")
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
		// CI has no global git identity; commit-tree needs one.
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	tree := run("hash-object", "-t", "tree", "-w", "/dev/null")
	commit := run("commit-tree", tree, "-m", "c")
	// A CI request for a review that no longer exists is stale.
	if err := storetest.SetCIRequest(ctx, bare, "R7", commit); err != nil {
		t.Fatal(err)
	}
	storeOnCore(t, bare)
	reg := registry.NewSQLiteStore(dbtest.Open(t))
	if err := reg.Create(ctx, registry.Repo{ID: repotest.ID("dev", "repo"), Namespace: "dev", Name: "repo", OwnerULID: "o", CreatedAt: "t", Visibility: registry.VisibilityPrivate}); err != nil {
		t.Fatal(err)
	}
	c := New(&config.Config{RepoRoot: root}, Deps{Repos: reg, Git: local.New(root)})
	repo := repotest.RepoID("dev", "repo")
	ref := func() string {
		reqs, err := storetest.CIRequests(ctx, bare)
		if err != nil {
			t.Fatal(err)
		}
		return reqs["R7"]
	}
	for _, cause := range []gitserver.Cause{gitserver.CauseRepair, gitserver.CausePull} {
		if err := c.Publish(ctx, gitserver.BranchesMoved{EventHeader: gitserver.EventHeader{Repo: repo}, Cause: cause}); err != nil {
			t.Fatal(err)
		}
		if ref() == "" {
			t.Fatalf("a %s retired a CI request", cause)
		}
	}
	if err := c.Publish(ctx, gitserver.BranchesMoved{EventHeader: gitserver.EventHeader{Repo: repo}, Cause: gitserver.CauseLand}); err != nil {
		t.Fatal(err)
	}
	if got := ref(); got != "" {
		t.Fatalf("a land left the stale CI request: %s", got)
	}
}

// sweepRecorder is a git side whose every CI request reads as stale; it
// records the goroutine each read and drop ran on.
type sweepRecorder struct {
	mu   sync.Mutex
	gors []string
}

func (s *sweepRecorder) note() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gors = append(s.gors, goroutine())
}

func (s *sweepRecorder) StaleCIRequests(context.Context, gitserver.RepoID) (map[string]string, error) {
	s.note()
	return map[string]string{"R2": "1111111111111111111111111111111111111111"}, nil
}

func (s *sweepRecorder) DropCIRequest(context.Context, gitserver.RepoID, string, string) error {
	s.note()
	return nil
}

// goroutine is the calling goroutine's stack header ("goroutine 42").
func goroutine() string {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	head, _, _ := strings.Cut(string(buf[:n]), " [")
	return head
}

// A stack operation's CI sweep runs inside the callback, on the
// operation's goroutine, before Publish returns: its read and its mirror
// deletion (without a mirror, its drop) then come before any CI request
// made after the operation, the only order cirun.Start handles. Run off
// the goroutine, a request for a restacked review's new tip could be
// recorded and pushed before the sweep's deletion of the same CI branch,
// which the mirror queue would then let win.
func TestStackMovedSweepsBeforeItReturns(t *testing.T) {
	root := t.TempDir()
	if err := repotest.Create(root, "dev", "repo"); err != nil {
		t.Fatal(err)
	}
	reg := registry.NewSQLiteStore(dbtest.Open(t))
	if err := reg.Create(context.Background(), registry.Repo{ID: repotest.ID("dev", "repo"), Namespace: "dev", Name: "repo", OwnerULID: "o", CreatedAt: "t", Visibility: registry.VisibilityPrivate}); err != nil {
		t.Fatal(err)
	}
	git := &sweepRecorder{}
	c := New(&config.Config{RepoRoot: root}, Deps{Repos: reg, Git: git})
	ev := gitserver.BranchesMoved{EventHeader: gitserver.EventHeader{Repo: repotest.RepoID("dev", "repo")}, Cause: gitserver.CauseLand}
	if err := c.Publish(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	git.mu.Lock()
	defer git.mu.Unlock()
	if len(git.gors) != 2 {
		t.Fatalf("the sweep made %d git calls by the time Publish returned; want the read and the drop", len(git.gors))
	}
	for _, g := range git.gors {
		if g != goroutine() {
			t.Errorf("the sweep ran on %s, not the publishing %s", g, goroutine())
		}
	}
}
