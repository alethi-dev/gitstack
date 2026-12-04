package main

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/config"
)

// resetGitConfigEnv unsets the GIT_CONFIG_* variables for the test, so
// entries from an earlier freezeProfileEnv never carry over.
func resetGitConfigEnv(t *testing.T) {
	t.Helper()
	keys := []string{"GIT_CONFIG_COUNT"}
	for i := range 8 {
		keys = append(keys, fmt.Sprintf("GIT_CONFIG_KEY_%d", i), fmt.Sprintf("GIT_CONFIG_VALUE_%d", i))
	}
	for _, k := range keys {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
}

// writeDefaultProfile writes the default profile's config and token sidecar
// the way gs login does.
func writeDefaultProfile(t *testing.T, home, server, token string) {
	t.Helper()
	dir := filepath.Join(home, ".config", "gs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := "server = \"" + server + "\"\ntoken = \"" + token + "\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
}

func basicAuth(token string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte("gs:"+token))
}

func TestGitAuthHeaderConfig(t *testing.T) {
	t.Run("profile token", func(t *testing.T) {
		home := setupFreezeTest(t)
		resetGitConfigEnv(t)
		t.Setenv(config.ProfileEnv, "")
		writeDefaultProfile(t, home, "https://srv.example", "prof-tok")

		freezeProfileEnv()
		want := map[string]string{
			"GIT_CONFIG_COUNT":   "2",
			"GIT_CONFIG_KEY_0":   "http.https://srv.example/.extraHeader",
			"GIT_CONFIG_VALUE_0": "Authorization: " + basicAuth("prof-tok"),
			"GIT_CONFIG_KEY_1":   "http.https://srv.example/.followRedirects",
			"GIT_CONFIG_VALUE_1": "false",
		}
		for k, v := range want {
			if got := os.Getenv(k); got != v {
				t.Errorf("%s = %q, want %q", k, got, v)
			}
		}
	})
	t.Run("named profile answers with its own token", func(t *testing.T) {
		home := setupFreezeTest(t)
		resetGitConfigEnv(t)
		writeDefaultProfile(t, home, "https://srv.example", "default-tok")
		dir := filepath.Join(home, ".config", "gs", "profiles", "work")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("server = \"https://work.example\"\ntoken = \"work-tok\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv(config.ProfileEnv, "work")

		freezeProfileEnv()
		if got, want := os.Getenv("GIT_CONFIG_KEY_0"), "http.https://work.example/.extraHeader"; got != want {
			t.Errorf("GIT_CONFIG_KEY_0 = %q, want %q", got, want)
		}
		if got, want := os.Getenv("GIT_CONFIG_VALUE_0"), "Authorization: "+basicAuth("work-tok"); got != want {
			t.Errorf("GIT_CONFIG_VALUE_0 = %q, want the work profile's token", got)
		}
	})
	t.Run("GS_TOKEN", func(t *testing.T) {
		home := setupFreezeTest(t)
		resetGitConfigEnv(t)
		t.Setenv(config.ProfileEnv, "")
		writeDefaultProfile(t, home, "https://srv.example", "prof-tok")
		t.Setenv(config.TokenEnv, "env-tok")
		t.Setenv(config.ServerEnv, "https://env.example/")

		freezeProfileEnv()
		want := map[string]string{
			"GIT_CONFIG_COUNT":   "4",
			"GIT_CONFIG_KEY_2":   "http.https://env.example/.extraHeader",
			"GIT_CONFIG_VALUE_2": "Authorization: " + basicAuth("env-tok"),
			"GIT_CONFIG_KEY_3":   "http.https://env.example/.followRedirects",
			"GIT_CONFIG_VALUE_3": "false",
		}
		for k, v := range want {
			if got := os.Getenv(k); got != v {
				t.Errorf("%s = %q, want %q", k, got, v)
			}
		}
	})
	t.Run("a nested gs replaces the parent's header", func(t *testing.T) {
		home := setupFreezeTest(t)
		resetGitConfigEnv(t)
		t.Setenv(config.ProfileEnv, "")
		writeDefaultProfile(t, home, "https://srv.example", "child-tok")
		// What a parent gs left in the environment of a hook that runs gs,
		// beside an entry of the caller's own.
		t.Setenv("GIT_CONFIG_COUNT", "3")
		t.Setenv("GIT_CONFIG_KEY_0", "http.https://srv.example/.extraHeader")
		t.Setenv("GIT_CONFIG_VALUE_0", "Authorization: "+basicAuth("parent-tok"))
		t.Setenv("GIT_CONFIG_KEY_1", "core.fsync")
		t.Setenv("GIT_CONFIG_VALUE_1", "none")
		t.Setenv("GIT_CONFIG_KEY_2", "http.https://srv.example/.followRedirects")
		t.Setenv("GIT_CONFIG_VALUE_2", "false")

		freezeProfileEnv()
		want := map[string]string{
			"GIT_CONFIG_COUNT":   "3",
			"GIT_CONFIG_KEY_0":   "core.fsync",
			"GIT_CONFIG_VALUE_0": "none",
			"GIT_CONFIG_KEY_1":   "http.https://srv.example/.extraHeader",
			"GIT_CONFIG_VALUE_1": "Authorization: " + basicAuth("child-tok"),
			"GIT_CONFIG_KEY_2":   "http.https://srv.example/.followRedirects",
			"GIT_CONFIG_VALUE_2": "false",
		}
		for k, v := range want {
			if got := os.Getenv(k); got != v {
				t.Errorf("%s = %q, want %q", k, got, v)
			}
		}
	})
	t.Run("a signed-out nested gs drops the parent's header", func(t *testing.T) {
		home := setupFreezeTest(t)
		resetGitConfigEnv(t)
		t.Setenv(config.ProfileEnv, "")
		writeDefaultProfile(t, home, "https://srv.example", "")
		t.Setenv("GIT_CONFIG_COUNT", "1")
		t.Setenv("GIT_CONFIG_KEY_0", "http.https://SRV.example/.extraheader")
		t.Setenv("GIT_CONFIG_VALUE_0", "Authorization: "+basicAuth("parent-tok"))

		freezeProfileEnv()
		for _, k := range []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0"} {
			if got, ok := os.LookupEnv(k); ok {
				t.Errorf("%s = %q, want unset", k, got)
			}
		}
	})
	t.Run("signed out sends nothing", func(t *testing.T) {
		home := setupFreezeTest(t)
		resetGitConfigEnv(t)
		t.Setenv(config.ProfileEnv, "")
		writeDefaultProfile(t, home, "https://srv.example", "")

		freezeProfileEnv()
		if got := os.Getenv("GIT_CONFIG_COUNT"); got != "" {
			t.Errorf("GIT_CONFIG_COUNT = %q with no token, want unset", got)
		}
	})
}

// gitServer is a smart-HTTP git server over git http-backend that answers
// 401 with a Basic challenge to any request without the wanted token, as
// GitStack's server does, and records what each request carried. With no
// token wanted it serves every request.
type gitServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string // "<auth|noauth|badauth> <method> <path>"
}

func (s *gitServer) log() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

func newGitServer(t *testing.T, root, token string) *gitServer {
	t.Helper()
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatalf("git --exec-path: %v", err)
	}
	backend := &cgi.Handler{
		Path:       filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env:        []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=gs"},
		InheritEnv: []string{"PATH"},
	}
	s := &gitServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("Authorization")
		state := "auth"
		switch {
		case got == "":
			state = "noauth"
		case token != "" && got != basicAuth(token):
			state = "badauth"
		}
		s.mu.Lock()
		s.requests = append(s.requests, state+" "+r.Method+" "+r.URL.Path)
		s.mu.Unlock()
		if token != "" && state != "auth" {
			w.Header().Set("WWW-Authenticate", `Basic realm="gitstack"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

// runGit runs git in dir isolated from the machine's config: globalConfig
// as the global config, no system config, no prompts.
func runGit(t *testing.T, dir, globalConfig string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL="+globalConfig, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// newPushRepo makes an empty bare repo under root/x.git for the server and a
// work repo with one commit to push into it.
func newPushRepo(t *testing.T, root string) string {
	t.Helper()
	if out, err := runGit(t, root, os.DevNull, "init", "-q", "--bare", "x.git"); err != nil {
		t.Fatalf("git init --bare: %v\n%s", err, out)
	}
	work := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "c1"}} {
		if out, err := runGit(t, work, os.DevNull, args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return work
}

// TestGitAuthHeaderSkips401 pushes and fetches through git with the config
// freezeProfileEnv sets: every request carries the profile's token, so the
// server never answers 401, and no credential helper is needed at all.
func TestGitAuthHeaderSkips401(t *testing.T) {
	home := setupFreezeTest(t)
	resetGitConfigEnv(t)
	t.Setenv(config.ProfileEnv, "")
	root := t.TempDir()
	work := newPushRepo(t, root)
	srv := newGitServer(t, root, "tok")
	writeDefaultProfile(t, home, srv.URL, "tok")

	freezeProfileEnv()
	if out, err := runGit(t, work, os.DevNull, "push", srv.URL+"/x.git", "main"); err != nil {
		t.Fatalf("git push: %v\n%s", err, out)
	}
	if out, err := runGit(t, work, os.DevNull, "fetch", srv.URL+"/x.git", "main"); err != nil {
		t.Fatalf("git fetch: %v\n%s", err, out)
	}
	// The push's advertise and POST, then the fetch's: no 401 and no retry.
	want := []string{
		"auth GET /x.git/info/refs",
		"auth POST /x.git/git-receive-pack",
		"auth GET /x.git/info/refs",
		"auth POST /x.git/git-upload-pack",
	}
	if got := srv.log(); !slices.Equal(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
}

// TestGitAuthHeaderRefusesRedirects is the redirect case: a server that
// redirects git to another host must not get the token sent there. git
// carries an extraHeader on every request of the remote, and after a
// redirect on the first request its later requests go to the new host, so
// the token would follow (curl drops it from the redirected request itself,
// but not from git's next one). followRedirects=false makes git refuse
// instead. The other host serves anyone, so a leak would get as far as the
// push's POST.
func TestGitAuthHeaderRefusesRedirects(t *testing.T) {
	home := setupFreezeTest(t)
	resetGitConfigEnv(t)
	t.Setenv(config.ProfileEnv, "")
	root := t.TempDir()
	work := newPushRepo(t, root)
	other := newGitServer(t, root, "")
	var mu sync.Mutex
	var seen []string
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		http.Redirect(w, r, other.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	t.Cleanup(redirector.Close)
	writeDefaultProfile(t, home, redirector.URL, "tok")

	freezeProfileEnv()
	out, err := runGit(t, work, os.DevNull, "push", redirector.URL+"/x.git", "main")
	if err == nil || !strings.Contains(out, "returned error: 302") {
		t.Errorf("git push did not refuse the redirect (err %v):\n%s", err, out)
	}
	if reqs := other.log(); len(reqs) != 0 {
		t.Errorf("the redirect's host got requests (auth = with the token): %v", reqs)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0] != basicAuth("tok") {
		t.Errorf("the server got %d requests, want one with the token", len(seen))
	}
}

// TestGitAuthHeaderRejectedToken is a revoked token: git still asks the
// credential helper after the 401, retries, and fails with git's usual
// "Authentication failed" rather than hanging or prompting.
func TestGitAuthHeaderRejectedToken(t *testing.T) {
	home := setupFreezeTest(t)
	resetGitConfigEnv(t)
	t.Setenv(config.ProfileEnv, "")
	root := t.TempDir()
	work := newPushRepo(t, root)
	srv := newGitServer(t, root, "live-tok")
	writeDefaultProfile(t, home, srv.URL, "revoked-tok")
	// The helper gs login installs, answering with the same stored token.
	helper := filepath.Join(home, ".config", "gs", "credential-helper.sh")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\n[ \"$1\" = get ] || exit 0\necho username=gs\nprintf 'password=%s\\n' \"$(cat \"$HOME/.config/gs/token\")\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	global := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(global, []byte("[credential \""+srv.URL+"\"]\n\thelper =\n\thelper = !"+helper+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	freezeProfileEnv()
	out, err := runGit(t, work, global, "push", srv.URL+"/x.git", "main")
	if err == nil {
		t.Fatalf("git push with a revoked token succeeded:\n%s", out)
	}
	if !strings.Contains(out, "Authentication failed") {
		t.Errorf("git push output = %q, want git's Authentication failed", out)
	}
	// The first request, then one retry after the helper; both carry the
	// header's revoked token.
	want := []string{"badauth GET /x.git/info/refs", "badauth GET /x.git/info/refs"}
	if got := srv.log(); !slices.Equal(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
}
