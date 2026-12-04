//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
)

// planReadOnlyServer is a dedicated gitstack-server instance with
// GITSTACK_PLAN_ENFORCE=true, isolated from the suite's shared server (whose
// namespaces routinely exceed the free tier's repo cap across the rest of
// this package's tests) so enabling enforcement here can't affect anything
// else. Mirrors TestMain's own bootstrap (see main_test.go's run()), scoped
// to a single test.
type planReadOnlyServer struct {
	url        string
	dataDir    string
	ownerToken string
	adminToken string
	writerULID string // authors the land-test review; never the owner or admin
}

func startPlanReadOnlyServer(t *testing.T) *planReadOnlyServer {
	t.Helper()
	home := t.TempDir()
	dataDir := filepath.Join(home, ".local", "share", "gs")
	dbURL := serverDB(t, dataDir)

	var url, ownerToken, adminToken, writerToken string
	proc, err := bootOnFreePort(func(port int) ([]string, string, error) {
		url = fmt.Sprintf("http://127.0.0.1:%d", port)
		env := append(append(os.Environ(), storageEnv(dataDir)...),
			"HOME="+home,
			"GITSTACK_ENV_FILE=", // never inherit the shared suite's dotenv file
			"GITSTACK_LISTEN=127.0.0.1:"+fmt.Sprint(port),
			"GITSTACK_SOCKET="+filepath.Join(dataDir, "server.sock"),
			"GITSTACK_PUBLIC_URL="+url,
			"GITSTACK_SECRET_KEY=plan-readonly-test-secret-key",
			"GITSTACK_DATABASE_URL="+dbURL,
			"GITSTACK_DEV_AUTH=true",
			"GITSTACK_SIGNUP_MODE=open",
			"GITSTACK_PLAN_ENFORCE=true",
			// No demo repo: seeding is most of a cold boot.
			"GITSTACK_SEED_DEMO=false",
		)

		mint := func(handle string, extra ...string) string {
			t.Helper()
			token, err := mintToken(env, handle, extra...)
			if err != nil {
				t.Fatal(err)
			}
			return token
		}
		ownerToken = mint("owner")
		adminToken = mint("proot", "--admin")
		writerToken = mint("writer")

		return env, url, nil
	})
	if err != nil {
		t.Fatalf("dedicated server not ready: %v", err)
	}
	t.Cleanup(proc.stop)

	writerULID := fetchULIDAt(url, writerToken)
	if writerULID == "" {
		t.Fatal("failed to fetch writer ULID")
	}
	return &planReadOnlyServer{
		url: url, dataDir: dataDir,
		ownerToken: ownerToken, adminToken: adminToken, writerULID: writerULID,
	}
}

// fetchULIDAt is fetchMyULID (main_test.go) with an explicit base URL, for a
// server other than the suite's shared one.
func fetchULIDAt(base, token string) string {
	req, _ := http.NewRequest("GET", base+"/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return ""
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return ""
	}
	const k = `"ulid":"`
	i := strings.Index(string(body), k)
	if i < 0 {
		return ""
	}
	rest := string(body)[i+len(k):]
	j := strings.Index(rest, `"`)
	if j < 0 {
		return ""
	}
	return rest[:j]
}

// api issues an authenticated JSON request against this dedicated server
// (not the shared suite's apiRoot) and returns (status, body).
func (s *planReadOnlyServer) api(t *testing.T, method, token, path string, body any) (int, string) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = strings.NewReader(string(b))
	}
	req, err := http.NewRequest(method, s.url+"/api/v1"+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw)
}

func (s *planReadOnlyServer) setTier(t *testing.T, ns, tier string) {
	t.Helper()
	status, body := s.api(t, "PUT", s.adminToken, "/admin/namespaces/"+ns+"/plan", map[string]string{"tier": tier})
	if status != 200 {
		t.Fatalf("set tier %s=%s: %d %s", ns, tier, status, body)
	}
}

func (s *planReadOnlyServer) createRepo(t *testing.T, ns, name string) {
	t.Helper()
	status, body := s.api(t, "POST", s.ownerToken, "/repos",
		map[string]string{"namespace": ns, "name": name, "visibility": "private"})
	if status != 200 {
		t.Fatalf("create repo %s/%s: %d %s", ns, name, status, body)
	}
}

// seedPackBytes makes ns/name n bytes larger as the namespace's storage
// pool counts it, without storing them, so a multi-gibibyte pool fixture
// costs nothing on disk. Under the storage core a repo's size is the bytes
// of its live packs as the truth records them (refstore.PackBytes, the
// repo_packs rows in the server's Postgres), so the fixture pushes one
// small commit through the server, which uploads the repo's first pack,
// and adds n to that pack's recorded bytes. A size read anywhere else (a
// walk of a folder) would read this as tiny and every pool assertion would
// pass vacuously, so the fixture is load-bearing. Nothing reads the
// repo's objects afterwards: the test only measures it and deletes it.
//
// The change is made behind the git side's back, so it then asks the
// server to remeasure the repo (the operator's repair for exactly this):
// quota reads the size the git side last reported, which a change in the
// truth does not report by itself. Seed BEFORE the first measurement of
// the namespace anyway (nothing measures a pool until the first push or
// land attempt), so the per-process cache cannot hold a pre-seed number
// either. A stale reading surfaces as the read-only assertions failing
// outright, never as a silent pass.
func (s *planReadOnlyServer) seedPackBytes(t *testing.T, ns, name string, n int64) {
	t.Helper()
	work := t.TempDir()
	mustRunLocal(t, work, "git", "init", "-q", "--initial-branch=main")
	mustRunLocal(t, work, "git", "config", "user.email", "owner@gitstack.test")
	mustRunLocal(t, work, "git", "config", "user.name", "owner")
	writeFile(t, work, "fixture.txt", "pool fixture\n")
	mustRunLocal(t, work, "git", "add", "fixture.txt")
	mustRunLocal(t, work, "git", "commit", "-q", "-m", "pool fixture")
	if out, err := runGit(work, "push", s.cloneURL(ns, name, s.ownerToken), "HEAD:refs/heads/main"); err != nil {
		t.Fatalf("push the pool fixture's pack: %v\n%s", err, out)
	}
	id := serverRepoID(t, s.dataDir, ns, name)
	if got := pgtest.Exec(t, dbURLFor(t, s.dataDir),
		`UPDATE repo_packs SET bytes = bytes + $2 WHERE repo_id = $1 AND file =
		   (SELECT file FROM repo_packs WHERE repo_id = $1 AND replaced_by IS NULL ORDER BY seq LIMIT 1)`,
		id, n); got != 1 {
		t.Fatalf("grow %s/%s's pack in the truth: %d rows; want its one pack", ns, name, got)
	}
	if status, body := s.api(t, "POST", s.adminToken, "/admin/repos/"+ns+"/"+name+"/remeasure", nil); status != 200 {
		t.Fatalf("remeasure %s/%s: %d %s", ns, name, status, body)
	}
}

// cloneURL builds a smart-HTTP URL with token embedded as the Basic-auth
// password, mirroring httpapi's TestGitClonePushRoundTrip fixture.
func (s *planReadOnlyServer) cloneURL(ns, name, token string) string {
	return strings.Replace(s.url, "http://", "http://gs:"+token+"@", 1) + "/" + ns + "/" + name + ".git"
}

func mustRunLocal(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return string(out)
}

// gitTimeout bounds every git subprocess this test spawns: a bug on either
// side of the smart-HTTP negotiation must surface as a clear timeout error
// with whatever output git managed to produce, not hang the whole test run.
const gitTimeout = 15 * time.Second

// runGit runs a git subprocess against dir (or no dir, for a bare URL clone)
// with a bounded timeout and GIT_TERMINAL_PROMPT=0 so a credential prompt
// can never block. credential.helper= (via -c) disables git's post-request
// "store this credential" step: with the token embedded in the URL, a
// successful request otherwise triggers `git credential-osxkeychain store`
// on macOS, which hangs indefinitely in a non-interactive/sandboxed session
// waiting on a Keychain TCC prompt that can never be answered -- confirmed
// via GIT_TRACE (this is a test-harness/environment quirk, not a server
// bug) -- and would also pollute the real macOS keychain with test tokens.
// WaitDelay is a second line of defense: it forces the I/O pipes closed
// shortly after the context fires even if git spawned a grandchild that
// outlives the direct child and would otherwise wedge CombinedOutput()
// forever waiting for EOF (see golang.org/issue/23019). Returns combined
// output and error (including context.DeadlineExceeded on a hang).
func runGit(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	fullArgs := append([]string{"-c", "credential.helper="}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	cmd.WaitDelay = 2 * time.Second
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		err = fmt.Errorf("git %v timed out after %s: %w", args, gitTimeout, ctx.Err())
	}
	return string(out), err
}

// bareGitEnv supplies a committer identity so plumbing that writes commits
// (git commit-tree) works on CI runners, which have no ambient user.name /
// user.email in a global config. Without it commit-tree exits 128. Mirrors the
// identity handling in mirror_test.go and github_pr_sync_test.go.
func bareGitEnv() []string {
	return append(os.Environ(),
		"GIT_AUTHOR_NAME=gitstack-test", "GIT_AUTHOR_EMAIL=test@gitstack.test",
		"GIT_COMMITTER_NAME=gitstack-test", "GIT_COMMITTER_EMAIL=test@gitstack.test",
	)
}

// exitStderr surfaces git's own stderr (e.g. "committer identity unknown"),
// which exec.Cmd.Output folds into ExitError.Stderr but the error string omits.
func exitStderr(err error) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(ee.Stderr) > 0 {
		return "\n" + strings.TrimSpace(string(ee.Stderr))
	}
	return ""
}

func mustBareGit(t *testing.T, bare string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
	cmd.Env = bareGitEnv()
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v%s", args, err, exitStderr(err))
	}
	return strings.TrimSpace(string(out))
}

// seedOpenReview builds a two-commit history on the dedicated server's
// empty repo (base on main, one review commit on branch feat), pushed
// through the server as the site admin (the namespace is read-only by now,
// which refuses the owner), and persists an open review over it in the
// server's review data. AuthorULID is srv.writerULID, distinct from both
// the owner and the admin, matching the "owner lands a writer's review
// without an LGTM" shape exercised elsewhere
// (internal/server/httpapi/reviews_land_test.go).
func (s *planReadOnlyServer) seedOpenReview(t *testing.T, ns, name, reviewID string) {
	t.Helper()
	work := t.TempDir()
	mustRunLocal(t, work, "git", "init", "-q", "--initial-branch=main")
	mustRunLocal(t, work, "git", "config", "user.email", "test@gitstack.test")
	mustRunLocal(t, work, "git", "config", "user.name", "gitstack-test")
	push := func(ref string) {
		t.Helper()
		if out, err := runGit(work, "push", s.cloneURL(ns, name, s.adminToken), "HEAD:"+ref); err != nil {
			t.Fatalf("push %s: %v\n%s", ref, err, out)
		}
	}
	writeFile(t, work, "file.txt", "base\n")
	mustRunLocal(t, work, "git", "add", "file.txt")
	mustRunLocal(t, work, "git", "commit", "-q", "-m", "base")
	base := strings.TrimSpace(mustRunLocal(t, work, "git", "rev-parse", "HEAD"))
	push("refs/heads/main")

	writeFile(t, work, "tip.txt", "tip\n")
	mustRunLocal(t, work, "git", "add", "tip.txt")
	mustRunLocal(t, work, "git", "commit", "-q", "-m", "feat tip")
	tip := strings.TrimSpace(mustRunLocal(t, work, "git", "rev-parse", "HEAD"))
	tipTree := strings.TrimSpace(mustRunLocal(t, work, "git", "rev-parse", "HEAD^{tree}"))
	push("refs/heads/feat")

	now := time.Now().UTC().Format(time.RFC3339)
	r := &store.Review{
		ReviewID: reviewID, Repo: ns + "/" + name, BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, AuthorULID: s.writerULID, Title: reviewID,
		Status: store.StatusOpen, CreatedAt: now, DefaultMergeKind: store.MergeKindSquash,
		Patchsets: []store.Patchset{{
			Num: 1, Kind: "initial", BaseSHA: base, TipSHA: tip, TipTreeSHA: tipTree, CreatedAt: now,
		}},
	}
	bare := serverBare(t, gitServer{dataDir: s.dataDir, url: s.url, token: s.adminToken}, ns, name)
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		t.Fatalf("save review: %v", err)
	}
}

// TestPlanReadOnlyEnforcementEndToEnd is the master acceptance test for
// issues #184 and #223: seeds a namespace that is over BOTH the free tier's
// storage pool and its repo count (created while the namespace is Pro, then
// downgraded to Free -- mirroring a real downgrade), enforcement on for the
// whole life of this dedicated server, and exercises every write path plus
// every carve-out against a real gitstack-server binary and real subprocess
// git.
//
// The two overages are separated in time on purpose, because #223 made them
// mean different things. While the pool is busted every push is refused;
// once the bytes are freed the namespace is STILL over its repo cap, and
// this test then proves that pushes go through and only repo CREATION is
// refused. Running one fixture through both states is what makes the second
// half impossible to pass by accident.
func TestPlanReadOnlyEnforcementEndToEnd(t *testing.T) {
	srv := startPlanReadOnlyServer(t)

	// Seed under Pro so every repo -- including the one used for the land
	// test below -- is created without tripping the separate
	// repo-count-on-create gate. Free's ceiling + 2, so the namespace is
	// still over it after repo5 is deleted below.
	srv.setTier(t, "owner", "pro")
	repoCount := plans.For(plans.TierFree).MaxRepos + 2
	for i := 0; i < repoCount-1; i++ {
		srv.createRepo(t, "owner", fmt.Sprintf("repo%d", i))
	}
	srv.createRepo(t, "owner", "landtest")

	// Bust the free pool from inside repo5, which is deleted later to free
	// the bytes again: 3 GiB as the truth records repo5's pack, none of them
	// stored (seedPackBytes).
	srv.seedPackBytes(t, "owner", "repo5", 3<<30)

	// Downgrade: 3 GiB is now over free's 1 GiB pool -> the namespace is
	// read-only. It is also over free's repo cap, which after #223
	// refuses new repos and nothing else; the assertions below keep the two
	// apart.
	srv.setTier(t, "owner", "free")

	// --- Carve-out: clone always works. ---
	cloneDir := t.TempDir()
	work := filepath.Join(cloneDir, "repo0")
	if out, err := runGit("", "clone", srv.cloneURL("owner", "repo0", srv.ownerToken), work); err != nil {
		t.Fatalf("clone (must succeed on a read-only namespace): %v\n%s", err, out)
	}
	mustRunLocal(t, work, "git", "config", "user.email", "owner@gitstack.test")
	mustRunLocal(t, work, "git", "config", "user.name", "owner")
	if err := os.WriteFile(filepath.Join(work, "a.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRunLocal(t, work, "git", "add", "a.txt")
	mustRunLocal(t, work, "git", "commit", "-m", "add a")

	// --- Non-admin push must fail with the plan-limits message + contact remedy. ---
	out, err := runGit(work, "push", "origin", "HEAD:refs/heads/main")
	if err == nil {
		t.Fatalf("push should have been rejected (namespace over plan limits); output:\n%s", out)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("push hung instead of being rejected promptly; partial output:\n%s", out)
	}
	// The refusal must name WHICH quota was hit, not just that some limit
	// was (#215/R541). This is the only place that contract is exercised
	// against a real gitstack-server binary and real subprocess git.
	if !strings.Contains(out, "over its plan storage quota") {
		t.Errorf("push output must name the storage quota, not a generic 'plan limits': %s", out)
	}
	// The used figure carries the other repos' objects too, so only the
	// denominator and the shape of the overage are pinned.
	if !strings.Contains(out, "of 1.0 GiB (") || !strings.Contains(out, "over)") {
		t.Errorf("push output missing the quantified overage against the free pool: %s", out)
	}
	if !strings.Contains(out, "email dev@alethi.dev to raise the limit") {
		t.Errorf("push output missing the contact remedy: %s", out)
	}

	// --- Site admin push succeeds despite the namespace still being over quota. ---
	adminPushURL := srv.cloneURL("owner", "repo0", srv.adminToken)
	if out, err := runGit(work, "push", adminPushURL, "HEAD:refs/heads/main"); err != nil {
		t.Fatalf("admin push should bypass the read-only gate: %v\n%s", err, out)
	}

	// --- Land endpoint: 402 for a non-admin, 200 for a site admin. ---
	srv.seedOpenReview(t, "owner", "landtest", "R1")
	status, body := srv.api(t, "POST", srv.ownerToken, "/repos/owner/landtest/reviews/R1/land", map[string]any{})
	if status != 402 {
		t.Fatalf("owner land status = %d; want 402 plan_required. body=%s", status, body)
	}
	if !strings.Contains(body, "plan_required") {
		t.Errorf("land body missing plan_required: %s", body)
	}
	status, body = srv.api(t, "POST", srv.adminToken, "/repos/owner/landtest/reviews/R1/land", map[string]any{})
	if status != 200 {
		t.Fatalf("admin land status = %d; want 200 (site admin bypasses the read-only gate). body=%s", status, body)
	}

	// --- DELETE always works, and dropping back under the pool lifts the
	// freeze. repo5 is the repo carrying the 3 GiB fixture, so deleting it
	// is exactly the remediation the refusal instructed. ---
	status, body = srv.api(t, "DELETE", srv.ownerToken, "/repos/owner/repo5", nil)
	if status != 200 {
		t.Fatalf("delete repo5 (must succeed on a read-only namespace): %d %s", status, body)
	}

	// --- The pool freeze is lifted, and the namespace is STILL over its
	// repo cap: Free's ceiling + 1 repos remain. Both facts
	// ride on this one push (#223). It goes to a feature ref rather than
	// main because direct pushes to the base branch are refused by an
	// unrelated rule ("use gs submit") that would mask the plan verdict. ---
	if err := os.WriteFile(filepath.Join(work, "b.txt"), []byte("world\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRunLocal(t, work, "git", "add", "b.txt")
	mustRunLocal(t, work, "git", "commit", "-m", "add b")
	if out, err := runGit(work, "push", "origin", "HEAD:refs/heads/feature1"); err != nil {
		t.Fatalf("push must succeed once under the pool, even though the namespace is still "+
			"over its REPO cap (that refuses a create, not a push): %v\n%s", err, out)
	}
	// ...and creating one more repo is refused, which is what the cap is for.
	status, body = srv.api(t, "POST", srv.ownerToken, "/repos",
		map[string]string{"namespace": "owner", "name": "onemore", "visibility": "private"})
	if status != 402 {
		t.Fatalf("repo create over the cap = %d; want 402 plan_required. body=%s", status, body)
	}
	if !strings.Contains(body, "plan_required") {
		t.Errorf("repo create refusal missing plan_required: %s", body)
	}
}
