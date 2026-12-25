package httpapi

import (
	"context"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func newGitTestServer(t *testing.T) (*httptest.Server, string) {
	root := repocachetest.Root(t)
	if err := repotest.CreateWithOptions(root, "tester", "demo", repo.CreateOptions{Seed: true}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: root}
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	uid, _ := ulid.New()
	testerU := users.User{
		ULID: uid, Handle: "tester", DisplayName: "tester",
		CreatedAt: "2026-05-19T00:00:00Z",
	}
	if err := us.Add(context.Background(), testerU); err != nil {
		t.Fatal(err)
	}
	rps := registry.NewPostgresStore(sqlDB)
	if err := rps.Create(context.Background(), registry.Repo{
		ID:        repotest.ID("tester", "demo"),
		Namespace: "tester", Name: "demo", OwnerULID: uid,
		CreatedAt: "2026-05-19T00:00:00Z", Visibility: registry.VisibilityPrivate,
	}); err != nil {
		t.Fatal(err)
	}
	sess := sessions.NewStore(nil)
	ds := devices.NewPostgresStore(sqlDB)
	devULID, _ := ulid.New()
	if err := ds.Create(context.Background(), devices.Device{
		ULID: devULID, UserULID: uid, Name: "tester-device",
		TokenHash: auth.HashToken("test-token"),
		CreatedAt: testerU.CreatedAt,
	}); err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg, "test-token", us, rps, sess, ds, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts, root
}

// newGitTestServerPublic builds a fresh git smart-HTTP server with the
// "tester/demo" repo set to Visibility="public". Mirrors newGitTestServer
// but seeds public visibility directly.
func newGitTestServerPublic(t *testing.T) (*httptest.Server, string) {
	root := repocachetest.Root(t)
	if err := repotest.CreateWithOptions(root, "tester", "demo", repo.CreateOptions{Seed: true}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Listen: "127.0.0.1:0", RepoRoot: root}
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	uid, _ := ulid.New()
	testerU := users.User{
		ULID: uid, Handle: "tester", DisplayName: "tester",
		CreatedAt: "2026-05-29T00:00:00Z",
	}
	if err := us.Add(context.Background(), testerU); err != nil {
		t.Fatal(err)
	}
	rps := registry.NewPostgresStore(sqlDB)
	if err := rps.Create(context.Background(), registry.Repo{
		ID:        repotest.ID("tester", "demo"),
		Namespace: "tester", Name: "demo", OwnerULID: uid,
		CreatedAt:  "2026-05-29T00:00:00Z",
		Visibility: registry.Visibility("public"),
	}); err != nil {
		t.Fatal(err)
	}
	sess := sessions.NewStore(nil)
	ds := devices.NewPostgresStore(sqlDB)
	devULID, _ := ulid.New()
	if err := ds.Create(context.Background(), devices.Device{
		ULID: devULID, UserULID: uid, Name: "tester-device",
		TokenHash: auth.HashToken("test-token"),
		CreatedAt: testerU.CreatedAt,
	}); err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg, "test-token", us, rps, sess, ds, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts, root
}

// TestAnonymousInfoRefsUploadPackOnPublicRepo: anonymous git-upload-pack
// on a PUBLIC repo returns 200 with no Basic challenge.
func TestAnonymousInfoRefsUploadPackOnPublicRepo(t *testing.T) {
	t.Parallel()
	ts, _ := newGitTestServerPublic(t)

	res, err := http.Get(ts.URL + "/tester/demo.git/info/refs?service=git-upload-pack")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("status = %d; want 200 (anonymous upload-pack on public); body=%s", res.StatusCode, b)
	}
	if c := res.Header.Get("WWW-Authenticate"); c != "" {
		t.Errorf("public-repo upload-pack sent challenge %q; want none", c)
	}
}

// TestAnonymousInfoRefsReceivePackOnPublicRepoChallenges: anonymous push
// to a PUBLIC repo still gets 401 + Basic. Public means readable, not
// writable; this passes regardless of Phase B.
func TestAnonymousInfoRefsReceivePackOnPublicRepoChallenges(t *testing.T) {
	t.Parallel()
	ts, _ := newGitTestServerPublic(t)
	res, err := http.Get(ts.URL + "/tester/demo.git/info/refs?service=git-receive-pack")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d; want 401 (anonymous push to public)", res.StatusCode)
	}
	if c := res.Header.Get("WWW-Authenticate"); !strings.Contains(c, "Basic") {
		t.Errorf("WWW-Authenticate = %q; want Basic challenge", c)
	}
}

// TestInfoRefsDeflectsHTMX pins that an htmx request for a ref
// advertisement (a boosted click on a link to it) gets no ref names to swap
// into the page, but a 204 with HX-Redirect to the same URL. Git never
// sends HX-Request.
func TestInfoRefsDeflectsHTMX(t *testing.T) {
	t.Parallel()
	ts, _ := newGitTestServerPublic(t)
	const path = "/tester/demo.git/info/refs?service=git-upload-pack"
	req, _ := http.NewRequest("GET", ts.URL+path, nil)
	req.Header.Set("HX-Request", "true")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent || res.Header.Get("HX-Redirect") != path || len(body) != 0 {
		t.Fatalf("htmx info/refs = %d, HX-Redirect %q, body %q; want 204 to %s and no body", res.StatusCode, res.Header.Get("HX-Redirect"), body, path)
	}
}

func TestInfoRefsUploadPack(t *testing.T) {
	t.Parallel()
	ts, _ := newGitTestServer(t)
	req, _ := http.NewRequest("GET",
		ts.URL+"/tester/demo.git/info/refs?service=git-upload-pack", nil)
	req.SetBasicAuth("gs", "test-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("status %d: %s", res.StatusCode, b)
	}
	if got := res.Header.Get("Content-Type"); got != "application/x-git-upload-pack-advertisement" {
		t.Errorf("Content-Type = %q", got)
	}
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), "refs/heads/main") {
		t.Errorf("expected main in advertisement: %s", body)
	}
}

func TestGitClonePushRoundTrip(t *testing.T) {
	t.Parallel()
	ts, _ := newGitTestServer(t)
	work := t.TempDir()

	url := strings.Replace(ts.URL, "http://", "http://gs:test-token@", 1) + "/tester/demo.git"
	if out, err := exec.Command("git", "clone", url, filepath.Join(work, "demo")).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}

	cwd := filepath.Join(work, "demo")
	runIn := func(args ...string) {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = cwd
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	runIn("git", "config", "user.email", "t@t")
	runIn("git", "config", "user.name", "t")
	if err := os.WriteFile(filepath.Join(cwd, "a.txt"), []byte("hello\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runIn("git", "add", "a.txt")
	runIn("git", "commit", "-m", "add a")
	runIn("git", "push", "origin", "HEAD:refs/heads/main")

	work2 := t.TempDir()
	if out, err := exec.Command("git", "clone", url, filepath.Join(work2, "demo")).CombinedOutput(); err != nil {
		t.Fatalf("re-clone: %v\n%s", err, out)
	}
	body, err := os.ReadFile(filepath.Join(work2, "demo", "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "hello\n" {
		t.Errorf("content = %q", body)
	}
}
