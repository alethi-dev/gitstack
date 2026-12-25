package httpapi

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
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
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/diskusage"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// newSizeCapGitTestServer builds a git smart-HTTP server with a real, seeded
// "alice/demo" bare repo and the supplied volume limits.
func newSizeCapGitTestServer(t *testing.T, limits config.LimitsConfig) (*Server, *httptest.Server) {
	t.Helper()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	if err := repotest.CreateWithOptions(srv.cfg.RepoRoot, "alice", "demo", repo.CreateOptions{Seed: true}); err != nil {
		t.Fatalf("create demo bare repo: %v", err)
	}
	if err := srv.repos.Create(context.Background(), registry.Repo{
		ID:        repotest.ID("alice", "demo"),
		Namespace: "alice", Name: "demo", OwnerULID: alice.ULID,
		CreatedAt: "t", Visibility: registry.VisibilityPrivate,
	}); err != nil {
		t.Fatalf("register demo repo: %v", err)
	}
	srv.cfg.Limits = limits
	return srv, ts
}

func TestReceivePackCapArithmetic(t *testing.T) {
	t.Parallel()
	root := repocachetest.Root(t)
	bare := repotest.Path(root, "alice", "demo")
	// The git side measures the repo by the id the registry holds for it.
	reg := registry.NewPostgresStore(dbtest.Open(t))
	if err := reg.Create(context.Background(), registry.Repo{ID: repotest.ID("alice", "demo"), Namespace: "alice", Name: "demo", OwnerULID: "01J000000000000000000000A0"}); err != nil {
		t.Fatal(err)
	}
	if err := repotest.Create(root, "alice", "demo"); err != nil {
		t.Fatal(err)
	}
	// An empty repo of a known size, so budgets are predictable.
	seedSparseBytes(t, bare, 1000)
	cases := []struct {
		name     string
		limits   config.LimitsConfig
		wantCap  int64
		wantOver bool
	}{
		{"unlimited", config.LimitsConfig{}, 0, false},
		{"pack cap only", config.LimitsConfig{MaxPackBytes: 64}, 64, false},
		{"repo budget tightens pack cap", config.LimitsConfig{MaxPackBytes: 5000, MaxRepoBytes: 1500}, 500, false},
		{"pack cap under repo budget wins", config.LimitsConfig{MaxPackBytes: 100, MaxRepoBytes: 5000}, 100, false},
		{"repo cap alone sets budget", config.LimitsConfig{MaxRepoBytes: 1250}, 250, false},
		{"repo at cap refuses", config.LimitsConfig{MaxRepoBytes: 1000}, 0, true},
		{"repo over cap refuses", config.LimitsConfig{MaxRepoBytes: 999}, 0, true},
	}
	for _, c := range cases {
		s := withLocalGit(&Server{cfg: &config.Config{RepoRoot: root, Limits: c.limits}, repos: reg})
		// Plan enforcement is off here (no Plans.Enforce, no plan store), so
		// only the operator cap is in play: this case table is the
		// operator-cap arithmetic, unchanged by the per-tier plan caps.
		capBytes, over := s.receivePackCap(context.Background(), "alice", "demo", false)
		if capBytes != c.wantCap || (over != nil) != c.wantOver {
			t.Errorf("%s: receivePackCap = (%d, %v); want (%d, over=%v)",
				c.name, capBytes, over, c.wantCap, c.wantOver)
		}
		if over != nil && over.plan {
			t.Errorf("%s: over.plan = true; want the operator cap with enforcement off", c.name)
		}
	}
}

func TestRepoOverReportedSize(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name              string
		sizeKB, maxRepoBy int64
		want              bool
	}{
		{"unlimited cap", 999_999_999, 0, false},
		{"unknown size skips check", 0, 1 << 20, false},
		{"under cap", 100, 1 << 20, false},
		{"over cap", 2000, 1 << 20, true}, // 2000 KiB > 1 MiB
		{"exactly at cap", 1024, 1 << 20, false},
	}
	for _, c := range cases {
		if got := repoOverReportedSize(c.sizeKB, c.maxRepoBy); got != c.want {
			t.Errorf("%s: repoOverReportedSize(%d, %d) = %v; want %v",
				c.name, c.sizeKB, c.maxRepoBy, got, c.want)
		}
	}
}

// seedOversizedUpstream creates a bare upstream repo at upstream holding a
// ~64 KiB incompressible blob on main, so both its on-disk size (what the
// local provider reports as RepoInfo.SizeKB) and any mirror clone of it are
// far over a small test cap.
func seedOversizedUpstream(t *testing.T, upstream string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(upstream), 0o755); err != nil {
		t.Fatal(err)
	}
	mustCmd(t, "git", "init", "--bare", "--initial-branch=main", upstream)
	blob := make([]byte, 64<<10)
	if _, err := rand.Read(blob); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	mustCmd(t, "git", "clone", upstream, filepath.Join(work, "u"))
	if err := os.WriteFile(filepath.Join(work, "u", "big.bin"), blob, 0o644); err != nil {
		t.Fatal(err)
	}
	inClone := func(args ...string) {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = filepath.Join(work, "u")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	inClone("git", "config", "user.email", "t@t")
	inClone("git", "config", "user.name", "t")
	inClone("git", "add", "big.bin")
	inClone("git", "commit", "-m", "big")
	inClone("git", "push", "origin", "HEAD:refs/heads/main")
}

// TestGitHubImportOverReportedSizeRefusedBeforeClone: an import whose
// reported repository size already exceeds the per-repo cap is refused with
// 413 before importBareRepo ever runs, so no ".import-*" temp clone
// directory appears on disk at all. The post-clone measurement that
// backstops an unreported or under-reported size is covered by
// TestImportBareRepoOverCapRefusedAfterClone.
func TestGitHubImportOverReportedSizeRefusedBeforeClone(t *testing.T) {
	t.Parallel()
	upstreamRoot := t.TempDir()
	seedOversizedUpstream(t, filepath.Join(upstreamRoot, "alice", "upstream.git"))

	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	srv.cfg.Limits.MaxRepoBytes = 1 << 10 // 1 KiB
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{
		Mode: "local", LocalRepoRoot: upstreamRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.cfg.GitHubApp.Mode = "local" // the import asks the fake GitHub with the user's token
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)

	entriesBefore, err := os.ReadDir(srv.cfg.RepoRoot)
	if err != nil {
		t.Fatal(err)
	}

	res := doAuthPOST(t, ts, "/api/v1/repos/import/github",
		`{"github_owner":"alice","github_repo":"upstream"}`, aliceToken)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d; want 413. body=%s", res.StatusCode, body)
	}
	if !strings.Contains(string(body), "repo_too_large") {
		t.Errorf("body missing code=repo_too_large: %s", body)
	}
	if strings.Contains(string(body), "—") {
		t.Errorf("body contains an em-dash: %q", body)
	}

	entriesAfter, err := os.ReadDir(srv.cfg.RepoRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(entriesAfter) != len(entriesBefore) {
		t.Errorf("repo root entries changed from %d to %d; a refused-before-clone import must touch nothing on disk",
			len(entriesBefore), len(entriesAfter))
	}
}

// TestReceivePackRPCOverPackCapRejectedUpFront: a push whose Content-Length
// already exceeds the per-push cap is refused with 413 and a plain-text body
// naming the limit, before any git subprocess runs.
func TestReceivePackRPCOverPackCapRejectedUpFront(t *testing.T) {
	t.Parallel()
	_, ts := newSizeCapGitTestServer(t, config.LimitsConfig{MaxPackBytes: 16})

	req, _ := http.NewRequest("POST", ts.URL+"/alice/demo.git/git-receive-pack",
		strings.NewReader(strings.Repeat("x", 4096)))
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d; want 413. body=%s", res.StatusCode, body)
	}
	if !strings.Contains(string(body), "16 B") {
		t.Errorf("body = %q; want the configured limit named", body)
	}
	if strings.Contains(string(body), "—") {
		t.Errorf("body contains an em-dash: %q", body)
	}
}

// TestReceivePackRepoAtSizeCapRefusesContentPush: a repository already at
// its per-repo cap refuses a content push (declared body over the deletion
// allowance) at the RPC step with the operator knob named, while both the
// receive-pack advertise and upload-pack (clone/fetch) keep working. The
// advertise must succeed even at the cap: refusing it would also block
// deletion-only pushes, which need it to negotiate (see
// TestReceivePackDeleteOnlyPushAllowedAtSizeCap for that path).
func TestReceivePackRepoAtSizeCapRefusesContentPush(t *testing.T) {
	t.Parallel()
	_, ts := newSizeCapGitTestServer(t, config.LimitsConfig{MaxRepoBytes: 1})

	// Advertise step: allowed, so deletion-only pushes can negotiate.
	req, _ := http.NewRequest("GET", ts.URL+"/alice/demo.git/info/refs?service=git-receive-pack", nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("advertise status = %d; want 200 (deletions must be able to negotiate). body=%s", res.StatusCode, body)
	}

	// RPC step: a declared body over the deletion allowance is refused up
	// front, before any git subprocess runs.
	req, _ = http.NewRequest("POST", ts.URL+"/alice/demo.git/git-receive-pack",
		strings.NewReader(strings.Repeat("x", int(deleteOnlyPushAllowance)+1)))
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("rpc status = %d; want 413. body=%s", res.StatusCode, body)
	}
	if !strings.Contains(string(body), "GITSTACK_MAX_REPO_BYTES") {
		t.Errorf("rpc body = %q; want the operator knob named", body)
	}
	if strings.Contains(string(body), "—") {
		t.Errorf("rpc body contains an em-dash: %q", body)
	}

	// Clone/fetch must never be gated by the size cap.
	req, _ = http.NewRequest("GET", ts.URL+"/alice/demo.git/info/refs?service=git-upload-pack", nil)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("upload-pack advertise status = %d; want 200", res.StatusCode)
	}
}

// TestReceivePackDeleteOnlyPushAllowedAtSizeCap: a repository at its size
// cap must still accept a deletion-only push so its branches can be pruned.
// A delete-only push carries ref-update commands and no pack data,
// well under deleteOnlyPushAllowance. Driven by a real git client so the
// whole advertise + RPC flow is exercised.
func TestReceivePackDeleteOnlyPushAllowedAtSizeCap(t *testing.T) {
	t.Parallel()
	srv, ts := newSizeCapGitTestServer(t, config.LimitsConfig{})
	_, runIn := pushCapWorkClone(t, ts, 1024)

	if out, err := runIn("git", "push", "origin", "HEAD:refs/heads/prune-me"); err != nil {
		t.Fatalf("seed push: %v\n%s", err, out)
	}

	// Engage the cap: the seeded repo is already far over one byte.
	srv.cfg.Limits.MaxRepoBytes = 1

	if out, err := runIn("git", "push", "origin", ":refs/heads/prune-me"); err != nil {
		t.Fatalf("deletion-only push into a capped repo was refused: %v\n%s", err, out)
	}
	bare := registeredBare(t, srv, "alice", "demo")
	if refs, err := exec.Command("git", "--git-dir", bare, "for-each-ref", "refs/heads/prune-me").CombinedOutput(); err != nil || strings.TrimSpace(string(refs)) != "" {
		t.Errorf("refs/heads/prune-me still present after deletion push: %q err=%v", refs, err)
	}
}

// pktLine encodes s as one git pkt-line (4 hex length digits + payload).
func pktLine(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }

// TestDeleteOnlyCommands pins the admission parser behind the at-cap
// allowance: only a well-formed command section made purely of ref
// deletions may pass. Everything ambiguous fails closed, because a false
// positive here reopens the growth path the cap exists to close.
func TestDeleteOnlyCommands(t *testing.T) {
	t.Parallel()
	const (
		flush = "0000"
		caps  = "\x00report-status-v2 side-band-64k agent=git/2.45.0"
	)
	sha := strings.Repeat("a", 40)
	sha2 := strings.Repeat("b", 40)
	zeros := strings.Repeat("0", 40)
	sha256v := strings.Repeat("c", 64)
	zeros256 := strings.Repeat("0", 64)
	del := sha + " " + zeros + " refs/heads/gone"
	del2 := sha2 + " " + zeros + " refs/heads/also-gone"
	create := zeros + " " + sha + " refs/heads/new"
	update := sha + " " + sha2 + " refs/heads/moved"

	cases := []struct {
		name string
		body string
		want bool
	}{
		{"single delete", pktLine(del) + flush, true},
		{"delete with capability list", pktLine(del+caps) + flush, true},
		{"delete with trailing newline", pktLine(del+"\n") + flush, true},
		{"two deletes", pktLine(del+caps) + pktLine(del2) + flush, true},
		{"sha256 delete", pktLine(sha256v+" "+zeros256+" refs/heads/gone") + flush, true},
		{"shallow line then delete", pktLine("shallow "+sha) + pktLine(del) + flush, true},
		{"create refused", pktLine(create+caps) + flush, false},
		{"update refused", pktLine(update+caps) + flush, false},
		{"delete plus create refused", pktLine(del+caps) + pktLine(create) + flush, false},
		{"no commands refused", flush, false},
		{"empty body refused", "", false},
		{"missing flush refused", pktLine(del), false},
		{"push-cert refused", pktLine("push-cert"+caps) + flush, false},
		{"non-hex ids refused", pktLine(strings.Repeat("x", 40)+" "+zeros+" refs/heads/gone") + flush, false},
		{"short ids refused", pktLine("abc123 0000 refs/heads/gone") + flush, false},
		{"empty refname refused", pktLine(sha+" "+zeros+" ") + flush, false},
		{"not pkt-line data refused", strings.Repeat("x", 200), false},
		{"line overrunning body refused", "fff0" + del, false},
		{"delim pkt refused", "0001" + pktLine(del) + flush, false},
	}
	for _, c := range cases {
		if got := deleteOnlyCommands([]byte(c.body)); got != c.want {
			t.Errorf("%s: deleteOnlyCommands = %v; want %v", c.name, got, c.want)
		}
	}
}

// TestReceivePackContentPushRefusedAtSizeCap closes the size-only admission
// hole: a CONTENT push small enough to fit inside deleteOnlyPushAllowance
// must still be refused when the repo is at its cap, otherwise the cap
// degrades into a rate limit (unlimited sub-64KiB pushes, each admitted).
// Real git end to end, mirroring TestReceivePackDeleteOnlyPushAllowedAtSizeCap:
// a small commit pushes with a declared Content-Length under the allowance,
// so only the command-section parse can tell it apart from a deletion.
func TestReceivePackContentPushRefusedAtSizeCap(t *testing.T) {
	t.Parallel()
	srv, ts := newSizeCapGitTestServer(t, config.LimitsConfig{})
	_, runIn := pushCapWorkClone(t, ts, 1024)

	// Engage the cap: the seeded repo is already far over one byte.
	srv.cfg.Limits.MaxRepoBytes = 1
	bare := registeredBare(t, srv, "alice", "demo")
	sizeBefore := repoDiskBytes(bare)

	out, err := runIn("git", "push", "origin", "HEAD:refs/heads/tiny")
	if err == nil {
		t.Fatalf("sub-allowance content push into an at-cap repo succeeded:\n%s", out)
	}
	if refs, err := exec.Command("git", "--git-dir", bare, "for-each-ref", "refs/heads/tiny").CombinedOutput(); err != nil || strings.TrimSpace(string(refs)) != "" {
		t.Errorf("refs/heads/tiny exists after refused push: %q err=%v", refs, err)
	}
	if grown := repoDiskBytes(bare) - sizeBefore; grown > 0 {
		t.Errorf("bare repo grew by %d bytes after a refused at-cap content push", grown)
	}
}

// TestReceivePackChunkedContentPushRefusedAtSizeCap: an over-allowance
// CHUNKED push (no Content-Length, forced via a tiny http.postBuffer) into
// an at-cap repo must be stopped by the allowance-bounded body read, not
// trusted to receive.maxInputSize (which bounds only the pack stream, not
// the command section). The push must fail and write nothing.
func TestReceivePackChunkedContentPushRefusedAtSizeCap(t *testing.T) {
	t.Parallel()
	srv, ts := newSizeCapGitTestServer(t, config.LimitsConfig{})
	_, runIn := pushCapWorkClone(t, ts, 200<<10)

	srv.cfg.Limits.MaxRepoBytes = 1
	bare := registeredBare(t, srv, "alice", "demo")
	sizeBefore := repoDiskBytes(bare)

	if out, err := runIn("git", "config", "http.postBuffer", "1024"); err != nil {
		t.Fatalf("config postBuffer: %v\n%s", err, out)
	}
	out, err := runIn("git", "push", "origin", "HEAD:refs/heads/big")
	if err == nil {
		t.Fatalf("chunked content push into an at-cap repo succeeded:\n%s", out)
	}
	if refs, err := exec.Command("git", "--git-dir", bare, "for-each-ref", "refs/heads/big").CombinedOutput(); err != nil || strings.TrimSpace(string(refs)) != "" {
		t.Errorf("refs/heads/big exists after refused push: %q err=%v", refs, err)
	}
	if grown := repoDiskBytes(bare) - sizeBefore; grown > 0 {
		t.Errorf("bare repo grew by %d bytes after a refused chunked at-cap push", grown)
	}
}

// The repo-size cache's own TTL/invalidate behaviour moved to
// account/storage along with the measurement it caches; see
// TestCacheTTLAndInvalidate there. What stays this side of the seam is
// receivePackCap's use of it, covered by the push tests above.

// pushCapWorkClone clones alice/demo, commits a blob of n random
// (incompressible) bytes, and returns the clone dir and a runIn helper.
func pushCapWorkClone(t *testing.T, ts *httptest.Server, n int) (string, func(...string) (string, error)) {
	t.Helper()
	work := t.TempDir()
	url := strings.Replace(ts.URL, "http://", "http://gs:"+aliceToken+"@", 1) + "/alice/demo.git"
	if out, err := exec.Command("git", "clone", url, filepath.Join(work, "demo")).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	cwd := filepath.Join(work, "demo")
	runIn := func(args ...string) (string, error) {
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = cwd
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	mustRun := func(args ...string) {
		if out, err := runIn(args...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	mustRun("git", "config", "user.email", "t@t")
	mustRun("git", "config", "user.name", "t")
	blob := make([]byte, n)
	if _, err := rand.Read(blob); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "big.bin"), blob, 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun("git", "add", "big.bin")
	mustRun("git", "commit", "-m", "big blob")
	return cwd, runIn
}

// TestGitPushOverPackCapFailsAndLeavesNoPartialData exercises the streaming
// cap end to end with a real git client: a chunked push (tiny http.postBuffer
// forces chunked transfer, bypassing the Content-Length fast path) larger
// than the cap must fail, must not move the ref, and must leave no partial
// pack data in the bare repo. This holds with no reverse proxy in front.
func TestGitPushOverPackCapFailsAndLeavesNoPartialData(t *testing.T) {
	t.Parallel()
	srv, ts := newSizeCapGitTestServer(t, config.LimitsConfig{MaxPackBytes: 1024})
	_, runIn := pushCapWorkClone(t, ts, 200<<10)

	bare := registeredBare(t, srv, "alice", "demo")
	sizeBefore := repoDiskBytes(bare)

	if out, err := runIn("git", "config", "http.postBuffer", "1024"); err != nil {
		t.Fatalf("config postBuffer: %v\n%s", err, out)
	}
	out, err := runIn("git", "push", "origin", "HEAD:refs/heads/big")
	if err == nil {
		t.Fatalf("push of ~200 KiB with a 1 KiB cap succeeded:\n%s", out)
	}

	if refs, err := exec.Command("git", "--git-dir", bare, "for-each-ref", "refs/heads/big").CombinedOutput(); err != nil || strings.TrimSpace(string(refs)) != "" {
		t.Errorf("refs/heads/big exists after refused push: %q err=%v", refs, err)
	}
	// Partial data must be cleaned up: no quarantine dirs or tmp packs left,
	// and the repo must not have grown by anything like the pushed blob.
	// receive-pack's quarantine is objects/tmp_objdir-incoming-* since git
	// 2.35 and objects/incoming-* before it; match both.
	_ = filepath.Walk(bare, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		base := filepath.Base(path)
		if strings.HasPrefix(base, "tmp_objdir-") || strings.HasPrefix(base, "incoming-") || strings.HasPrefix(base, "tmp_pack") {
			t.Errorf("leftover partial pack data: %s", path)
		}
		return nil
	})
	if grown := repoDiskBytes(bare) - sizeBefore; grown > 100<<10 {
		t.Errorf("bare repo grew by %d bytes after a refused push", grown)
	}
}

// TestGitHubImportOverRepoSizeCapRefusedAndCleaned: an import over the
// per-repo cap is refused with 413 repo_too_large, registers nothing, and
// leaves neither the destination repo nor any temp clone behind. With the
// local provider now reporting the upstream's size, this flow is refused at
// the pre-clone reported-size check; TestImportBareRepoOverCapRefusedAfter-
// Clone covers the post-clone backstop directly.
func TestGitHubImportOverRepoSizeCapRefusedAndCleaned(t *testing.T) {
	t.Parallel()
	upstreamRoot := t.TempDir()
	seedOversizedUpstream(t, filepath.Join(upstreamRoot, "alice", "upstream.git"))

	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	srv.cfg.Limits.MaxRepoBytes = 1 << 10
	provider, err := githubapp.NewProvider(config.GitHubAppConfig{
		Mode: "local", LocalRepoRoot: upstreamRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.cfg.GitHubApp.Mode = "local" // the import asks the fake GitHub with the user's token
	srv.WithGitHubApp(provider, githubapp.NewPendingStore(timeNow), nil)

	res := doAuthPOST(t, ts, "/api/v1/repos/import/github",
		`{"github_owner":"alice","github_repo":"upstream"}`, aliceToken)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d; want 413. body=%s", res.StatusCode, body)
	}
	if !strings.Contains(string(body), "repo_too_large") {
		t.Errorf("body missing code=repo_too_large: %s", body)
	}
	if _, ok := srv.repos.Get(context.Background(), "alice", "upstream"); ok {
		t.Error("refused import still registered the repo")
	}
	if _, err := os.Stat(registeredBare(t, srv, "alice", "upstream")); !os.IsNotExist(err) {
		t.Errorf("refused import left the destination repo on disk (err=%v)", err)
	}
	entries, err := os.ReadDir(srv.cfg.RepoRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".import-") {
			t.Errorf("refused import left temp clone %s behind", e.Name())
		}
	}
}

// TestImportBareRepoOverCapRefusedAfterClone: the import's own post-clone
// measurement is the cap's backstop for a clone whose reported size was
// unknown (SizeKB 0) or under-reported, and that finished before the
// in-flight watch ever ticked. The oversized clone must be refused with a
// *gitserver.RepoTooLargeError (which the handler words with its cap), and
// neither the destination repo nor the temp clone may be left behind.
func TestImportBareRepoOverCapRefusedAfterClone(t *testing.T) {
	t.Parallel()
	upstream := filepath.Join(t.TempDir(), "up.git")
	seedOversizedUpstream(t, upstream)

	root := repocachetest.Root(t)
	_, err := local.New(root).ImportRepo(context.Background(), gitserver.ImportRepoRequest{
		Repo: repotest.RepoID("alice", "up"), Remote: gitserver.Remote{URL: upstream}, MaxBytes: 1 << 10,
	})
	var tooLarge *gitserver.RepoTooLargeError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("ImportRepo = %v; want *gitserver.RepoTooLargeError", err)
	}
	if msg := (importCap{bytes: 1 << 10}).tooLarge(tooLarge.Size).Error(); !strings.Contains(msg, "on disk, which is over this server's repository size limit of") {
		t.Errorf("refusal = %q", msg)
	}
	if _, statErr := os.Stat(repotest.Path(root, "alice", "up")); !os.IsNotExist(statErr) {
		t.Errorf("refused import left the destination repo behind (stat err=%v)", statErr)
	}
	entries, readErr := os.ReadDir(root)
	if readErr != nil {
		t.Fatal(readErr)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".import-") {
			t.Errorf("refused import left temp clone %s behind", e.Name())
		}
	}
}

func mustCmd(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
}

// TestGitPushUnderPackCapSucceeds guards against false rejections: with a
// generous cap configured, a normal push (which now runs receive-pack with
// receive.maxInputSize set) still lands.
func TestGitPushUnderPackCapSucceeds(t *testing.T) {
	t.Parallel()
	srv, ts := newSizeCapGitTestServer(t, config.LimitsConfig{MaxPackBytes: 10 << 20})
	_, runIn := pushCapWorkClone(t, ts, 1<<10)

	if out, err := runIn("git", "push", "origin", "HEAD:refs/heads/ok"); err != nil {
		t.Fatalf("push under cap failed: %v\n%s", err, out)
	}
	bare := registeredBare(t, srv, "alice", "demo")
	refs, err := exec.Command("git", "--git-dir", bare, "for-each-ref", "refs/heads/ok").CombinedOutput()
	if err != nil || strings.TrimSpace(string(refs)) == "" {
		t.Fatalf("refs/heads/ok missing after push: %q err=%v", refs, err)
	}
}

// repoDiskBytes is the git side's uncached quota measurement of the repo at
// bare.
func repoDiskBytes(bare string) int64 { return diskusage.RepoBytes(bare) }

// repoNSOf and repoNameOf are the namespace and name of the repo at bare
// (<root>/<ns>/<name>.git).
