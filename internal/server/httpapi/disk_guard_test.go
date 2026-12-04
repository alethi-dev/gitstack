package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// fakeDiskGuard returns a guard whose statfs reading is driven by the test:
// *free is read on every refresh (ttl 0 disables caching).
func fakeDiskGuard(minFree int64, free *uint64) *diskGuard {
	g := newDiskGuard("/fake/data", minFree)
	g.ttl = 0
	g.usage = func(string) (uint64, uint64, error) {
		return 100 << 30, *free, nil
	}
	return g
}

func TestDiskGuardLowAndAutoRecovery(t *testing.T) {
	t.Parallel()
	free := uint64(1 << 30)
	g := fakeDiskGuard(512<<20, &free)
	if g.low() {
		t.Fatal("guard low with 1 GiB free and a 512 MiB mark")
	}
	free = 100 << 20
	if !g.low() {
		t.Fatal("guard not low with 100 MiB free and a 512 MiB mark")
	}
	// Recovery is automatic: space freed, next reading lifts the refusal.
	free = 2 << 30
	if g.low() {
		t.Fatal("guard still low after free space recovered")
	}
}

func TestDiskGuardCachesWithinTTL(t *testing.T) {
	t.Parallel()
	calls := 0
	g := newDiskGuard("/fake/data", 512<<20)
	g.usage = func(string) (uint64, uint64, error) {
		calls++
		return 100 << 30, 10 << 30, nil
	}
	for i := 0; i < 5; i++ {
		g.low()
	}
	if calls != 1 {
		t.Errorf("statfs calls = %d within TTL; want 1", calls)
	}
}

func TestDiskGuardFailsOpen(t *testing.T) {
	t.Parallel()
	g := newDiskGuard("/fake/data", 512<<20)
	g.ttl = 0
	g.usage = func(string) (uint64, uint64, error) {
		return 0, 0, errors.New("statfs exploded")
	}
	if g.low() {
		t.Fatal("guard low on statfs error; must fail open")
	}
}

func TestDiskGuardDisabled(t *testing.T) {
	t.Parallel()
	free := uint64(0) // no space at all
	if g := fakeDiskGuard(0, &free); g.low() {
		t.Fatal("guard with MinFreeBytes=0 must never report low")
	}
	var nilGuard *diskGuard
	if nilGuard.low() {
		t.Fatal("nil guard must never report low")
	}
	if _, _, err := nilGuard.stats(); err != nil {
		t.Fatalf("nil guard stats err = %v; want nil", err)
	}
}

// TestDiskGuardCanFit: the pre-clone headroom check refuses a write whose
// size would drop the volume below the low-water mark, and fails open for
// unknown sizes, disabled or nil guards, and statfs errors (the same
// posture as low()).
func TestDiskGuardCanFit(t *testing.T) {
	t.Parallel()
	free := uint64(1 << 30) // 1 GiB free
	g := fakeDiskGuard(512<<20, &free)
	if !g.canFit(100 << 20) {
		t.Error("100 MiB into 1 GiB free with a 512 MiB mark must fit")
	}
	if g.canFit(600 << 20) {
		t.Error("600 MiB into 1 GiB free with a 512 MiB mark must not fit (it would breach the mark)")
	}
	if !g.canFit(0) {
		t.Error("unknown size (0) must fail open")
	}
	if disabled := fakeDiskGuard(0, &free); !disabled.canFit(1 << 40) {
		t.Error("disabled guard must always report fitting")
	}
	var nilGuard *diskGuard
	if !nilGuard.canFit(1 << 40) {
		t.Error("nil guard must always report fitting")
	}
	errG := newDiskGuard("/fake/data", 512<<20)
	errG.ttl = 0
	errG.usage = func(string) (uint64, uint64, error) { return 0, 0, errors.New("statfs exploded") }
	if !errG.canFit(1 << 20) {
		t.Error("statfs error must fail open")
	}
}

// forceLowDisk swaps srv's guard for one pinned below the low-water mark.
func forceLowDisk(t *testing.T, srv *Server) {
	t.Helper()
	g := newDiskGuard(srv.cfg.RepoRoot, 512<<20)
	g.ttl = time.Hour
	g.usage = func(string) (uint64, uint64, error) {
		return 100 << 30, 10 << 20, nil // 10 MiB free, mark at 512 MiB
	}
	srv.disk = g
}

// TestLowDiskRefusesReceivePackAllowsUploadPack pins the transport gate: with
// the volume below the mark, the push advertise and the RPC both return the
// read-only 503 with a clear message, while clone/fetch stays open.
func TestLowDiskRefusesReceivePackAllowsUploadPack(t *testing.T) {
	t.Parallel()
	srv, ts := newSizeCapGitTestServer(t, config.LimitsConfig{})
	forceLowDisk(t, srv)

	for _, target := range []struct{ method, path string }{
		{"GET", "/alice/demo.git/info/refs?service=git-receive-pack"},
		{"POST", "/alice/demo.git/git-receive-pack"},
	} {
		req, _ := http.NewRequest(target.method, ts.URL+target.path, strings.NewReader(""))
		req.Header.Set("Authorization", "Bearer "+aliceToken)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("%s %s status = %d; want 503. body=%s", target.method, target.path, res.StatusCode, body)
		}
		if !strings.Contains(string(body), "low on free space") {
			t.Errorf("%s body = %q; want the low-disk message", target.path, body)
		}
		if strings.Contains(string(body), "—") {
			t.Errorf("%s body contains an em-dash: %q", target.path, body)
		}
		if res.Header.Get("Retry-After") == "" {
			t.Errorf("%s: missing Retry-After on a transient 503", target.path)
		}
	}

	// Clone/fetch must keep working in read-only mode.
	req, _ := http.NewRequest("GET", ts.URL+"/alice/demo.git/info/refs?service=git-upload-pack", nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("upload-pack advertise status = %d; want 200 (reads stay open)", res.StatusCode)
	}
}

// TestLowDiskRecoveryReopensPushes: once free space rises above the mark, the
// same server accepts the advertise again with no restart.
func TestLowDiskRecoveryReopensPushes(t *testing.T) {
	t.Parallel()
	srv, ts := newSizeCapGitTestServer(t, config.LimitsConfig{})
	free := uint64(10 << 20)
	g := newDiskGuard(srv.cfg.RepoRoot, 512<<20)
	g.ttl = 0
	g.usage = func(string) (uint64, uint64, error) { return 100 << 30, free, nil }
	srv.disk = g

	get := func() int {
		req, _ := http.NewRequest("GET", ts.URL+"/alice/demo.git/info/refs?service=git-receive-pack", nil)
		req.Header.Set("Authorization", "Bearer "+aliceToken)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if got := get(); got != http.StatusServiceUnavailable {
		t.Fatalf("low-disk advertise status = %d; want 503", got)
	}
	free = 5 << 30
	if got := get(); got != http.StatusOK {
		t.Fatalf("post-recovery advertise status = %d; want 200", got)
	}
}

// TestHealthReportsDisk: the public probe carries the data volume's numbers
// so an external uptime check can alert before the disk fills, and flips the
// disk component to "low" (while staying 200: reads still serve, and a
// platform restart cannot free space) once the guard trips.
func TestHealthReportsDisk(t *testing.T) {
	t.Parallel()
	srv, ts := newSizeCapGitTestServer(t, config.LimitsConfig{})
	free := uint64(5 << 30)
	g := newDiskGuard(srv.cfg.RepoRoot, 512<<20)
	g.ttl = 0
	g.usage = func(string) (uint64, uint64, error) { return 100 << 30, free, nil }
	srv.disk = g

	fetch := func() (int, map[string]any) {
		res, err := http.Get(ts.URL + "/api/v1/health")
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, readJSON(t, res)
	}

	status, out := fetch()
	if status != http.StatusOK {
		t.Fatalf("status = %d; want 200", status)
	}
	if out["disk"] != "ok" {
		t.Errorf("disk = %v; want ok", out["disk"])
	}
	if got, _ := out["disk_free_bytes"].(float64); got != float64(5<<30) {
		t.Errorf("disk_free_bytes = %v; want %d", out["disk_free_bytes"], uint64(5<<30))
	}
	if got, _ := out["disk_total_bytes"].(float64); got != float64(100<<30) {
		t.Errorf("disk_total_bytes = %v; want %d", out["disk_total_bytes"], uint64(100<<30))
	}
	if got, _ := out["disk_used_pct"].(float64); got != 95 {
		t.Errorf("disk_used_pct = %v; want 95", out["disk_used_pct"])
	}

	free = 100 << 20 // below the 512 MiB mark
	status, out = fetch()
	if status != http.StatusOK {
		t.Fatalf("low-disk status = %d; want 200 (low disk must not fail the probe)", status)
	}
	if out["disk"] != "low" {
		t.Errorf("disk = %v; want low", out["disk"])
	}
}

// TestLowDiskRefusesLandEvenForAdmin: review landing writes to the repo like
// a push, so it gates on low disk too, and unlike the plan gates there is no
// site-admin bypass (the limit is physical).
func TestLowDiskRefusesLandEvenForAdmin(t *testing.T) {
	t.Parallel()
	srv, ts := newReadOnlyLandTestServer(t, 0) // under quota: plan gate stays open
	forceLowDisk(t, srv)

	for _, tok := range []string{aliceToken, adminToken} {
		res := doAuthPOST(t, ts, "/api/v1/repos/alice/demo/reviews/R1/land", `{}`, tok)
		if res.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("land status = %d for token %q; want 503", res.StatusCode, tok)
		}
		body := readJSON(t, res)
		errBody, _ := body["error"].(map[string]any)
		if errBody["code"] != "storage_readonly" {
			t.Errorf("error.code = %v; want storage_readonly", errBody["code"])
		}
	}
}

// TestLowDiskSkipsAutomergeLand: automerge lands bypass the HTTP land
// handler, so the evaluator itself must skip while the volume is below the
// mark; the stack stays open for the next trigger.
func TestLowDiskSkipsAutomergeLand(t *testing.T) {
	t.Parallel()
	_, srv, _, am := newAutomergeServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	mustAddRepoWriter(t, srv, "tester", "demo", "01HBBBBBBBBBBBBBBBBBBBBBBB")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	seedLandableStack(t, bare, base, 2)
	coverBranch(t, bare, "R2")
	if err := am.SetEnabled(context.Background(), "tester", "demo", "feat", true, time.Now()); err != nil {
		t.Fatal(err)
	}
	forceLowDisk(t, srv)

	srv.evaluateAutomerge(context.Background(), "tester", "demo", "feat")
	if s := reviewStatus(t, bare, "R1"); s != store.StatusOpen {
		t.Fatalf("R1 status %q after low-disk automerge pass; want open", s)
	}

	// Space frees: the same evaluation lands the stack.
	srv.disk = newDiskGuard("", 0)
	srv.evaluateAutomerge(context.Background(), "tester", "demo", "feat")
	if s := reviewStatus(t, bare, "R1"); s != store.StatusLanded {
		t.Fatalf("R1 status %q after recovery; want landed", s)
	}
}

// TestGitHubImportRefusedWhenReportedSizeWontFit: an import whose reported
// size cannot fit above the volume's low-water mark is refused with 507
// before a byte of it is cloned, leaving nothing on disk (#198). The volume
// is NOT yet below the mark here (the entry gate passes); only the repo's
// own reported size makes it unfittable.
func TestGitHubImportRefusedWhenReportedSizeWontFit(t *testing.T) {
	t.Parallel()
	upstreamRoot := t.TempDir()
	seedOversizedUpstream(t, filepath.Join(upstreamRoot, "alice", "upstream.git"))

	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{
		Mode: "local", LocalRepoRoot: upstreamRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.cfg.GitHubApp.Mode = "local" // the import asks the fake GitHub with the user's token
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)
	// 10 KiB of headroom above the mark: enough for the entry low() gate to
	// pass, not enough for the ~64 KiB the local provider reports.
	free := uint64(512<<20 + 10<<10)
	srv.disk = fakeDiskGuard(512<<20, &free)

	entriesBefore, err := os.ReadDir(srv.cfg.RepoRoot)
	if err != nil {
		t.Fatal(err)
	}
	res := doAuthPOST(t, ts, "/api/v1/repos/import/github",
		`{"github_owner":"alice","github_repo":"upstream"}`, aliceToken)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusInsufficientStorage {
		t.Fatalf("status = %d; want 507. body=%s", res.StatusCode, body)
	}
	if !strings.Contains(string(body), "insufficient_storage") {
		t.Errorf("body missing code=insufficient_storage: %s", body)
	}
	if strings.Contains(string(body), "—") {
		t.Errorf("body contains an em-dash: %q", body)
	}
	entriesAfter, err := os.ReadDir(srv.cfg.RepoRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entriesAfter) != len(entriesBefore) {
		t.Errorf("repo root entries changed from %d to %d; a refused import must touch nothing on disk",
			len(entriesBefore), len(entriesAfter))
	}
}

// TestLowDiskRefusesGitHubImport: the import path (the largest single write)
// refuses before any GitHub-side work while the volume is below the mark.
func TestLowDiskRefusesGitHubImport(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{
		Mode: "local", LocalRepoRoot: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)
	forceLowDisk(t, srv)

	res := doAuthPOST(t, ts, "/api/v1/repos/import/github",
		`{"github_owner":"alice","github_repo":"upstream"}`, aliceToken)
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("import status = %d; want 503", res.StatusCode)
	}
	body := readJSON(t, res)
	errBody, _ := body["error"].(map[string]any)
	if errBody["code"] != "storage_readonly" {
		t.Errorf("error.code = %v; want storage_readonly", errBody["code"])
	}
}

// The guard watches the disk the repo caches are on, the storage core's
// folder, and reads it through the nearest folder that exists yet: the
// core makes its folder after the server is built.
func TestDiskGuardWatchesTheCacheDisk(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t)
	if want := srv.cfg.Storage.CoreFolder(); srv.disk.path != want {
		t.Fatalf("the guard watches %q, want the core's folder %q", srv.disk.path, want)
	}
	root := t.TempDir()
	missing := filepath.Join(root, "scratch", "core")
	if got := existingDir(missing); got != root {
		t.Fatalf("existingDir(%q) = %q, want %q", missing, got, root)
	}
	if err := os.MkdirAll(missing, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := existingDir(missing); got != missing {
		t.Fatalf("existingDir of a folder that exists = %q, want it", got)
	}
}
