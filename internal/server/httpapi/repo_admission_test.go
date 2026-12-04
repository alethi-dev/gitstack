package httpapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// TestCreateImportPoolBoundsConcurrency is the #199 acceptance invariant at
// the pool level: N simultaneous create/import admissions never run more
// than MaxProcesses at once, and with queueing enabled the excess waits and
// completes instead of being rejected.
func TestCreateImportPoolBoundsConcurrency(t *testing.T) {
	t.Parallel()
	const cap = 3
	g := newGitGovernor(gitLimits{
		MaxProcesses:    cap,
		MaxPerRepo:      cap,
		MaxPerPrincipal: cap,
		MaxQueued:       64,
		QueueWait:       10 * time.Second,
	})

	var active, maxSeen atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			release, err := g.acquire(context.Background(),
				fmt.Sprintf("ns/repo-%d", i), fmt.Sprintf("user:u%d", i%8))
			if err != nil {
				t.Errorf("acquire %d: %v", i, err)
				return
			}
			cur := active.Add(1)
			for {
				m := maxSeen.Load()
				if cur <= m || maxSeen.CompareAndSwap(m, cur) {
					break
				}
			}
			time.Sleep(2 * time.Millisecond) // simulate the git work
			active.Add(-1)
			release()
		}(i)
	}
	wg.Wait()
	if got := maxSeen.Load(); got > cap {
		t.Errorf("observed %d concurrent admissions; cap is %d", got, cap)
	}
	if m := g.metrics(); m.Completed != 24 || m.Rejected != 0 || m.Active != 0 {
		t.Errorf("metrics = %+v; want Completed=24 Rejected=0 Active=0", m)
	}
}

// TestRepoCreateOverloadReturns503AndRecovers proves POST /repos goes through
// the create/import pool: with the pool held, a create is shed with an
// explicit 503 + Retry-After before any state is written, and succeeds once
// the slot frees.
func TestRepoCreateOverloadReturns503AndRecovers(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	srv.createImportGov = newGitGovernor(gitLimits{
		MaxProcesses: 1, MaxPerRepo: 1, MaxPerPrincipal: 1, MaxQueued: 0, QueueWait: 0,
	})

	// Hold the only slot, as if a slow import were running.
	release, err := srv.createImportGov.acquire(context.Background(), "other/repo", "user:someone")
	if err != nil {
		t.Fatal(err)
	}

	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"site"}`, aliceToken)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d; want 503 while pool is held; body=%s", res.StatusCode, body)
	}
	if res.Header.Get("Retry-After") == "" {
		t.Error("503 without Retry-After header")
	}
	if !strings.Contains(string(body), `"create_import_overloaded"`) {
		t.Errorf("body missing code=create_import_overloaded; got: %s", body)
	}
	// The gate sits before the registry write: a shed create leaves no row.
	if _, ok := srv.repos.Get(context.Background(), "alice", "site"); ok {
		t.Error("overloaded create wrote a registry row")
	}

	release()
	res2 := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"site"}`, aliceToken)
	b2, _ := io.ReadAll(res2.Body)
	res2.Body.Close()
	if res2.StatusCode != http.StatusOK {
		t.Fatalf("post-release status = %d; want 200; body=%s", res2.StatusCode, b2)
	}
	if m := srv.createImportGov.metrics(); m.Rejected != 1 || m.Completed != 2 || m.Active != 0 {
		t.Fatalf("metrics = %+v; want Rejected=1 Completed=2 Active=0", m)
	}
}

// TestRepoCreateBurstQueuesThroughPool: with queueing enabled, a burst of
// creates over the cap serializes through the pool and every request
// eventually succeeds; none are rejected.
func TestRepoCreateBurstQueuesThroughPool(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	srv.createImportGov = newGitGovernor(gitLimits{
		MaxProcesses: 1, MaxPerRepo: 1, MaxPerPrincipal: 1,
		MaxQueued: 16, QueueWait: 10 * time.Second,
	})

	const n = 4
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res := doAuthPOST(t, ts, "/api/v1/repos",
				fmt.Sprintf(`{"namespace":"alice","name":"burst-%d"}`, i), aliceToken)
			io.Copy(io.Discard, res.Body)
			res.Body.Close()
			codes[i] = res.StatusCode
		}(i)
	}
	wg.Wait()
	for i, code := range codes {
		if code != http.StatusOK {
			t.Errorf("create burst-%d = %d; want 200", i, code)
		}
	}
	if m := srv.createImportGov.metrics(); m.Completed != n || m.Rejected != 0 || m.Active != 0 {
		t.Errorf("metrics = %+v; want Completed=%d Rejected=0 Active=0", m, n)
	}
}

// TestGitHubImportOverloadReturns503AndRecovers proves the GitHub import path
// goes through the same pool: held pool sheds the import with 503 before any
// clone starts, and the identical request succeeds once capacity frees.
func TestGitHubImportOverloadReturns503AndRecovers(t *testing.T) {
	t.Parallel()
	upstreamRoot := t.TempDir()
	upstream := filepath.Join(upstreamRoot, "alice", "upstream.git")
	if err := os.MkdirAll(filepath.Dir(upstream), 0o755); err != nil {
		t.Fatal(err)
	}
	must(t, exec.Command("git", "init", "--bare", "--initial-branch=trunk", upstream))
	seed := importTestCommit(t, upstream, "seed")
	must(t, exec.Command("git", "--git-dir", upstream, "update-ref", "refs/heads/trunk", seed))
	must(t, exec.Command("git", "--git-dir", upstream, "symbolic-ref", "HEAD", "refs/heads/trunk"))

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
	srv.createImportGov = newGitGovernor(gitLimits{
		MaxProcesses: 1, MaxPerRepo: 1, MaxPerPrincipal: 1, MaxQueued: 0, QueueWait: 0,
	})

	release, err := srv.createImportGov.acquire(context.Background(), "other/repo", "user:someone")
	if err != nil {
		t.Fatal(err)
	}

	res := doAuthPOST(t, ts, "/api/v1/repos/import/github",
		`{"github_owner":"alice","github_repo":"upstream"}`, aliceToken)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d; want 503 while pool is held; body=%s", res.StatusCode, body)
	}
	if res.Header.Get("Retry-After") == "" {
		t.Error("503 without Retry-After header")
	}
	if !strings.Contains(string(body), `"create_import_overloaded"`) {
		t.Errorf("body missing code=create_import_overloaded; got: %s", body)
	}
	if _, ok := srv.repos.Get(context.Background(), "alice", "upstream"); ok {
		t.Error("overloaded import wrote a registry row")
	}

	release()
	res2 := doAuthPOST(t, ts, "/api/v1/repos/import/github",
		`{"github_owner":"alice","github_repo":"upstream"}`, aliceToken)
	b2, _ := io.ReadAll(res2.Body)
	res2.Body.Close()
	if res2.StatusCode != http.StatusOK {
		t.Fatalf("post-release status = %d; want 200; body=%s", res2.StatusCode, b2)
	}
	if _, ok := srv.repos.Get(context.Background(), "alice", "upstream"); !ok {
		t.Error("post-release import missing from registry")
	}
}

// TestAdminStatusIncludesCreateImportPoolMetrics pins the #199 observability
// surface: the admin status endpoint carries the pool's gauges and counters
// alongside the transport governor's.
func TestAdminStatusIncludesCreateImportPoolMetrics(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthGET(t, ts, "/api/v1/admin/status", adminToken)
	body := readJSON(t, res)
	for _, k := range []string{
		"create_import_active", "create_import_queued",
		"create_import_rejected_total", "create_import_completed_total",
		"create_import_completed_duration_ms_total",
	} {
		if _, ok := body[k]; !ok {
			t.Errorf("status missing %q: %v", k, body)
		}
	}
}
