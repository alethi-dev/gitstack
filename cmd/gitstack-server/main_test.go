package main

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
)

var (
	serverBinOnce sync.Once
	serverBin     string
	serverBinErr  error
)

// buildServer builds this package's binary once for the boot tests.
func buildServer(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("requires building binary")
	}
	serverBinOnce.Do(func() {
		dir, err := os.MkdirTemp("", "gitstack-server-bin-")
		if err != nil {
			serverBinErr = err
			return
		}
		serverBin = filepath.Join(dir, "gitstack-server")
		if out, err := exec.Command("go", "build", "-o", serverBin, ".").CombinedOutput(); err != nil {
			serverBinErr = fmt.Errorf("build: %v\n%s", err, out)
		}
	})
	if serverBinErr != nil {
		t.Fatal(serverBinErr)
	}
	return serverBin
}

// bootedServer is a gitstack-server process a boot test started.
type bootedServer struct {
	addr string
	cmd  *exec.Cmd
	out  *syncBuffer
	done chan error
}

// syncBuffer is the process's output, written while the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// bootSecretKey is the boot tests' GITSTACK_SECRET_KEY.
const bootSecretKey = "main-test-serve-health-key"

// bootServer starts `gitstack-server serve` with a fresh database and data
// folder, plus settings (KEY=value lines).
func bootServer(t *testing.T, settings ...string) *bootedServer {
	t.Helper()
	return bootServerOn(t, pgtest.Fresh(t), settings...)
}

// bootServerOn is bootServer on the app database at dbURL.
func bootServerOn(t *testing.T, dbURL string, settings ...string) *bootedServer {
	t.Helper()
	bin := buildServer(t)
	dir := t.TempDir()
	envFile := filepath.Join(dir, "server.env")
	// Pick a free port instead of a fixed one so concurrent test runs (e.g.
	// several worktrees running `go test ./...` at once) don't collide.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	body := strings.Join(append([]string{
		"GITSTACK_SECRET_KEY=" + bootSecretKey,
		"GITSTACK_LISTEN=" + addr,
		"GITSTACK_SOCKET=" + filepath.Join(dir, "gitstack.sock"),
		"GITSTACK_DATABASE_URL=" + dbURL,
		// The storage core, the only storage, on a folder store.
		"GITSTACK_OBJSTORE=file://" + filepath.Join(dir, "objects"),
		"GITSTACK_STORAGE_SCRATCH=" + filepath.Join(dir, "scratch"),
	}, settings...), "\n")
	if err := os.WriteFile(envFile, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	// Only this test's settings: none of the GitHub or OIDC variables a
	// developer's shell may export.
	var env []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "GITSTACK_") {
			env = append(env, e)
		}
	}
	srv := exec.Command(bin, "serve")
	srv.Env = append(env, "HOME="+dir, "GITSTACK_ENV_FILE="+envFile)
	b := &bootedServer{addr: addr, cmd: srv, out: &syncBuffer{}, done: make(chan error, 1)}
	srv.Stdout, srv.Stderr = b.out, b.out
	// A process group of its own, so the cleanup's kill takes every git
	// the server started with it: a git a boot-time job runs (the daily
	// check, say) otherwise outlives the server and writes into the
	// folder the test is deleting.
	srv.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { b.done <- srv.Wait() }()
	t.Cleanup(func() {
		_ = syscall.Kill(-srv.Process.Pid, syscall.SIGKILL)
		<-b.done
	})
	return b
}

// waitReady polls the health check until the ready gate opens.
func (b *bootedServer) waitReady(t *testing.T) {
	t.Helper()
	// Startup includes demo-repo seeding (subprocess git), which can take
	// >10s on a loaded machine; poll on a generous deadline rather than a
	// fixed iteration count so the test doesn't flake under load.
	var lastErr error
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest("POST", "http://"+b.addr+"/api/v1/health", strings.NewReader("{}"))
		res, err := http.DefaultClient.Do(req)
		if err == nil {
			body, _ := io.ReadAll(res.Body)
			res.Body.Close()
			// The health check answers while the app database is
			// readied; the server is ready once its gate opens.
			if res.StatusCode == 200 && bytes.Contains(body, []byte(`"ready":true`)) {
				return
			}
			lastErr = fmt.Errorf("health %d: %s", res.StatusCode, body)
		} else {
			lastErr = err
		}
		select {
		case err := <-b.done:
			b.done <- err
			t.Fatalf("server exited: %v\n%s", err, b.out)
		case <-time.After(100 * time.Millisecond):
		}
	}
	t.Fatalf("server did not become ready: %v", lastErr)
}

// get fetches path and returns its status and body.
func (b *bootedServer) get(t *testing.T, path string) (int, string) {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Get("http://" + b.addr + path)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

func TestServeHealth(t *testing.T) {
	bootServer(t, "GITSTACK_DEV_AUTH=true").waitReady(t)
}

// The plan's boot test with no GitHub: no OAuth app and no dev auth, only
// passkeys on an https domain. The server starts, and /login offers the
// passkey and no GitHub. (Hosted: a self-host with no users shows only the
// setup wizard, TestServeSelfHostShowsSetup.)
func TestServeBootsWithoutGitHub(t *testing.T) {
	b := bootServer(t, "GITSTACK_PUBLIC_URL=https://gitstack.test", "GITSTACK_HOSTED=true")
	b.waitReady(t)
	code, body := b.get(t, "/login")
	if code != http.StatusOK || !strings.Contains(body, "Sign in with passkey") || strings.Contains(body, "/auth/github/start") ||
		strings.Contains(body, "no sign-in method") {
		t.Fatalf("/login: %d\n%s", code, body)
	}
	if code, _ := b.get(t, "/auth/github/start"); code == http.StatusFound {
		t.Errorf("/auth/github/start answered %d without GitHub configured", code)
	}
	if !strings.Contains(b.out.String(), `"methods":"passkey"`) {
		t.Errorf("the boot log does not list the methods:\n%s", b.out)
	}
}

// A fresh self-host (no GITSTACK_HOSTED, no users) sends every visitor to
// the setup wizard and prints its token to the log, once its gate opens.
func TestServeSelfHostShowsSetup(t *testing.T) {
	b := bootServer(t, "GITSTACK_PUBLIC_URL=https://gitstack.test")
	b.waitReady(t)
	if code, _ := b.get(t, "/login"); code != http.StatusFound {
		t.Fatalf("/login: %d; want the redirect to /setup", code)
	}
	code, body := b.get(t, "/setup")
	if code != http.StatusOK || !strings.Contains(body, "data-setup-token") {
		t.Fatalf("/setup: %d\n%s", code, body)
	}
	if !strings.Contains(b.out.String(), "https://gitstack.test/setup and enter this setup token: ") {
		t.Errorf("the boot log does not print the setup token:\n%s", b.out)
	}
}

// A self-host whose GITSTACK_SETUP_TOKEN is too short to use starts: its
// log names the variable as an error, never the value, and /setup refuses
// every token until it is fixed.
func TestServeSelfHostWithAShortSetupTokenStarts(t *testing.T) {
	const short = "letmein-letmein"
	b := bootServer(t, "GITSTACK_PUBLIC_URL=https://gitstack.test", "GITSTACK_SETUP_TOKEN="+short)
	b.waitReady(t)
	out := b.out.String()
	if !strings.Contains(out, `"level":"ERROR"`) || !strings.Contains(out, "setup is refused until GITSTACK_SETUP_TOKEN is fixed") || strings.Contains(out, short) {
		t.Fatalf("want an error naming GITSTACK_SETUP_TOKEN and not its value:\n%s", out)
	}
	if code, body := b.get(t, "/setup"); code != http.StatusOK || !strings.Contains(body, "data-setup-token-refused") {
		t.Fatalf("/setup: %d\n%s", code, body)
	}
}

// Production's shape, GitHub and an https domain, boots as before: /login
// leads with GitHub, passkeys under it.
func TestServeBootsWithGitHub(t *testing.T) {
	b := bootServer(t,
		"GITSTACK_PUBLIC_URL=https://gitstack.test",
		"GITSTACK_HOSTED=true",
		"GITSTACK_GH_CLIENT_ID=Iv1.boot-test",
		"GITSTACK_GH_CLIENT_SECRET=boot-test-secret",
		"GITSTACK_GH_CALLBACK_URL=https://gitstack.test/auth/github/callback",
	)
	b.waitReady(t)
	code, body := b.get(t, "/login")
	gh, pk := strings.Index(body, "Sign in with GitHub"), strings.Index(body, "Sign in with passkey")
	if code != http.StatusOK || gh < 0 || pk < gh || !strings.Contains(body, "/auth/github/start") {
		t.Fatalf("/login: %d\n%s", code, body)
	}
	if code, _ := b.get(t, "/auth/github/start"); code != http.StatusFound {
		t.Errorf("/auth/github/start answered %d; want the redirect to GitHub", code)
	}
}

// GitHub sign-in on the sandbox's stand-in for GitHub boots only beside dev
// login: without it the httpapi node refuses to start, and with it /login
// offers GitHub, whose start goes to the stand-in's page on this server.
func TestServeLocalGitHubOAuth(t *testing.T) {
	b := bootServer(t, "GITSTACK_PUBLIC_URL=https://gitstack.test", "GITSTACK_GH_OAUTH_MODE=local")
	select {
	case err := <-b.done:
		b.done <- err
		if err == nil || !strings.Contains(b.out.String(), "GITSTACK_GH_OAUTH_MODE=local requires GITSTACK_DEV_AUTH=true") {
			t.Fatalf("exit %v\n%s", err, b.out)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the server started the stand-in without dev login:\n%s", b.out)
	}

	b = bootServer(t, "GITSTACK_GH_OAUTH_MODE=local", "GITSTACK_DEV_AUTH=true", "GITSTACK_HOSTED=true")
	b.waitReady(t)
	if code, body := b.get(t, "/login"); code != http.StatusOK || !strings.Contains(body, "/auth/github/start") {
		t.Fatalf("/login: %d\n%s", code, body)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Get("http://" + b.addr + "/auth/github/start")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if loc := res.Header.Get("Location"); res.StatusCode != http.StatusFound || !strings.HasPrefix(loc, "/_dev/github/login/oauth/authorize?") {
		t.Errorf("/auth/github/start = %d -> %q; want the stand-in's page", res.StatusCode, loc)
	}
}

// A server no one could sign in to refuses to start, naming the fixes.
func TestServeRefusesWithNoSignInMethod(t *testing.T) {
	b := bootServer(t, "GITSTACK_PUBLIC_URL=http://10.0.0.5:3000")
	select {
	case err := <-b.done:
		b.done <- err
		if err == nil || !strings.Contains(b.out.String(), "no_sign_in_method") || !strings.Contains(b.out.String(), "GITSTACK_OIDC_ISSUER") {
			t.Fatalf("exit %v\n%s", err, b.out)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the server did not refuse to start:\n%s", b.out)
	}
}

// The server boots with any one usable sign-in method, GitHub or not,
// and refuses only when there is none.
func TestRequireAuthConfigured(t *testing.T) {
	github := config.GitHubOAuthConfig{ClientID: "Iv1.abc", ClientSecret: "shh", CallbackURL: "https://gs.dev/auth/github/callback"}
	oidc := config.OIDCConfig{Issuer: "https://sso.example", ClientID: "gitstack"}
	for _, tc := range []struct {
		name    string
		cfg     config.Config
		methods []string
		refuse  string
	}{
		{name: "nothing", refuse: "no_sign_in_method"},
		{name: "a public URL on an IP address", cfg: config.Config{CanonicalPublicURL: "http://10.0.0.5:3000"},
			refuse: "passkeys are off for GITSTACK_PUBLIC_URL: public URL host is an IP address"},
		{name: "a public URL over http", cfg: config.Config{CanonicalPublicURL: "http://gitstack.lan"},
			refuse: "public URL is not https"},
		// Production: GitHub and an https domain.
		{name: "production", cfg: config.Config{GitHubOAuth: github, CanonicalPublicURL: "https://gitstack.sh"},
			methods: []string{"passkey", "github"}},
		{name: "GitHub alone", cfg: config.Config{GitHubOAuth: github}, methods: []string{"github"}},
		{name: "passkeys on a domain", cfg: config.Config{CanonicalPublicURL: "https://gitstack.example"}, methods: []string{"passkey"}},
		{name: "passkeys through an SSH tunnel", cfg: config.Config{CanonicalPublicURL: "http://localhost:8080"}, methods: []string{"passkey"}},
		{name: "OIDC on an IP address", cfg: config.Config{OIDC: oidc, CanonicalPublicURL: "https://10.0.0.5"}, methods: []string{"oidc"}},
		{name: "dev auth", cfg: config.Config{Auth: config.AuthConfig{DevAuth: true}}, methods: []string{"dev"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := requireAuthConfigured(&tc.cfg, signInMethodsFor(&tc.cfg, false))
			if tc.refuse != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refuse) {
					t.Fatalf("requireAuthConfigured = %v; want a refusal with %q", err, tc.refuse)
				}
				for _, fix := range []string{"GITSTACK_GH_CLIENT_ID", "GITSTACK_OIDC_ISSUER", "https and a domain name", "http://localhost:<port>", "GITSTACK_DEV_AUTH=true"} {
					if !strings.Contains(err.Error(), fix) {
						t.Errorf("the refusal does not name %q: %v", fix, err)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("requireAuthConfigured: %v; want nil", err)
			}
			if got := signInMethodsFor(&tc.cfg, false).Names; strings.Join(got, ",") != strings.Join(tc.methods, ",") {
				t.Errorf("methods = %v; want %v", got, tc.methods)
			}
		})
	}
}

// Passkeys alone with passkey signup off boot, with a warning: nobody can
// create an account.
func TestSignInWarning(t *testing.T) {
	passkeysOnly := config.Config{CanonicalPublicURL: "https://gitstack.example"}
	if w := signInWarning(&passkeysOnly, signInMethodsFor(&passkeysOnly, false)); !strings.Contains(w, "GITSTACK_PASSKEY_SIGNUP is off") {
		t.Errorf("passkeys only, signup off: warning %q", w)
	}
	passkeysOnly.Auth.PasskeySignup = true
	if w := signInWarning(&passkeysOnly, signInMethodsFor(&passkeysOnly, false)); w != "" {
		t.Errorf("passkeys only, signup on: warning %q; want none", w)
	}
	prod := config.Config{CanonicalPublicURL: "https://gitstack.sh", GitHubOAuth: config.GitHubOAuthConfig{ClientID: "Iv1.abc"}}
	if w := signInWarning(&prod, signInMethodsFor(&prod, false)); w != "" {
		t.Errorf("production: warning %q; want none", w)
	}
}

func TestEnforceDevAuthBoundariesAllowsDisabled(t *testing.T) {
	cfg := &config.Config{Auth: config.AuthConfig{DevAuth: false}}
	if err := enforceDevAuthBoundaries(cfg); err != nil {
		t.Errorf("dev_auth=false: err=%v; want nil", err)
	}
}

func TestEnforceDevAuthBoundariesAllowsDevAuthLocally(t *testing.T) {
	clearRailwayEnv(t)
	for _, u := range []string{"http://localhost:8080", "https://127.0.0.1:21953", "http://[::1]:8080", "http://app.localhost"} {
		cfg := &config.Config{PublicURL: u, Listen: "127.0.0.1:8080", Auth: config.AuthConfig{DevAuth: true}}
		if err := enforceDevAuthBoundaries(cfg); err != nil {
			t.Errorf("dev_auth=true at %s: err=%v; want nil", u, err)
		}
	}
	for _, listen := range []string{"127.0.0.1:0", "127.0.0.2:8080", "[::1]:8080", "localhost:8080", "LOCALHOST:8080"} {
		cfg := &config.Config{PublicURL: "http://localhost:8080", Listen: listen, Auth: config.AuthConfig{DevAuth: true}}
		if err := enforceDevAuthBoundaries(cfg); err != nil {
			t.Errorf("dev_auth=true listening on %s: err=%v; want nil", listen, err)
		}
	}
}

// Dev login on a listen address the network can reach is refused, even
// with a loopback public URL: the URL is only what links say, and the
// default listen address (0.0.0.0:<port>) takes connections from anywhere.
func TestEnforceDevAuthBoundariesRefusesANetworkListenAddress(t *testing.T) {
	clearRailwayEnv(t)
	for _, listen := range []string{"", "0.0.0.0:8080", ":8080", "[::]:8080", "192.168.1.20:8080", "10.0.0.5:8080",
		"app.localhost:8080", "localhost.example.com:8080", "127.0.0.1", "not an address"} {
		cfg := &config.Config{PublicURL: "http://127.0.0.1:8080", Listen: listen, Auth: config.AuthConfig{DevAuth: true}}
		err := enforceDevAuthBoundaries(cfg)
		if err == nil || !strings.Contains(err.Error(), "GITSTACK_LISTEN") {
			t.Errorf("dev_auth=true listening on %q: err=%v; want a refusal naming GITSTACK_LISTEN", listen, err)
		}
	}
}

// Dev login at a URL off this machine is refused, wherever it runs.
func TestEnforceDevAuthBoundariesRefusesAPublicURL(t *testing.T) {
	clearRailwayEnv(t)
	for _, u := range []string{"https://git.example.com", "http://192.168.1.20:8080", "http://localhost.example.com"} {
		cfg := &config.Config{PublicURL: u, Listen: "127.0.0.1:8080", Auth: config.AuthConfig{DevAuth: true}}
		if err := enforceDevAuthBoundaries(cfg); err == nil || !strings.Contains(err.Error(), "GITSTACK_PUBLIC_URL") {
			t.Errorf("dev_auth=true at %s: err=%v; want a refusal naming GITSTACK_PUBLIC_URL", u, err)
		}
	}
}

func TestEnforceDevAuthBoundariesRefusesDevAuthOnRailway(t *testing.T) {
	clearRailwayEnv(t)
	t.Setenv("RAILWAY_PROJECT_ID", "proj")
	cfg := &config.Config{Auth: config.AuthConfig{DevAuth: true}}
	if err := enforceDevAuthBoundaries(cfg); err == nil {
		t.Errorf("dev_auth=true + Railway env: nil error; want refusal")
	}
}

func clearRailwayEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"RAILWAY_PROJECT_ID",
		"RAILWAY_ENVIRONMENT_ID",
		"RAILWAY_ENVIRONMENT_NAME",
		"RAILWAY_SERVICE_ID",
		"RAILWAY_DEPLOYMENT_ID",
		"RAILWAY_REPLICA_ID",
	} {
		t.Setenv(key, "")
	}
}

func TestMintDeviceTokenActionRefusesWhenDevAuthDisabled(t *testing.T) {
	cfg := &config.Config{Auth: config.AuthConfig{DevAuth: false}}
	var buf bytes.Buffer
	err := mintDeviceTokenAction(t.Context(), cfg, "joel", "test-cli", false, false, "", &buf)
	if err == nil {
		t.Fatal("nil error; want refusal")
	}
	if got := err.Error(); got != "dev mint-device-token requires GITSTACK_DEV_AUTH=true" {
		t.Errorf("error = %q; want exact spec message", got)
	}
	if buf.Len() != 0 {
		t.Errorf("buf non-empty on refusal: %q", buf.String())
	}
}

// A repo or account in a namespace the server now reserves for its own
// routes (it predates the reservation) does not hold the server back: it
// starts and serves, logs an error naming them, and answers 404 for that
// namespace's pages, while the rest of the site works.
func TestServeStartsWithAReservedNamespaceRepo(t *testing.T) {
	url := pgtest.Fresh(t)
	sqlDB, err := db.Open(t.Context(), url, db.Options{MaxConns: 2})
	if err != nil {
		t.Fatal(err)
	}
	registry.NewPostgresStore(sqlDB).SeedForTest(registry.Repo{ID: repotest.ID("auth", "panel"), Namespace: "auth", Name: "panel",
		OwnerULID: "01HZAAAAAAAAAAAAAAAAAAAAAA", CreatedAt: "2026-05-22T00:00:00Z", Visibility: registry.VisibilityPublic})
	if err := users.NewPostgresStore(sqlDB).Add(t.Context(), users.User{ULID: "01HZBBBBBBBBBBBBBBBBBBBBBB", Handle: "hooks", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	sqlDB.Close()
	b := bootServerOn(t, url, "GITSTACK_DEV_AUTH=true")
	b.waitReady(t)
	out := b.out.String()
	if !strings.Contains(out, `"level":"ERROR"`) || !strings.Contains(out, "auth/panel") || !strings.Contains(out, "@hooks") {
		t.Fatalf("no error naming auth/panel and @hooks:\n%s", out)
	}
	if code, _ := b.get(t, "/auth/panel"); code != http.StatusNotFound {
		t.Errorf("/auth/panel = %d; want 404", code)
	}
	if code, _ := b.get(t, "/login"); code != http.StatusOK {
		t.Errorf("/login = %d; want 200", code)
	}
}
