package socket

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// leaseFake is a lease-like backend: it hands hooks the write their
// token names and fails anything that would acquire again.
type leaseFake struct {
	t      *testing.T
	token  string
	dir    string
	joined int
	ended  int
}

func (f *leaseFake) Acquire(context.Context, repolock.Repo) (repolock.Write, error) {
	f.t.Error("a hook carrying a lease token acquired the lock again")
	return nil, errors.New("acquired again")
}

func (f *leaseFake) ForHook(token, gitDir string) (repolock.Write, error) {
	if token != f.token || gitDir != f.dir {
		return nil, repolock.ErrNoWrite
	}
	f.joined++
	return &fakeWrite{f: f}, nil
}

// fakeWrite counts its first End only: End is idempotent, and the hooks
// defer a second one against a panic.
type fakeWrite struct {
	f     *leaseFake
	ended bool
}

func (w *fakeWrite) Dir() string                                 { return w.f.dir }
func (w *fakeWrite) Context(ctx context.Context) context.Context { return ctx }

func (w *fakeWrite) End(context.Context) error {
	if !w.ended {
		w.ended = true
		w.f.ended++
	}
	return nil
}

// A post-receive whose receive-pack ran under a write rejoins that write
// by the token it carried, for the same repo, and does its work there
// instead of taking the lock again.
func TestPostReceiveRejoinsThePushByItsToken(t *testing.T) {
	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")
	if err := storetest.SetBranchDescription(context.Background(), tr.bare, "feature", "stack overview", ""); err != nil {
		t.Fatalf("set description: %v", err)
	}
	gittest.Git(t, tr.bare, "update-ref", "-d", "refs/heads/feature")

	f := &leaseFake{t: t, token: "tok", dir: tr.bare}
	defer repolock.Use(f)()
	req := withRepoEnv(Request{
		RepoPath: tr.bare,
		Updates:  []Update{{Old: a, New: zeroSHA, Ref: "refs/heads/feature"}},
	})
	req.GitEnv[gitcmd.LeaseTokenEnv] = "tok"
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	srv := newServer(&config.Config{RepoRoot: t.TempDir()}, nil)
	rec := httptest.NewRecorder()
	srv.handlePostReceive(rec, httptest.NewRequest("POST", "/hooks/post-receive", bytes.NewReader(body)))
	var res Response
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || res.ExitCode != 0 {
		t.Fatalf("post-receive: %v exit %d stderr %q", err, res.ExitCode, res.Stderr)
	}
	// Once for the description retire, once to finish the push's rows.
	if f.joined != 2 || f.ended != f.joined {
		t.Fatalf("joined the push's write %d times, ended it %d times; want twice, every join ended", f.joined, f.ended)
	}
	if hasDescription(t, tr.bare, "feature") {
		t.Error("the description outlived the branch delete")
	}
}

// A token that names no write (here: Volume, which hands none to hooks)
// is refused, never answered by taking the lock: rule 6 fails closed. A
// manifest push carrying one is refused in pre-receive with the lock
// refusal and leaves nothing behind: the same push without the token is
// then accepted.
func TestHookWithAnUnknownTokenIsRefused(t *testing.T) {
	srv := newServer(&config.Config{RepoRoot: t.TempDir()}, nil)
	req := Request{RepoPath: "/no/such/repo.git", GitEnv: map[string]string{gitcmd.LeaseTokenEnv: "tok"}}
	_, err := srv.lockRepo(context.Background(), req)
	if !errors.Is(err, repolock.ErrNoWrite) {
		t.Fatalf("lockRepo = %v, want ErrNoWrite", err)
	}
	if ref := lockRefusal(err); ref.code != "repo_lock" || ref.status != http.StatusServiceUnavailable {
		t.Fatalf("lock refusal %q %d, want repo_lock 503", ref.code, ref.status)
	}

	tr := newTestRepo(t)
	a := tr.commit("a.txt", "a")
	tr.git("checkout", "-b", "feature")
	tr.pushBranch("feature", "refs/heads/feature")
	blob := tr.hashManifestBlob(&manifest.Manifest{
		Branch:    "feature",
		BranchTip: a,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}},
	})
	updates := []Update{
		{Old: a, New: a, Ref: "refs/heads/feature"},
		{Old: zeroSHA, New: blob, Ref: "refs/gitstack/branches/feature/manifest"},
	}
	res := hookCall(t, srv, "pre-receive", Request{
		RepoPath: tr.bare, Updates: updates,
		GitEnv: map[string]string{gitcmd.LeaseTokenEnv: "tok"},
	})
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "write lock could not be held") {
		t.Fatalf("pre-receive with an unknown token: exit %d, stderr %q", res.ExitCode, res.Stderr)
	}
	if res := preReceive(t, srv, tr.bare, updates); res.ExitCode != 0 {
		t.Fatalf("the same push without the token: exit %d, stderr %q", res.ExitCode, res.Stderr)
	}
}
