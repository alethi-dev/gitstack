package httpapi

import (
	"context"
	"encoding/json"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/protocol"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/laneci"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// newTestServer builds a server seeded with one tester user (token
// "test-token") and an admin user (token "admin-token"). Callers that need a
// repo should call mustCreateRepo(t, srv, "tester", "<name>") afterwards.
func newTestServer(t *testing.T) (*httptest.Server, *Server) {
	t.Helper()
	dir := repocachetest.Root(t)
	// Hosted, as production is: the marketing routes are mounted.
	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: dir, Hosted: true}
	sqlDB := dbtest.Open(t)
	us := users.NewSQLiteStore(sqlDB)
	uid, _ := ulid.New()
	testerUser := users.User{
		ULID:        uid,
		Handle:      "tester",
		DisplayName: "tester",
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	if err := us.Add(context.Background(), testerUser); err != nil {
		t.Fatal(err)
	}
	adminUID, _ := ulid.New()
	adminU := users.User{
		ULID:        adminUID,
		Handle:      "root",
		DisplayName: "root",
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
		IsAdmin:     true,
	}
	if err := us.Add(context.Background(), adminU); err != nil {
		t.Fatal(err)
	}
	rps := registry.NewSQLiteStore(sqlDB)
	sess := sessions.NewStore(nil)
	// "tester" isn't in tokenFor; seed its device directly with the
	// plaintext "test-token" mapped to a fresh hash so the suite's
	// historical Bearer-tests still work, plus the "root" admin via
	// seedDevicesForUsers (which knows about adminToken).
	ds := seedDevicesForUsers(t, []users.User{adminU}, sqlDB)
	devULID, _ := ulid.New()
	if err := ds.Create(context.Background(), devices.Device{
		ULID: devULID, UserULID: uid, Name: "tester-device",
		TokenHash: auth.HashToken("test-token"),
		CreatedAt: testerUser.CreatedAt,
	}); err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg, "test-token", us, rps, sess, ds, nil)
	if err != nil {
		t.Fatal(err)
	}
	wireTestSizes(s, sqlDB)
	s.laneCI = laneci.New(sqlDB)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts, s
}

// TestHealthIsAnonymous pins that /api/v1/health is intentionally ungated
// so health probes can run without credentials.
func TestHealthIsAnonymous(t *testing.T) {
	t.Parallel()
	ts, _ := newTestServer(t)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		req, _ := http.NewRequest(method, ts.URL+"/api/v1/health", strings.NewReader("{}"))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("%s status = %d; want 200 (health is ungated)", method, res.StatusCode)
		}
	}
}

func TestMarketingSubscribeRejectsInvalidEmail(t *testing.T) {
	t.Parallel()
	ts, _ := newTestServer(t)
	res, err := http.Post(ts.URL+"/api/subscribe", "application/json", strings.NewReader(`{"email":"nope"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("status = %d; want 400: %s", res.StatusCode, body)
	}
}

func TestHealthOK(t *testing.T) {
	t.Parallel()
	ts, _ := newTestServer(t)
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/health", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer test-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("status %d: %s", res.StatusCode, body)
	}
	var out map[string]any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	// The build's version, the one every response's X-GS-Server-Version
	// names.
	if out["version"] != buildinfo.Version || res.Header.Get(protocol.HeaderServer) != buildinfo.Version {
		t.Errorf("version %v, %s %q; want the build's %q", out["version"], protocol.HeaderServer, res.Header.Get(protocol.HeaderServer), buildinfo.Version)
	}
}

func TestHealthChecksConfiguredHookSocket(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	dir, err := os.MkdirTemp("/tmp", "gitstack-health-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "hooks.sock")
	srv.cfg.Socket = sock

	res, err := http.Get(ts.URL + "/api/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status with missing hook socket = %d; want 503", res.StatusCode)
	}

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	res, err = http.Get(ts.URL + "/api/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("status with live hook socket = %d; want 200: %s", res.StatusCode, body)
	}
	var out map[string]any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out["hooks"] != "ok" {
		t.Fatalf("hooks = %q; want ok", out["hooks"])
	}
	if _, leaked := out["hook_socket"]; leaked {
		t.Fatalf("health response leaks hook_socket path: %v", out)
	}
}

// TestHealthFailureHidesInternalDetail pins #143: the unauthenticated health
// endpoint reports component status plus a generic reason only — never raw
// driver errors or filesystem/socket paths.
func TestHealthFailureHidesInternalDetail(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)

	// Break every probed component: a closed DB handle, a missing repo root,
	// and a missing hook socket.
	brokenDB := dbtest.Open(t)
	_ = brokenDB.Close()
	srv.WithAdminDB(brokenDB)
	repoRoot := filepath.Join(t.TempDir(), "missing-repo-root")
	srv.cfg.RepoRoot = repoRoot
	sock := filepath.Join(t.TempDir(), "missing", "hooks.sock")
	srv.cfg.Socket = sock

	res, err := http.Get(ts.URL + "/api/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d; want 503", res.StatusCode)
	}
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)

	// Sensitive internal detail must never reach an anonymous caller: the
	// configured paths, path fragments, and raw driver/syscall error text.
	for _, leak := range []string{
		repoRoot,
		sock,
		"missing-repo-root",
		"hooks.sock",
		"hook_socket",
		"no such file",
		"database is closed",
		"not a directory",
	} {
		if strings.Contains(body, leak) {
			t.Errorf("health response leaks %q:\n%s", leak, body)
		}
	}

	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	for _, comp := range []string{"db", "repos", "hooks"} {
		if out[comp] != "down" {
			t.Errorf("%s = %q; want down", comp, out[comp])
		}
	}
	if out["error"] != "component unavailable" {
		t.Errorf("error = %q; want the generic %q", out["error"], "component unavailable")
	}
	// The response shape is closed: exactly the stable keys, nothing else.
	// The disk_* keys (#198) are bare volume numbers for external alerting;
	// they carry no paths or driver detail. via_trusted_proxy is a yes or
	// no about the asking request alone.
	for k := range out {
		switch k {
		case "version", "db", "repos", "hooks", "error",
			"disk", "disk_total_bytes", "disk_free_bytes", "disk_used_pct", "via_trusted_proxy":
		default:
			t.Errorf("unexpected key %q in health response: %v", k, out)
		}
	}
}

func TestHealthAcceptsBasicWithTokenAsPassword(t *testing.T) {
	t.Parallel()
	ts, _ := newTestServer(t)
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/health", strings.NewReader("{}"))
	req.SetBasicAuth("ignored", "test-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 200 {
		t.Fatalf("status = %d", res.StatusCode)
	}
}

func TestHealthRejectsBasicWrongPassword(t *testing.T) {
	t.Parallel()
	ts, _ := newTestServer(t)
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/health", strings.NewReader("{}"))
	req.SetBasicAuth("ignored", "wrong")
	res, _ := http.DefaultClient.Do(req)
	if res.StatusCode != 401 {
		t.Fatalf("status = %d", res.StatusCode)
	}
}

func TestRepoCreateDefaultLeavesMainUnborn(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	body := strings.NewReader(`{"namespace":"tester","name":"restore"}`)
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/repos", body)
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/json")
	res, _ := http.DefaultClient.Do(req)
	if res.StatusCode != 200 {
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		t.Fatalf("status = %d: %s", res.StatusCode, body)
	}
	res.Body.Close()
	bare := registeredBare(t, srv, "tester", "restore")
	if out, err := exec.Command("git", "--git-dir", bare, "rev-parse", "--verify", "refs/heads/main").CombinedOutput(); err == nil {
		t.Fatalf("main exists in default-empty repo: %s", out)
	}
}

func TestRepoCreateSeedCreatesMain(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	body := strings.NewReader(`{"namespace":"tester","name":"seeded","seed":true}`)
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/repos", body)
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/json")
	res, _ := http.DefaultClient.Do(req)
	if res.StatusCode != 200 {
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		t.Fatalf("status = %d: %s", res.StatusCode, body)
	}
	res.Body.Close()
	bare := registeredBare(t, srv, "tester", "seeded")
	if out, err := exec.Command("git", "--git-dir", bare, "rev-parse", "--verify", "refs/heads/main").CombinedOutput(); err != nil {
		t.Fatalf("main missing in seeded repo: %v\n%s", err, out)
	}
}

func TestRepoCreateRejectsBadName(t *testing.T) {
	t.Parallel()
	ts, _ := newTestServer(t)
	body := strings.NewReader(`{"namespace":"tester","name":"../escape"}`)
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/repos", body)
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/json")
	res, _ := http.DefaultClient.Do(req)
	if res.StatusCode != 400 {
		t.Fatalf("status = %d", res.StatusCode)
	}
}

// Sanity check: filesystem layout — Task 9 makes Create take (root, ns, name)
// and the file ends up under <root>/<ns>/<name>.git/HEAD.
func TestRepoFilesystemLayoutFromHelper(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	_ = ts
	mustCreateRepo(t, srv, "tester", "demo")
	if _, err := os.Stat(filepath.Join(registeredBare(t, srv, "tester", "demo"), "HEAD")); err != nil {
		t.Fatalf("repo not created: %v", err)
	}
}

// redactedPath must scrub the raw invite token from /invite/<token> (it is a
// live credential; only its hash is stored) while leaving every other path
// untouched.
func TestRedactedPath(t *testing.T) {
	t.Parallel()
	cases := []struct {
		path string
		want string
	}{
		{"/invite/abc123", "/invite/<redacted>"},
		{"/login", "/login"},
		{"/tester/demo", "/tester/demo"},
	}
	for _, tc := range cases {
		r := httptest.NewRequest("GET", tc.path, nil)
		if got := redactedPath(r); got != tc.want {
			t.Errorf("redactedPath(%q) = %q; want %q", tc.path, got, tc.want)
		}
	}
}
