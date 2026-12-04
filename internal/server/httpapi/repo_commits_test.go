package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/account/syncmeter"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

// commitsFixture is alice/site, private, with bob as a reader and main at
// one commit carrying README.md, src/a.go and a policy that marks the
// branch "managed" as GitHub-managed.
type commitsFixture struct {
	srv  *Server
	ts   *httptest.Server
	bare string
	main string
}

func newCommitsFixture(t *testing.T) commitsFixture {
	t.Helper()
	alice, bob := aliceUser(), bobUser()
	rec := registry.Repo{
		ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: alice.ULID,
		CreatedAt: time.Now().UTC().Format(time.RFC3339), Visibility: registry.VisibilityPrivate,
	}
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, bob}, []registry.Repo{rec})
	if err := srv.repos.SetGrant(context.Background(), "alice", "site", bob.ULID, registry.RoleRead, ""); err != nil {
		t.Fatal(err)
	}
	bare := registeredBare(t, srv, "alice", "site")
	if err := os.RemoveAll(bare); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "--quiet", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	ids := gittest.WriteCommits(t, bare, gittest.Commit{
		Ref: "refs/heads/main", Message: "initial",
		Files: map[string]string{
			"README.md":             "# site\n",
			"src/a.go":              "package a\n",
			reviewpolicy.PolicyPath: "[mirror]\ngithub_managed = [\"managed\"]\n",
		},
	})
	return commitsFixture{srv: srv, ts: ts, bare: bare, main: ids[0]}
}

// post sends body to the repo's /commits as tok and decodes the answer.
func (f commitsFixture) post(t *testing.T, tok string, body any) (int, map[string]any) {
	t.Helper()
	raw, ok := body.(string)
	if !ok {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		raw = string(b)
	}
	res := doAuthPOST(t, f.ts, "/api/v1/repos/alice/site/commits", raw, tok)
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

func (f commitsFixture) git(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"--git-dir", f.bare}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func commitErrCode(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

func textFile(path, content string) map[string]any {
	return map[string]any{"path": path, "content": content}
}

// A commit with new_review opens a review over it on a new branch; a second
// commit on the first extends the review as patchset 2. Binary content
// travels as base64, and the commit is authored as the signed-in user, at
// GitStack's noreply address on the public URL's host.
func TestRepoCommitOpensAndExtendsAReview(t *testing.T) {
	t.Parallel()
	f := newCommitsFixture(t)
	f.srv.cfg.PublicURL = "https://gitstack.sh:8443"
	bin := []byte{0, 1, 2, 0xff, '\n'}
	status, out := f.post(t, aliceToken, map[string]any{
		"branch": "fix", "base": f.main, "message": "fix: a\n\nWhy.", "new_review": true, "title": "fix a",
		"files": []map[string]any{
			textFile("src/a.go", "package a\n\nfunc A() {}\n"),
			{"path": "img/logo.bin", "content": base64.StdEncoding.EncodeToString(bin), "encoding": "base64"},
			{"path": "README.md", "delete": true},
		},
	})
	if status != 200 {
		t.Fatalf("status %d: %v", status, out)
	}
	commit, _ := out["commit"].(string)
	review, _ := out["review"].(map[string]any)
	if out["branch"] != "fix" || out["base"] != f.main || out["created_branch"] != true || review == nil ||
		review["patchset"] != float64(1) || review["created"] != true || review["kind"] != "initial" {
		t.Fatalf("answer = %v", out)
	}
	id, _ := review["review_id"].(string)
	if url, _ := review["url"].(string); !strings.HasSuffix(url, "/alice/site/reviews/"+id) {
		t.Errorf("url = %q", url)
	}
	if got := f.git(t, "rev-parse", "refs/heads/fix"); got != commit {
		t.Fatalf("fix at %s; want %s", got, commit)
	}
	if got := f.git(t, "show", "-s", "--format=%an <%ae>", commit); got != "Alice <alice@users.noreply.gitstack.sh>" {
		t.Errorf("author = %q", got)
	}
	if got := f.git(t, "ls-tree", "-r", "--name-only", commit); got != ".gitstack/policy.toml\nimg/logo.bin\nsrc/a.go" {
		t.Errorf("tree = %q", got)
	}
	if got, err := exec.Command("git", "--git-dir", f.bare, "cat-file", "blob", commit+":img/logo.bin").Output(); err != nil || string(got) != string(bin) {
		t.Errorf("binary = %v, %v", got, err)
	}

	status, out = f.post(t, aliceToken, map[string]any{
		"branch": "fix", "base": commit, "message": "fix: more",
		"files": []map[string]any{textFile("src/b.go", "package a\n")},
	})
	review, _ = out["review"].(map[string]any)
	if status != 200 || review == nil || review["review_id"] != id || review["patchset"] != float64(2) ||
		review["kind"] != "fast_forward" || review["created"] != false || out["created_branch"] != false {
		t.Fatalf("second commit: %d %v", status, out)
	}

	// A commit built on the first commit again: the branch moved past it.
	status, out = f.post(t, aliceToken, map[string]any{
		"branch": "fix", "base": commit, "message": "stale",
		"files": []map[string]any{textFile("src/c.go", "package a\n")},
	})
	if status != 409 || commitErrCode(out) != "branch_moved" {
		t.Fatalf("stale base: %d %v; want 409 branch_moved", status, out)
	}
}

// Every refusal a client can cause, by status and code.
func TestRepoCommitRefusals(t *testing.T) {
	t.Parallel()
	f := newCommitsFixture(t)
	ok := func() map[string]any {
		return map[string]any{"branch": "b", "base": f.main, "message": "m", "files": []map[string]any{textFile("x", "x")}}
	}
	with := func(edit func(map[string]any)) map[string]any {
		b := ok()
		edit(b)
		return b
	}
	tooMany := make([]map[string]any, maxCommitFiles+1)
	for i := range tooMany {
		tooMany[i] = textFile(fmt.Sprintf("f%d", i), "x")
	}
	for _, tc := range []struct {
		name   string
		tok    string
		body   any
		status int
		code   string
	}{
		{"reader", bobToken, ok(), 403, "forbidden"},
		{"bad json", aliceToken, "{", 400, "bad_request"},
		{"no branch", aliceToken, with(func(b map[string]any) { delete(b, "branch") }), 400, "bad_request"},
		{"no base", aliceToken, with(func(b map[string]any) { delete(b, "base") }), 400, "bad_request"},
		{"no message", aliceToken, with(func(b map[string]any) { delete(b, "message") }), 400, "bad_request"},
		{"no files", aliceToken, with(func(b map[string]any) { delete(b, "files") }), 400, "bad_request"},
		{"too many files", aliceToken, with(func(b map[string]any) { b["files"] = tooMany }), 400, "bad_request"},
		{"dot git", aliceToken, with(func(b map[string]any) { b["files"] = []map[string]any{textFile(".git/config", "x")} }), 400, "invalid_path"},
		{"dotdot", aliceToken, with(func(b map[string]any) { b["files"] = []map[string]any{textFile("../x", "x")} }), 400, "invalid_path"},
		{"absolute", aliceToken, with(func(b map[string]any) { b["files"] = []map[string]any{textFile("/etc/x", "x")} }), 400, "invalid_path"},
		{"control byte", aliceToken, with(func(b map[string]any) { b["files"] = []map[string]any{textFile("a\tb", "x")} }), 400, "invalid_path"},
		{"no content", aliceToken, with(func(b map[string]any) { b["files"] = []map[string]any{{"path": "x"}} }), 400, "bad_request"},
		{"delete with content", aliceToken, with(func(b map[string]any) {
			b["files"] = []map[string]any{{"path": "x", "content": "x", "delete": true}}
		}), 400, "bad_request"},
		{"bad encoding", aliceToken, with(func(b map[string]any) {
			b["files"] = []map[string]any{{"path": "x", "content": "x", "encoding": "hex"}}
		}), 400, "bad_request"},
		{"bad base64", aliceToken, with(func(b map[string]any) {
			b["files"] = []map[string]any{{"path": "x", "content": "!!", "encoding": "base64"}}
		}), 400, "bad_request"},
		{"short base", aliceToken, with(func(b map[string]any) { b["base"] = f.main[:10] }), 400, "invalid_base"},
		{"unknown base", aliceToken, with(func(b map[string]any) { b["base"] = strings.Repeat("1", 40) }), 404, "unknown_base"},
		{"bad branch", aliceToken, with(func(b map[string]any) { b["branch"] = "a..b" }), 400, "invalid_branch"},
		{"base branch", aliceToken, with(func(b map[string]any) { b["branch"] = "main" }), 409, "base_branch"},
		{"managed branch", aliceToken, with(func(b map[string]any) { b["branch"] = "managed" }), 409, "github_managed"},
		{"ci branch", aliceToken, with(func(b map[string]any) { b["branch"] = "gitstack/ci/R1" }), 400, "invalid_push"},
		{"folder", aliceToken, with(func(b map[string]any) { b["files"] = []map[string]any{textFile("src", "x")} }), 422, "path_is_folder"},
		{"under a file", aliceToken, with(func(b map[string]any) { b["files"] = []map[string]any{textFile("README.md/x", "x")} }), 422, "path_conflict"},
		{"delete missing", aliceToken, with(func(b map[string]any) { b["files"] = []map[string]any{{"path": "nope", "delete": true}} }), 404, "path_not_found"},
		{"no change", aliceToken, with(func(b map[string]any) { b["files"] = []map[string]any{textFile("README.md", "# site\n")} }), 422, "no_change"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, out := f.post(t, tc.tok, tc.body)
			if status != tc.status || commitErrCode(out) != tc.code {
				t.Fatalf("got %d %v; want %d %s", status, out, tc.status, tc.code)
			}
		})
	}
	if got := f.git(t, "for-each-ref", "--format=%(refname)", "refs/heads/"); got != "refs/heads/main" {
		t.Fatalf("branches after refusals = %q", got)
	}
}

// The request body is capped before it is decoded.
func TestRepoCommitBodyTooLarge(t *testing.T) {
	t.Parallel()
	f := newCommitsFixture(t)
	big := `{"branch":"b","base":"` + f.main + `","message":"m","files":[{"path":"x","content":"` +
		strings.Repeat("a", maxCommitRequestBytes) + `"}]}`
	if status, out := f.post(t, aliceToken, big); status != 413 || commitErrCode(out) != "commit_too_large" {
		t.Fatalf("got %d %v; want 413 commit_too_large", status, out)
	}
}

// A commit over the /api/v1 tree's 4 MiB backstop, and under its own
// 32 MiB cap, is taken: the commit route sets its own body limit.
func TestRepoCommitTakesABodyOverTheAPIBackstop(t *testing.T) {
	f := newCommitsFixture(t)
	content := strings.Repeat("a\n", (maxAPIBodyBytes+(1<<20))/2)
	status, out := f.post(t, aliceToken, map[string]any{
		"branch": "big", "base": f.main, "message": "a large file",
		"files": []map[string]any{textFile("big.txt", content)},
	})
	if status != 200 {
		t.Fatalf("a %d-byte file: %d %v; want 200", len(content), status, out)
	}
	if got := f.git(t, "cat-file", "-s", "refs/heads/big:big.txt"); got != strconv.Itoa(len(content)) {
		t.Errorf("big.txt is %s bytes; want %d", got, len(content))
	}
}

// The gates a push passes at the transport apply to a commit too: the
// per-push and per-repo size caps, the low-disk guard, the read-only
// namespace and the monthly sync-op ceiling.
func TestRepoCommitPushGates(t *testing.T) {
	t.Parallel()
	commit := func(f commitsFixture) (int, map[string]any) {
		return f.post(t, aliceToken, map[string]any{
			"branch": "b", "base": f.main, "message": "m", "files": []map[string]any{textFile("x", strings.Repeat("x", 4096))},
		})
	}
	t.Run("per-push cap", func(t *testing.T) {
		f := newCommitsFixture(t)
		f.srv.cfg.Limits = config.LimitsConfig{MaxPackBytes: 1024}
		if status, out := commit(f); status != 413 || commitErrCode(out) != "commit_too_large" {
			t.Fatalf("got %d %v; want 413 commit_too_large", status, out)
		}
	})
	t.Run("repo cap", func(t *testing.T) {
		f := newCommitsFixture(t)
		f.srv.cfg.Limits = config.LimitsConfig{MaxRepoBytes: 1}
		if status, out := commit(f); status != 413 || commitErrCode(out) != "repo_over_size_cap" {
			t.Fatalf("got %d %v; want 413 repo_over_size_cap", status, out)
		}
	})
	t.Run("low disk", func(t *testing.T) {
		f := newCommitsFixture(t)
		forceLowDisk(t, f.srv)
		if status, out := commit(f); status != 503 || commitErrCode(out) != "storage_readonly" {
			t.Fatalf("got %d %v; want 503 storage_readonly", status, out)
		}
	})
	t.Run("read-only namespace", func(t *testing.T) {
		srv, ts, bare := storageQuotaServer(t, plans.TierFree, overPoolBytes, registry.VisibilityPrivate)
		f := commitsFixture{srv: srv, ts: ts, bare: bare}
		f.main = f.git(t, "rev-parse", "refs/heads/main")
		res := doAuthPOST(t, ts, "/api/v1/repos/alice/demo/commits", fmt.Sprintf(`{"branch":"b","base":%q,"message":"m","files":[{"path":"x","content":"x"}]}`, f.main), aliceToken)
		out := readJSON(t, res)
		if res.StatusCode != 403 || commitErrCode(out) != "plan_readonly" {
			t.Fatalf("got %d %v; want 403 plan_readonly", res.StatusCode, out)
		}
	})
	t.Run("sync quota", func(t *testing.T) {
		f := newCommitsFixture(t)
		enforcePlans(t, f.srv)
		f.srv.WithSyncMeter(syncmeter.NewWithClock(f.srv.sqlDB, newTestClock("2026-07-10T12:00:00Z").now))
		spend(t, f.srv, "alice", plans.For(plans.TierFree).MonthlySyncOps)
		if status, out := commit(f); status != 403 || commitErrCode(out) != "sync_quota_exceeded" {
			t.Fatalf("got %d %v; want 403 sync_quota_exceeded", status, out)
		}
	})
}

// An accepted commit is one metered sync op, as one push is.
func TestRepoCommitMetersOneSyncOp(t *testing.T) {
	t.Parallel()
	f := newCommitsFixture(t)
	f.srv.WithSyncMeter(syncmeter.NewWithClock(f.srv.sqlDB, newTestClock("2026-07-10T12:00:00Z").now))
	status, out := f.post(t, aliceToken, map[string]any{
		"branch": "b", "base": f.main, "message": "m", "new_review": true, "files": []map[string]any{textFile("x", "x")},
	})
	if status != 200 {
		t.Fatalf("status %d: %v", status, out)
	}
	if used, err := f.srv.syncMeter.Used(t.Context(), "alice"); err != nil || used != 1 {
		t.Fatalf("metered %d, %v; want 1", used, err)
	}
}

// Commits beyond the server's cap, or one account's share of it, are
// turned away with a retry hint.
func TestRepoCommitBusy(t *testing.T) {
	t.Parallel()
	f := newCommitsFixture(t)
	post := func(tok string) (*http.Response, map[string]any) {
		res := doAuthPOST(t, f.ts, "/api/v1/repos/alice/site/commits",
			fmt.Sprintf(`{"branch":"b","base":%q,"message":"m","files":[{"path":"x","content":"x"}]}`, f.main), tok)
		return res, readJSON(t, res)
	}
	alice, ok := f.srv.users.ByHandle(context.Background(), "alice")
	if !ok {
		t.Fatal("no alice")
	}
	// alice holds her share: her next commit waits, though slots remain.
	var releases []func()
	for range maxCommitsPerUser {
		rel, ok := f.srv.commitSlots.take(userPrincipal(alice.ULID))
		if !ok {
			t.Fatal("could not take alice's slots")
		}
		releases = append(releases, rel)
	}
	if res, out := post(aliceToken); res.StatusCode != 503 || commitErrCode(out) != "commit_busy" || res.Header.Get("Retry-After") == "" {
		t.Fatalf("alice over her share: %d %v; want 503 commit_busy with Retry-After", res.StatusCode, out)
	}
	// Others fill the rest: the server is full for everyone.
	for i := range maxConcurrentCommits - maxCommitsPerUser {
		rel, ok := f.srv.commitSlots.take(fmt.Sprintf("user:other-%d", i))
		if !ok {
			t.Fatal("could not fill the server")
		}
		releases = append(releases, rel)
	}
	if _, ok := f.srv.commitSlots.take("user:someone-else"); ok {
		t.Fatal("a slot was free past the server's cap")
	}
	for _, rel := range releases {
		rel()
	}
	if res, out := post(aliceToken); res.StatusCode != 200 {
		t.Fatalf("after release: %d %v", res.StatusCode, out)
	}
}

// A body that trickles in slower than the deadline is cut off with a
// clear error, and frees its slot.
func TestRepoCommitBodyDeadline(t *testing.T) {
	f := newCommitsFixture(t)
	prev := commitBodyTimeout
	commitBodyTimeout = 200 * time.Millisecond
	defer func() { commitBodyTimeout = prev }()
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte(`{"branch":"b",`))
		time.Sleep(2 * time.Second)
		_ = pw.Close()
	}()
	req, _ := http.NewRequest("POST", f.ts.URL+"/api/v1/repos/alice/site/commits", pr)
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	out := readJSON(t, res)
	if res.StatusCode != http.StatusRequestTimeout || commitErrCode(out) != "request_timeout" {
		t.Fatalf("got %d %v; want 408 request_timeout", res.StatusCode, out)
	}
	if held := f.srv.commitSlots.held(); held != 0 {
		t.Fatalf("%d slots still held after the timeout", held)
	}
}
