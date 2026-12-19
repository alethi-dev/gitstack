package server_test

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/prefetch"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

func TestRepoHomeRendersReadmeBranchesAndTreeLink(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)

	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        uid,
		Handle:      "alice",
		DisplayName: "Alice",
		CreatedAt:   "2026-05-22T00:00:00Z",
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	bare := testutil.MustRegisterRepo(t, opts, "alice", "site", uid)
	seedReadmeRepo(t, bare)
	seedOpenReview(t, bare, "alice/site", "feature", "R1", "feature-only review", uid)

	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-fixture-token",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/alice/site", nil)
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /alice/site: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q; want no-store so Back refetches the stacks", got)
	}
	// A prefetch is left to ui/prefetch's short lifetime: only the click's
	// htmx request can reuse it, so Back still refetches.
	pre, _ := http.NewRequest(http.MethodGet, hs.URL+"/alice/site", nil)
	pre.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	pre.Header.Set(prefetch.Header, "1")
	if presp, err := http.DefaultClient.Do(pre); err != nil {
		t.Fatalf("prefetch GET /alice/site: %v", err)
	} else {
		_ = presp.Body.Close()
		if presp.Header.Get("Cache-Control") == "no-store" {
			t.Error("a prefetch of the repo home got no-store; the click could never reuse it")
		}
	}
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	assertRepoHomeHeader(t, html, "main", "initial readme", "26 B")
	for _, want := range []string{
		`>site</span>`, // the top bar's repo switcher
		`<h1 id="user-content-site">site</h1>`,
		`<p>README from main.</p>`,
		`href="/alice/site/tree/main/"`,
		`Browse files`,
		`>1 review open</span>`,
		`>Open stacks</a></h2>`,               // one branch with open reviews
		`href="/alice/site/reviews/R1"><span`, // the stack row opens its top review
		`href="/alice/site?branch=feature"`,   // its eye button switches the repo-home view
		`data-testid="repo-current-branch"`,   // viewing main, named in the ref bar
		`feature-only review`,                 // stack titled by its top review
		`href="/alice/site/reviews/R1"`,       // no LGTM yet, so R1 gets a chip
		// The owner sees the Settings button in the header; deleting lives
		// on that page.
		`data-testid="repo-settings-link"`,
		`href="/alice/site/settings"`,
		`<span>Settings</span>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("response missing %q\nbody:\n%s", want, html)
		}
	}
	if strings.Contains(html, "main.go") {
		t.Errorf("repo home should not render file entries\nbody:\n%s", html)
	}
	for _, notWant := range []string{
		// The Danger zone moved to the repo settings page.
		`data-testid="repo-danger-zone"`,
		`data-repo-delete`,
		`<span>About</span>`,
		`<dt>Repository</dt>`,
		`<dt>Namespace</dt>`,
		`<dt>Open Reviews</dt>`,
		`c__rp-latest`,
		`class="c__rp-pill branch `, // replaced by the branch context bar
		`c__rp-branchbar`,           // replaced by the ref bar
		`c__rp-mobile-files-cta`,    // Browse files lives in the ref bar on every width

		`class="path"`,
		`c__top-stat`,
		`c__top-link`,
		`README /`,
		`Open main tree`,
	} {
		if strings.Contains(html, notWant) {
			t.Errorf("response should not contain %q\nbody:\n%s", notWant, html)
		}
	}

	req, _ = http.NewRequest(http.MethodGet, hs.URL+"/alice/site?branch=feature", nil)
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /alice/site?branch=feature: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("feature status: %d", resp.StatusCode)
	}
	body, _ = io.ReadAll(resp.Body)
	html = string(body)
	assertRepoHomeHeader(t, html, "feature", "feature readme", "29 B")
	for _, want := range []string{
		`<p>README from feature.</p>`,
		`href="/alice/site/tree/feature/"`,
		`>Open stacks</a></h2>`,
		`href="/alice/site?branch=main"`, // main listed in the branch switcher
		`href="/alice/site/reviews/R1"`,
		`feature-only review`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("feature response missing %q\nbody:\n%s", want, html)
		}
	}
	if strings.Contains(html, `<p>README from main.</p>`) {
		t.Errorf("feature branch view rendered main README\nbody:\n%s", html)
	}
	for _, notWant := range []string{
		`README /`,
		`Open feature tree`,
		`Open Reviews / 0`,
	} {
		if strings.Contains(html, notWant) {
			t.Errorf("feature response should not contain %q\nbody:\n%s", notWant, html)
		}
	}

	req, _ = http.NewRequest(http.MethodGet, hs.URL+"/alice/site?branch=missing", nil)
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err = noRedirect.Do(req)
	if err != nil {
		t.Fatalf("GET /alice/site?branch=missing: %v", err)
	}
	defer resp.Body.Close()
	// A deleted/unknown branch in the URL redirects to the default-branch view
	// rather than 404, so a stale branch link lands on main.
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("missing branch status: %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/alice/site" {
		t.Fatalf("missing branch redirect Location = %q, want /alice/site", loc)
	}
}

// A README that is not markdown, or whose name is not in the usual case,
// shows on the repo home and the root tree page: README.rst as text.
func TestRepoHomeFindsAnyReadmeName(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: uid, Handle: "alice", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	bare := testutil.MustRegisterRepo(t, opts, "alice", "docs", uid)
	work := filepath.Join(t.TempDir(), "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, work, "init", "--initial-branch=main")
	runGit(t, work, "config", "user.name", "Alice")
	runGit(t, work, "config", "user.email", "alice@example.com")
	if err := os.WriteFile(filepath.Join(work, "README.rst"), []byte("Docs\n====\n\nrst body here.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, work, "add", "README.rst")
	runGit(t, work, "commit", "-m", "rst readme")
	runGit(t, work, "push", bare, "main")
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: uid, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour)})
	get := func(path string) string {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, hs.URL+path, nil)
		req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d", path, resp.StatusCode)
		}
		return string(body)
	}
	for _, path := range []string{"/alice/docs", "/alice/docs/tree/main/"} {
		if html := get(path); !strings.Contains(html, "<pre><code>Docs\n====\n\nrst body here.\n</code></pre>") {
			t.Errorf("%s does not show README.rst:\n%s", path, html)
		}
	}
}

func seedReadmeRepo(t *testing.T, bare string) {
	t.Helper()
	work := filepath.Join(t.TempDir(), "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	runGit(t, work, "init", "--initial-branch=main")
	runGit(t, work, "config", "user.name", "Alice")
	runGit(t, work, "config", "user.email", "alice@example.com")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("# site\n\nREADME from main.\n"), 0o644); err != nil {
		t.Fatalf("WriteFile README: %v", err)
	}
	if err := os.WriteFile(filepath.Join(work, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("WriteFile main.go: %v", err)
	}
	runGit(t, work, "add", "README.md", "main.go")
	runGit(t, work, "commit", "-m", "initial readme")
	runGit(t, work, "branch", "feature")
	runGit(t, work, "checkout", "feature")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("# site\n\nREADME from feature.\n"), 0o644); err != nil {
		t.Fatalf("WriteFile feature README: %v", err)
	}
	runGit(t, work, "add", "README.md")
	runGit(t, work, "commit", "-m", "feature readme")
	runGit(t, work, "push", bare, "main", "feature")
}

func seedOpenReview(t *testing.T, bare, repo, branch, reviewID, title, authorULID string) {
	t.Helper()
	// Real commits where the branches exist, so the policy-file diff the
	// approval chips run succeeds (a failed diff reads as touching a policy
	// file); placeholder SHAs otherwise.
	tip, base := strings.Repeat("2", 40), strings.Repeat("4", 40)
	if out, err := exec.Command("git", "--git-dir", bare, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Output(); err == nil {
		tip = strings.TrimSpace(string(out))
	}
	if out, err := exec.Command("git", "--git-dir", bare, "rev-parse", "--verify", "--quiet", "refs/heads/main").Output(); err == nil {
		base = strings.TrimSpace(string(out))
	}
	if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID:        reviewID,
		Repo:            repo,
		BranchName:      branch,
		BaseBranch:      "main",
		PositionInStack: 1,
		AuthorULID:      authorULID,
		Title:           title,
		Status:          store.StatusOpen,
		CreatedAt:       "2026-05-22T00:00:00Z",
		Patchsets: []store.Patchset{{
			Num:          1,
			Kind:         store.PatchsetKindInitial,
			TipSHA:       tip,
			TipTreeSHA:   strings.Repeat("3", 40),
			BaseSHA:      base,
			BaseTreeSHA:  strings.Repeat("5", 40),
			CommitSHAs:   []string{tip},
			BranchPushID: "p1",
			CreatedAt:    "2026-05-22T00:00:00Z",
			PushedByULID: authorULID,
		}},
	}, ""); err != nil {
		t.Fatalf("SaveReview %s: %v", reviewID, err)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// TestRepoHomeDeleteControlHiddenForNonOwner verifies the "Danger zone" delete
// control only renders for users with admin rights on the repo (the owner or a
// site admin), not for an ordinary signed-in visitor browsing a public repo.
func TestRepoHomeDeleteControlHiddenForNonOwner(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)

	ownerID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: ownerID, Handle: "alice", DisplayName: "Alice", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add owner: %v", err)
	}
	bare := testutil.MustRegisterRepo(t, opts, "alice", "site", ownerID)
	seedReadmeRepo(t, bare)
	// Public so a non-owner can view the page at all (private would 404).
	if err := opts.Repos.SetVisibility(context.Background(), "alice", "site", registry.VisibilityPublic); err != nil {
		t.Fatalf("SetVisibility: %v", err)
	}

	bobID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: bobID, Handle: "bob", DisplayName: "Bob", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add bob: %v", err)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: bobID, CSRFToken: "csrf-bob", ExpiresAt: time.Now().Add(time.Hour)})

	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/alice/site", nil)
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: sid})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /alice/site as bob: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status: %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(body), "repo-danger-zone") || strings.Contains(string(body), "repo-settings-link") {
		t.Errorf("non-owner must not see the settings card or a delete control\nbody:\n%s", body)
	}
}

// assertRepoHomeHeader checks the repo home's fixed chrome for alice/site
// viewed on branch: the console shell, the namespace / name title, the ref
// bar naming the branch and its tip commit, and the README header with the
// file's link and size.
func assertRepoHomeHeader(t *testing.T, html, branch, commit, size string) {
	t.Helper()
	doc := htmltest.Parse(t, html)
	doc.Assert(
		`body[hx-boost="true"].page-console.page-repo`,
		`a[data-nav-brand] svg`,
	)
	doc.AssertText(`a[data-repo-namespace][href="/alice"]`, "alice")
	doc.AssertText(`h1[data-repo-name]`, "site")
	refbar := doc.One(`[data-testid="repo-refbar"]`)
	if got := refbar.One(`[data-testid="repo-current-branch"] > summary`).Text(); !strings.HasPrefix(got, branch) {
		t.Errorf("ref bar branch = %q; want %s", got, branch)
	}
	refbar.AssertText(`[data-refbar-commit]`, commit)
	readme := doc.One(`[data-testid="repo-readme"]`)
	readme.AssertText(`a[data-readme-file][href="/alice/site/blob/`+branch+`/README.md"]`, "README.md")
	readme.AssertText(`[data-readme-size]`, size)
}
