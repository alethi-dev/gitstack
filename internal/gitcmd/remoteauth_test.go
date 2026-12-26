package gitcmd

import (
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// git sends a remote's credentials with its first request, so no request of
// a fetch or a push is refused first.
func TestRemoteAuthSendsCredentialsFirst(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "acme", "web.git")
	run := func(env []string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Env = append(BaseEnv(), env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run(nil, "init", "--bare", repo)
	run(nil, "--git-dir", repo, "config", "http.receivepack", "true")
	tree := run(nil, "--git-dir", repo, "write-tree")
	commit := run([]string{"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com"},
		"--git-dir", repo, "commit-tree", "-m", "first", tree)

	backend := &cgi.Handler{
		Path: filepath.Join(run(nil, "--exec-path"), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
	}
	var mu sync.Mutex
	served, refused := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ := r.BasicAuth()
		ok := user == "x-access-token" && pass == "s3/cr:et"
		mu.Lock()
		if ok {
			served++
		} else {
			refused++
		}
		mu.Unlock()
		if !ok {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	defer srv.Close()

	withCreds := strings.Replace(srv.URL, "://", "://x-access-token:s3%2Fcr%3Aet@", 1) + "/acme/web.git"
	remote, env := RemoteAuth(withCreds)
	if want := srv.URL + "/acme/web.git"; remote != want {
		t.Fatalf("remote = %q; want %q", remote, want)
	}
	run(env, "--git-dir", repo, "push", remote, commit+":refs/heads/main")
	if out := run(env, "ls-remote", remote, "refs/heads/main"); !strings.HasPrefix(out, commit) {
		t.Fatalf("ls-remote = %q; want %s", out, commit)
	}
	if served == 0 || refused != 0 {
		t.Errorf("%d requests served, %d refused; want none refused", served, refused)
	}
	// The same remote with its credentials in the URL is refused first.
	run(nil, "ls-remote", withCreds)
	if refused == 0 {
		t.Error("git sent URL credentials up front; RemoteAuth is no longer needed")
	}
}

func TestRemoteAuthLeavesOtherRemotesAlone(t *testing.T) {
	for _, remote := range []string{"/srv/repo.git", "https://github.com/acme/web.git", "https://x@github.com/acme/web.git",
		"--no-tags", "+refs/heads/main:refs/x/main", ""} {
		if got, env := RemoteAuth(remote); got != remote || env != nil {
			t.Errorf("RemoteAuth(%q) = %q, %v; want it unchanged", remote, got, env)
		}
	}
	_, env := RemoteAuth("https://x-access-token:tok@github.com/acme/web.git")
	if !slices.Contains(env, "GIT_CONFIG_KEY_0=http.https://github.com/.extraHeader") {
		t.Errorf("env = %v; want the header scoped to github.com", env)
	}
}
