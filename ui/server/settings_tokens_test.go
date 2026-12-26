package server_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/scopedtokens"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// fakeTokens is a uiserver.ScopedTokens in memory that keeps the API's
// rules: a token needs write access to its repo and a valid spec, and is
// revoked by its maker or an admin of its repo.
type fakeTokens struct {
	repos registry.Store

	mu   sync.Mutex
	toks []scopedtokens.Token
	reqs []uiserver.ScopedTokenRequest
}

func (f *fakeTokens) Mint(ctx context.Context, actor *users.User, req uiserver.ScopedTokenRequest) (string, scopedtokens.Token, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.mu.Unlock()
	ns, name, _ := strings.Cut(req.Repo, "/")
	rec, found := f.repos.Get(ctx, ns, name)
	if !found || !authz.CanRead(actor, rec) {
		return "", scopedtokens.Token{}, &uiserver.TokenRefusal{Msg: "repo not found"}
	}
	if !authz.CanWrite(actor, rec) {
		return "", scopedtokens.Token{}, &uiserver.TokenRefusal{Msg: "making a token for " + rec.QualifiedName() + " needs write access to it"}
	}
	scopes := []string{scopedtokens.ScopeRead}
	if len(req.Branches) > 0 {
		scopes = append(scopes, scopedtokens.ScopePush)
	}
	spec, err := scopedtokens.Spec{Scopes: scopes, Branches: req.Branches}.Normalize()
	if err != nil {
		return "", scopedtokens.Token{}, &uiserver.TokenRefusal{Msg: err.Error()}
	}
	days := 90
	if d, ok := strings.CutSuffix(req.ExpiresIn, "d"); ok {
		_, _ = fmt.Sscan(d, &days)
	}
	now := time.Now().UTC()
	tok := f.add(scopedtokens.Token{UserULID: actor.ULID, RepoID: rec.ID, Name: req.Name, Scopes: spec.Scopes, Branches: spec.Branches,
		CreatedAt: now.Format(time.RFC3339), ExpiresAt: now.Add(time.Duration(days) * 24 * time.Hour).Format(time.RFC3339)})
	return "gst_plain" + tok.ID, tok, nil
}

func (f *fakeTokens) add(tok scopedtokens.Token) scopedtokens.Token {
	f.mu.Lock()
	defer f.mu.Unlock()
	if tok.ID == "" {
		tok.ID = fmt.Sprintf("tok%d", len(f.toks)+1)
	}
	f.toks = append(f.toks, tok)
	return tok
}

func (f *fakeTokens) Revoke(ctx context.Context, actor *users.User, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, tok := range f.toks {
		if tok.ID != id {
			continue
		}
		rec, _ := f.repos.ByID(ctx, tok.RepoID)
		if tok.UserULID != actor.ULID && !actor.IsAdmin && (rec == nil || !authz.CanAdmin(actor, rec)) {
			break
		}
		f.toks = slices.Delete(f.toks, i, i+1)
		return nil
	}
	return &uiserver.TokenRefusal{Msg: "token not found"}
}

func (f *fakeTokens) has(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.toks, func(t scopedtokens.Token) bool { return t.ID == id })
}

func (f *fakeTokens) Of(_ context.Context, userULID string) ([]scopedtokens.Token, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []scopedtokens.Token
	for _, tok := range f.toks {
		if tok.UserULID == userULID {
			out = append(out, tok)
		}
	}
	return out, nil
}

func (f *fakeTokens) OnRepo(_ context.Context, repoID string) ([]scopedtokens.Token, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []scopedtokens.Token
	for _, tok := range f.toks {
		if tok.RepoID == repoID {
			out = append(out, tok)
		}
	}
	return out, nil
}

// tokensServer is a test server with fakeTokens wired in.
func tokensServer(t *testing.T) (*fakeTokens, *httptest.Server, uiserver.Options) {
	t.Helper()
	ft := &fakeTokens{}
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *uiserver.Options) { o.ScopedTokens = ft })
	ft.repos = opts.Repos
	return ft, hs, opts
}

func tokenRepoID(t *testing.T, opts uiserver.Options, ns, name string) string {
	t.Helper()
	rec, ok := opts.Repos.Get(context.Background(), ns, name)
	if !ok {
		t.Fatalf("no repo %s/%s", ns, name)
	}
	return rec.ID
}

// The create form offers the repos the viewer can write, makes a push
// token from the branch patterns, and shows the token once, as GS_TOKEN
// beside GS_SERVER; the page after it lists the token without it.
func TestSettingsTokens_CreateShowsTokenOnce(t *testing.T) {
	t.Parallel()
	ft, hs, opts := tokensServer(t)
	base := hs.URL
	joel, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
	alice, _ := settingsViewer(t, opts, users.User{Handle: "alice"})
	testutil.MustRegisterRepo(t, opts, "joel", "app", joel)
	testutil.MustRegisterRepo(t, opts, "alice", "secret", alice)

	status, _, html := settingsGet(t, hs, sid, "/settings")
	if status != http.StatusOK {
		t.Fatalf("GET /settings = %d", status)
	}
	for _, want := range []string{`data-settings-section="tokens"`, "data-tokens-empty", `<option value="joel/app"`, `id="settings-rail-tokens"`, "No tokens"} {
		if !strings.Contains(html, want) {
			t.Errorf("empty section lacks %q", want)
		}
	}
	if strings.Contains(html, "alice/secret") {
		t.Error("the form offers a repo the viewer cannot write")
	}

	status, body := settingsPost(t, hs, sid, "/settings/tokens", url.Values{
		"repo": {"joel/app"}, "branches": {"sync-upstream, agent/*"}, "name": {"ci"}, "expires": {"30"},
	})
	if status != http.StatusOK {
		t.Fatalf("create = %d: %s", status, body)
	}
	if len(ft.reqs) != 1 || ft.reqs[0].Repo != "joel/app" || !slices.Equal(ft.reqs[0].Branches, []string{"sync-upstream", "agent/*"}) || ft.reqs[0].ExpiresIn != "30d" || ft.reqs[0].Name != "ci" {
		t.Fatalf("Mint got %+v", ft.reqs)
	}
	for _, want := range []string{
		`data-token-created="tok1"`, `value="gst_plaintok1"`, "GS_TOKEN", "GS_SERVER", `value="` + base + `"`,
		`data-copy-from="#token-plain"`, `data-token-row="tok1"`, `data-token-scope="push"`, `data-token-branches="sync-upstream agent/*"`,
		"Never used", "expires in 30 days", `hx-swap-oob="true"`, "1 active",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("create answer lacks %q", want)
		}
	}
	if strings.Contains(body, "<script") {
		t.Error("the fragment carries a script, which CSP blocks")
	}

	_, _, html = settingsGet(t, hs, sid, "/settings")
	if strings.Contains(html, "gst_plaintok1") {
		t.Error("the token shows again after a reload")
	}
	if !strings.Contains(html, `data-token-row="tok1"`) || !strings.Contains(html, `data-token-repo="joel/app"`) {
		t.Error("the page does not list the new token")
	}
}

// A refused create shows the API's reason in the section and keeps the
// form as sent.
func TestSettingsTokens_RefusalShown(t *testing.T) {
	t.Parallel()
	ft, hs, opts := tokensServer(t)
	joel, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
	alice, _ := settingsViewer(t, opts, users.User{Handle: "alice"})
	testutil.MustRegisterRepo(t, opts, "joel", "app", joel)
	testutil.MustRegisterRepo(t, opts, "alice", "shared", alice)
	if err := opts.Repos.SetGrant(context.Background(), "alice", "shared", joel, registry.RoleRead, alice); err != nil {
		t.Fatal(err)
	}

	_, body := settingsPost(t, hs, sid, "/settings/tokens", url.Values{"repo": {"alice/shared"}, "branches": {"main2"}, "name": {"nope"}, "expires": {"90"}})
	if !strings.Contains(body, "Making a token for alice/shared needs write access to it.") || !strings.Contains(body, "data-token-error") {
		t.Errorf("write refusal not shown: %s", body)
	}
	_, body = settingsPost(t, hs, sid, "/settings/tokens", url.Values{"repo": {"joel/app"}, "branches": {"feat/["}, "name": {"bad-glob"}, "expires": {"180"}})
	for _, want := range []string{"Invalid branch pattern &#34;feat/[&#34;.", `value="bad-glob"`, `value="feat/["`, `<option value="180" selected`} {
		if !strings.Contains(body, want) {
			t.Errorf("pattern refusal lacks %q", want)
		}
	}
	if strings.Contains(body, "data-token-created") || len(ft.toks) != 0 {
		t.Error("a refused create made a token")
	}
}

// The Access choice decides the token's rights: Read sends no branches,
// whatever the hidden field still holds, and Read and push with none
// typed is refused before anything is made.
func TestSettingsTokens_Access(t *testing.T) {
	t.Parallel()
	ft, hs, opts := tokensServer(t)
	joel, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
	testutil.MustRegisterRepo(t, opts, "joel", "app", joel)

	_, _, html := settingsGet(t, hs, sid, "/settings")
	if !strings.Contains(html, `value="push" checked`) || strings.Contains(html, `value="read" checked`) {
		t.Error("the first form does not start on Read and push")
	}

	status, body := settingsPost(t, hs, sid, "/settings/tokens", url.Values{
		"repo": {"joel/app"}, "access": {"read"}, "branches": {"sync-upstream"}, "name": {"reader"}, "expires": {"30"},
	})
	if status != http.StatusOK {
		t.Fatalf("create = %d: %s", status, body)
	}
	if len(ft.reqs) != 1 || len(ft.reqs[0].Branches) != 0 {
		t.Fatalf("Mint got %+v; want one request with no branches", ft.reqs)
	}
	if !strings.Contains(body, `data-token-scope="read"`) {
		t.Error("a Read token is not listed as read only")
	}

	_, body = settingsPost(t, hs, sid, "/settings/tokens", url.Values{
		"repo": {"joel/app"}, "access": {"push"}, "branches": {"  "}, "name": {"pusher"}, "expires": {"30"},
	})
	if len(ft.reqs) != 1 {
		t.Errorf("Mint got %+v; want nothing more minted", ft.reqs)
	}
	for _, want := range []string{"Name at least one branch it may push.", "data-token-error", `value="pusher"`, `value="push" checked`} {
		if !strings.Contains(body, want) {
			t.Errorf("blank-branches refusal lacks %q", want)
		}
	}
}

// The list shows each token's last use (or none), expiry, scope and an
// expired state.
func TestSettingsTokens_List(t *testing.T) {
	t.Parallel()
	ft, hs, opts := tokensServer(t)
	joel, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
	testutil.MustRegisterRepo(t, opts, "joel", "app", joel)
	id := tokenRepoID(t, opts, "joel", "app")
	ft.add(scopedtokens.Token{ID: "used", UserULID: joel, RepoID: id, Name: "deploy-bot", Scopes: []string{"read", "push"}, Branches: []string{"bot/*"},
		CreatedAt: ago(48 * time.Hour), ExpiresAt: time.Now().Add(3 * 24 * time.Hour).UTC().Format(time.RFC3339), LastUsedAt: ago(3 * time.Hour), LastUsedIP: "198.51.100.4"})
	ft.add(scopedtokens.Token{ID: "old", UserULID: joel, RepoID: id, Name: "mirror-read", Scopes: []string{"read"},
		CreatedAt: ago(100 * 24 * time.Hour), ExpiresAt: ago(10 * 24 * time.Hour)})

	_, _, html := settingsGet(t, hs, sid, "/settings")
	for _, want := range []string{
		"Last used 3 hours ago", "198.51.100.4", "expires in 3 days", `data-token-scope="read"`, "data-token-expired",
		`aria-label="Delete mirror-read"`, `aria-label="Revoke deploy-bot"`, "1 active, 1 expiring",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("list lacks %q", want)
		}
	}
	if strings.Index(html, `data-token-row="used"`) > strings.Index(html, `data-token-row="old"`) {
		t.Error("the expired token is listed before the live one")
	}
}

// Revoke takes the viewer's own token away and answers with the section
// and its rail line; another user's token is left alone.
func TestSettingsTokens_Revoke(t *testing.T) {
	t.Parallel()
	ft, hs, opts := tokensServer(t)
	joel, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
	alice, _ := settingsViewer(t, opts, users.User{Handle: "alice"})
	testutil.MustRegisterRepo(t, opts, "joel", "app", joel)
	id := tokenRepoID(t, opts, "joel", "app")
	future := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	ft.add(scopedtokens.Token{ID: "mine", UserULID: joel, RepoID: id, Name: "ci", Scopes: []string{"read"}, CreatedAt: ago(time.Hour), ExpiresAt: future})
	ft.add(scopedtokens.Token{ID: "theirs", UserULID: alice, RepoID: id, Name: "alice-ci", Scopes: []string{"read"}, CreatedAt: ago(time.Hour), ExpiresAt: future})

	status, body := settingsPost(t, hs, sid, "/settings/tokens/mine/revoke", nil)
	if status != http.StatusOK {
		t.Fatalf("revoke = %d: %s", status, body)
	}
	if ft.has("mine") {
		t.Error("own token survived the revoke")
	}
	for _, want := range []string{`id="tokens"`, "data-tokens-empty", `id="settings-rail-tokens"`, `hx-swap-oob="true"`} {
		if !strings.Contains(body, want) {
			t.Errorf("revoke answer lacks %q", want)
		}
	}
	settingsPost(t, hs, sid, "/settings/tokens/theirs/revoke", nil)
	if !ft.has("theirs") {
		t.Error("/settings revoked another user's token")
	}
}

// A repo's admins see every token that reaches it, with its maker, and
// revoke a writer's; someone who cannot manage access does not get the
// page.
func TestRepoSettingsTokens(t *testing.T) {
	t.Parallel()
	ft := &fakeTokens{}
	f := newRepoSettingsFixtureWithOptions(t, func(o *uiserver.Options) { o.ScopedTokens = ft })
	ft.repos = f.opts.Repos
	if err := f.opts.Repos.SetGrant(context.Background(), "rowan", "widgets", f.uids["drew"], registry.RoleWrite, f.uids["rowan"]); err != nil {
		t.Fatal(err)
	}
	widgets := tokenRepoID(t, f.opts, "rowan", "widgets")
	testutil.MustRegisterRepo(t, f.opts, "drew", "other", f.uids["drew"])
	other := tokenRepoID(t, f.opts, "drew", "other")
	future := time.Now().Add(40 * 24 * time.Hour).UTC().Format(time.RFC3339)
	ft.add(scopedtokens.Token{ID: "drews", UserULID: f.uids["drew"], RepoID: widgets, Name: "drew-sync", Scopes: []string{"read", "push"}, Branches: []string{"sync"}, CreatedAt: ago(time.Hour), ExpiresAt: future})
	ft.add(scopedtokens.Token{ID: "elsewhere", UserULID: f.uids["drew"], RepoID: other, Name: "other-ci", Scopes: []string{"read"}, CreatedAt: ago(time.Hour), ExpiresAt: future})

	page := func(handle, path string) (int, string) {
		t.Helper()
		resp := f.get(t, handle, path)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	_, body := page("rowan", "/rowan/widgets/settings")
	for _, want := range []string{`data-settings-section="tokens"`, `data-token-row="drews"`, `data-token-maker="drew"`, "drew-sync", `href="/settings?token_repo=rowan%2Fwidgets#tokens"`, `id="settings-rail-tokens"`} {
		if !strings.Contains(body, want) {
			t.Errorf("repo tokens lack %q", want)
		}
	}
	if strings.Contains(body, "other-ci") {
		t.Error("a token on another repo is listed")
	}

	target := f.post(t, "rowan", "/rowan/widgets/settings/tokens/drews/revoke", nil)
	if ft.has("drews") || !strings.Contains(target, "revoked=drew-sync") || !strings.HasSuffix(target, "#tokens") {
		t.Fatalf("revoke: still there %v, redirect %q", ft.has("drews"), target)
	}
	if _, body = page("rowan", target); !strings.Contains(body, "data-repo-token-revoked") || !strings.Contains(body, "data-repo-tokens-empty") {
		t.Error("after the revoke the section does not say so")
	}
	// A token on another repo is not this page's to revoke.
	target = f.post(t, "rowan", "/rowan/widgets/settings/tokens/elsewhere/revoke", nil)
	if !ft.has("elsewhere") || !strings.Contains(target, "err=") {
		t.Errorf("another repo's token: still there %v, redirect %q", ft.has("elsewhere"), target)
	}

	// A writer, and a reader, get no repo settings at all.
	for _, who := range []string{"drew", "remy"} {
		if status, _ := page(who, "/rowan/widgets/settings"); status != http.StatusNotFound {
			t.Errorf("%s: repo settings = %d; want 404", who, status)
		}
	}
	// The make link opens /settings on this repo.
	if _, html := page("rowan", "/settings?token_repo=rowan%2Fwidgets"); !strings.Contains(html, `<option value="rowan/widgets" selected`) {
		t.Error("?token_repo= does not pick the form's repo")
	}
}
