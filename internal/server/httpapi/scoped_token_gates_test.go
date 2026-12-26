package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/scopedtokens"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// A scoped token reads only its own repo: any other is a 404, also for a
// site admin's token and for a repo its user may write.
func TestScopedTokenStaysInItsRepo(t *testing.T) {
	t.Parallel()
	f := newScopedRepo(t)
	mustCreateRepo(t, f.srv, "alice", "other")
	mustAddRepoWriter(t, f.srv, "alice", "other", f.bob.ULID)
	root := adminUser()
	if err := f.srv.users.Add(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	bobTok, _ := f.mint(t, f.bob, "alice", "demo", "feat")
	rootTok, _ := f.mint(t, root, "alice", "demo", "feat")
	for _, tok := range []string{bobTok, rootTok} {
		if status, _, _ := f.call(t, tok, "GET", "/api/v1/repos/alice/demo/reviews", ""); status != 200 {
			t.Errorf("own repo = %d, want 200", status)
		}
		for _, path := range []string{"/api/v1/repos/alice/other", "/api/v1/repos/alice/other/reviews", "/api/v1/repos/alice/nope"} {
			if status, code, _ := f.call(t, tok, "GET", path, ""); status != 404 || code != "not_found" {
				t.Errorf("GET %s = %d %s, want 404", path, status, code)
			}
		}
		if status, _, _ := f.call(t, tok, "GET", "/alice/other.git/info/refs?service=git-upload-pack", ""); status != 404 {
			t.Errorf("git fetch of another repo = %d, want 404", status)
		}
	}
	// The site admin's token is no site admin.
	for _, path := range []string{"/api/v1/admin/status", "/api/v1/admin/repos"} {
		if status, code, _ := f.call(t, rootTok, "GET", path, ""); status != 403 || code != "token_scope" {
			t.Errorf("site admin's token GET %s = %d %s, want 403 token_scope", path, status, code)
		}
	}
}

// A token is bound to its repo's id: a rename keeps it working, and a new
// repo that takes the old name never inherits it.
func TestScopedTokenFollowsARename(t *testing.T) {
	t.Parallel()
	f := newScopedRepo(t)
	tok, _ := f.mint(t, f.bob, "alice", "demo", "feat")
	if status, _, body := f.call(t, aliceToken, "PATCH", "/api/v1/repos/alice/demo", `{"name":"demo2"}`); status != 200 {
		t.Fatalf("rename = %d %v", status, body)
	}
	if status, _, _ := f.call(t, tok, "GET", "/api/v1/repos/alice/demo2/reviews", ""); status != 200 {
		t.Errorf("the renamed repo = %d, want 200", status)
	}
	if status, _, _ := f.call(t, tok, "GET", "/api/v1/repos/alice/demo/reviews", ""); status != 200 {
		t.Errorf("the old name, redirected = %d, want 200", status)
	}
	if status, _, body := f.call(t, aliceToken, "POST", "/api/v1/repos", `{"namespace":"alice","name":"demo","seed":true}`); status != 200 {
		t.Fatalf("create a repo under the old name = %d %v", status, body)
	}
	mustAddRepoWriter(t, f.srv, "alice", "demo", f.bob.ULID)
	if status, _, _ := f.call(t, tok, "GET", "/api/v1/repos/alice/demo", ""); status != 404 {
		t.Errorf("the new repo under the old name = %d, want 404", status)
	}
}

// A token reads (PermRead GETs), and runs the four stack operations its
// push scope covers on its own branches; everything else is token_scope.
func TestScopedTokenRouteGates(t *testing.T) {
	t.Parallel()
	f := newScopedRepo(t)
	f.charStack(t, f.bob.ULID, 2, "")
	push, _ := f.mint(t, f.bob, "alice", "demo", "fe*")
	other, _ := f.mint(t, f.bob, "alice", "demo", "sync-upstream")
	readOnly, _ := f.mint(t, f.bob, "alice", "demo")
	base, _ := f.mint(t, f.bob, "alice", "demo", "*")
	owner, _ := f.mint(t, f.alice, "alice", "demo", "feat")
	const repo = "/api/v1/repos/alice/demo"
	for _, tc := range []struct {
		name, tok, method, path, body string
		status                        int
		code                          string
	}{
		{"read a review", readOnly, "GET", repo + "/reviews/R1", "", 200, ""},
		{"read the manifest", readOnly, "GET", repo + "/branches/feat/manifest", "", 200, ""},
		{"a write-gated GET", push, "GET", repo + "/reviewer-candidates", "", 403, "token_scope"},
		{"an admin-gated GET", owner, "GET", repo + "/mirror/github/removal", "", 403, "token_scope"},
		{"retitle without push", readOnly, "POST", repo + "/reviews/R1/retitle", `{"new_title":"x"}`, 403, "token_scope"},
		{"retitle on another branch", other, "POST", repo + "/reviews/R1/retitle", `{"new_title":"x"}`, 403, "token_scope"},
		{"describe the base branch", base, "POST", repo + "/branches/main/description", `{"description":"x"}`, 403, "token_scope"},
		{"describe another branch", push, "POST", repo + "/branches/sync-upstream/description", `{"description":"x"}`, 403, "token_scope"},
		{"create on the base branch", base, "POST", repo + "/reviews", `{"branch":"main"}`, 403, "token_scope"},
		{"create on another branch", push, "POST", repo + "/reviews", `{"branch":"sync-upstream"}`, 403, "token_scope"},
		{"create naming the branch twice", push, "POST", repo + "/reviews", `{"branch":"feat","Branch":"main"}`, 400, "bad_request"},
		{"create into another base", push, "POST", repo + "/reviews", `{"branch":"feat2","base":"release"}`, 403, "token_scope"},
		{"the owner's token abandons another's review", owner, "POST", repo + "/reviews/R1/abandon", `{}`, 403, "not_author_or_admin"},
		{"retitle its branch", push, "POST", repo + "/reviews/R2/retitle", `{"new_title":"from a token"}`, 200, ""},
		{"describe its branch", push, "POST", repo + "/branches/feat/description", `{"description":"from a token"}`, 200, ""},
		{"abandon on its branch", push, "POST", repo + "/reviews/R2/abandon", `{}`, 200, ""},
	} {
		status, code, body := f.call(t, tc.tok, tc.method, tc.path, tc.body)
		if status != tc.status || code != tc.code {
			t.Errorf("%s: %s %s = %d %s %v, want %d %s", tc.name, tc.method, tc.path, status, code, body, tc.status, tc.code)
		}
		if code == "token_scope" {
			msg, _ := body["error"].(map[string]any)["message"].(string)
			if !strings.Contains(msg, "alice/demo") {
				t.Errorf("%s: message %q does not name the repo", tc.name, msg)
			}
		}
	}
}

// The repo envelope gives a token the reader's fields and its own
// permission, and the user's own access still bounds the token.
func TestScopedTokenPermission(t *testing.T) {
	t.Parallel()
	f := newScopedRepo(t)
	f.charStack(t, f.bob.ULID, 1, "")
	const repo = "/api/v1/repos/alice/demo"
	push, _ := f.mint(t, f.bob, "alice", "demo", "feat")
	readOnly, _ := f.mint(t, f.bob, "alice", "demo")
	owner, _ := f.mint(t, f.alice, "alice", "demo", "feat")
	for _, tc := range []struct{ tok, want string }{{push, "write"}, {readOnly, "read"}, {owner, "write"}} {
		_, _, body := f.call(t, tc.tok, "GET", repo, "")
		if body["permission"] != tc.want {
			t.Errorf("permission = %v, want %s", body["permission"], tc.want)
		}
		if _, ok := body["collaborators"]; ok {
			t.Errorf("a token got the admin envelope: %v", body)
		}
	}

	// bob drops to read: the token reads, reports read, and changes nothing.
	if err := f.srv.repos.SetGrant(context.Background(), "alice", "demo", f.bob.ULID, registry.RoleRead, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, body := f.call(t, push, "GET", repo, ""); body["permission"] != "read" {
		t.Errorf("after losing write, permission = %v, want read", body["permission"])
	}
	if status, code, _ := f.call(t, push, "POST", repo+"/reviews/R1/retitle", `{"new_title":"x"}`); status != 403 || code != "forbidden" {
		t.Errorf("retitle after losing write = %d %s, want 403 forbidden", status, code)
	}
	if status, _, _ := f.call(t, push, "GET", "/alice/demo.git/info/refs?service=git-upload-pack", ""); status != 200 {
		t.Errorf("fetch after losing write = %d, want 200", status)
	}
	// And no access at all: the repo is gone for the token.
	if _, err := f.srv.repos.RemoveGrant(context.Background(), "alice", "demo", f.bob.ULID); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := f.call(t, push, "GET", repo, ""); status != 404 {
		t.Errorf("after losing read = %d, want 404", status)
	}
}

// The gates refuse a scoped principal on their own, whatever the auth
// middleware admitted: a write through a PermRead route (comments, LGTM),
// write and admin routes, the account and site-admin routes.
func TestScopedGatesRefuseOnTheirOwn(t *testing.T) {
	t.Parallel()
	f := newScopedRepo(t)
	rec, _ := f.srv.repos.Get(context.Background(), "alice", "demo")
	root := adminUser()
	tok := scopedtokens.Token{ID: "01TOKEN", UserULID: root.ULID, RepoID: rec.ID, Scopes: []string{"read", "push"}, Branches: []string{"*"}}
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(299) })
	serve := func(h http.Handler, method, path string) int {
		r := httptest.NewRequest(method, path, strings.NewReader("{}"))
		ctx := context.WithValue(r.Context(), ctxKeyUser, &root)
		ctx = context.WithValue(ctx, ctxKeyRepo, rec)
		ctx = context.WithValue(ctx, ctxKeyScoped, scopedPrincipal{Token: tok})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r.WithContext(ctx))
		return w.Code
	}
	for _, tc := range []struct {
		name   string
		h      http.Handler
		method string
		want   int
	}{
		{"PermRead GET", f.srv.requirePerm(authz.PermRead)(ok), "GET", 299},
		{"PermRead POST (submit, comments)", f.srv.requireAuthPerm(authz.PermRead)(ok), "POST", 403},
		{"PermWrite", f.srv.requirePerm(authz.PermWrite)(ok), "POST", 403},
		{"PermAdmin", f.srv.requirePerm(authz.PermAdmin)(ok), "DELETE", 403},
		{"PermLanePush", f.srv.requirePerm(authz.PermLanePush)(ok), "POST", 403},
		{"requireAuth", f.srv.requireAuth(ok), "GET", 403},
		{"requireAdmin", f.srv.requireAdmin(ok), "GET", 403},
		{"a lane-gated op it is not admitted to", f.srv.requireWriteOrOwnLane(urlBranchStack)(ok), "POST", 403},
	} {
		if got := serve(tc.h, tc.method, "/api/v1/repos/alice/demo/x"); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}
	// A POST is a read only on the upload-pack route itself, not on a
	// path that merely ends like it.
	read := f.srv.requirePerm(authz.PermRead)(ok)
	for path, want := range map[string]int{
		"/alice/demo.git/git-upload-pack":                    299,
		"/api/v1/repos/alice/demo/x.git/git-upload-pack":     403,
		"/api/v1/repos/alice/demo/x.git%2Fgit-upload-pack":   403,
		"/api/v1/repos/alice/demo/x/y/z.git/git-upload-pack": 403,
	} {
		if got := serve(read, "POST", path); got != want {
			t.Errorf("PermRead POST %s: %d, want %d", path, got, want)
		}
	}
}

// scopedRouteAdmitted are the routes a scoped token reaches past the auth
// middleware, as chi names them: git fetch and push, every GET under a
// repo but its event stream, the four stack operations and the token's
// own record. Admitting a new route is a decision: add it here and to
// scopedAdmits together.
var scopedRouteAdmitted = map[string]bool{
	"GET /{ns}/{name}.git/info/refs":                               true,
	"POST /{ns}/{name}.git/git-upload-pack":                        true,
	"POST /{ns}/{name}.git/git-receive-pack":                       true,
	"POST /api/v1/repos/{ns}/{name}/reviews":                       true,
	"GET /api/v1/tokens/self":                                      true,
	"POST /api/v1/repos/{ns}/{name}/branches/{branch}/description": true,
	"POST /api/v1/repos/{ns}/{name}/reviews/{review_id}/abandon":   true,
	"POST /api/v1/repos/{ns}/{name}/reviews/{review_id}/retitle":   true,
	"GET /api/v1/repos/{ns}/{name}/events":                         false,
}

// Every route refuses a scoped token unless it is on the admitted list:
// the guard against a new route that would fail open.
func TestScopedTokenRouteTableWalk(t *testing.T) {
	t.Parallel()
	f := newScopedRepo(t)
	f.charStack(t, f.bob.ULID, 1, "")
	tok, _ := f.mint(t, f.bob, "alice", "demo", "feat")
	walked := 0
	err := chi.Walk(f.srv.router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		walked++
		route = strings.TrimSuffix(strings.ReplaceAll(route, "/*/", "/"), "/*")
		path := concretePath(route)
		if isLoginRoute(path) || isPublicAsset(path) {
			// The auth middleware reads no credential here: the
			// request runs as anonymous, whatever it carries.
			return nil
		}
		key := method + " " + strings.TrimSuffix(route, "/")
		admitted, listed := scopedRouteAdmitted[key]
		if !listed {
			admitted = (method == "GET" || method == "HEAD") && strings.HasPrefix(route, "/api/v1/repos/{ns}/{name}")
		}
		r := httptest.NewRequest(method, "http://x"+path, nil)
		if strings.HasSuffix(route, "/info/refs") {
			r = httptest.NewRequest(method, "http://x"+path+"?service=git-upload-pack", nil)
		}
		if got := scopedAdmits(r); got != admitted {
			t.Errorf("%s: scopedAdmits = %v, want %v", key, got, admitted)
		}
		if admitted {
			return nil
		}
		refused := func(path string) {
			t.Helper()
			req, _ := http.NewRequest(method, f.ts.URL+path, strings.NewReader("{}"))
			req.Header.Set("Authorization", "Bearer "+tok)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "token_scope") {
				t.Errorf("%s (%s) = %d %s, want 403 token_scope", key, path, res.StatusCode, body)
			}
		}
		refused(path)
		// A parameter carrying an encoded slash that, decoded, would make
		// the path read as a git route: chi still serves it on this route,
		// so it stays refused.
		if !strings.Contains(route, "{") {
			return nil
		}
		for _, v := range []string{"x.git%2Finfo%2Frefs?service=git-upload-pack", "x.git%2Fgit-upload-pack", "x.git%2Fgit-receive-pack"} {
			encoded := concretePathWith(route, v)
			if scopedAdmits(httptest.NewRequest(method, "http://x"+encoded, nil)) {
				t.Errorf("%s: %s admitted", key, encoded)
			}
			refused(encoded)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if walked < 100 {
		t.Fatalf("walked %d routes; the route table looks unwired", walked)
	}
}

// concretePathWith is concretePath with its last parameter set to v
// (unescaped), and any rest of v (a query) after the path.
func concretePathWith(route, v string) string {
	i := strings.LastIndex(route, "{")
	j := strings.Index(route[i:], "}") + i
	prefix := concretePath(route[:i])
	suffix := concretePath(route[j+1:])
	val, query, _ := strings.Cut(v, "?")
	out := prefix + val + suffix
	if query != "" {
		out += "?" + query
	}
	return out
}

// concretePath fills a chi route's parameters with values that name the
// fixture's repo, review and branch.
func concretePath(route string) string {
	parts := strings.Split(route, "/")
	for i, p := range parts {
		if !strings.HasPrefix(p, "{") {
			continue
		}
		name, suffix, _ := strings.Cut(strings.TrimPrefix(p, "{"), "}")
		name, _, _ = strings.Cut(name, ":")
		v := "x"
		switch name {
		case "ns":
			v = "alice"
		case "name":
			v = "demo"
		case "review_id":
			v = "R1"
		case "branch":
			v = "feat"
		}
		parts[i] = v + suffix
	}
	return strings.Join(parts, "/")
}

// A site admin's scoped token carries none of the staff bypasses: it is
// no site admin to the plan gates on git (isSiteAdmin) or to the API rate
// limit.
func TestScopedTokenIsNoSiteAdmin(t *testing.T) {
	t.Parallel()
	root := adminUser()
	srv, _ := newServerWithUsersAndRepos(t, []users.User{root}, nil)
	enforcePlans(t, srv)
	r := httptest.NewRequest(http.MethodGet, "/api/v1/repos/root/demo", nil)
	ctx := context.WithValue(r.Context(), ctxKeyUser, &root)
	ctx = context.WithValue(ctx, ctxKeyAuthVia, "bearer")
	admin := r.WithContext(ctx)
	scoped := r.WithContext(context.WithValue(ctx, ctxKeyScoped, scopedPrincipal{Token: scopedtokens.Token{ID: "01TOKEN", UserULID: root.ULID}}))
	if !srv.isSiteAdmin(admin) || srv.isSiteAdmin(scoped) {
		t.Errorf("isSiteAdmin: admin %v, admin's scoped token %v; want true, false", srv.isSiteAdmin(admin), srv.isSiteAdmin(scoped))
	}
	if _, _, limited := srv.apiRateBudget(admin); limited {
		t.Error("a site admin's own token is rate limited")
	}
	if _, _, limited := srv.apiRateBudget(scoped); !limited {
		t.Error("a site admin's scoped token is not rate limited")
	}
}
