package server_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/httpapi"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// The create card's GitStack-only create: a repo hosted here with no GitHub
// repository, made by the same create gs repo create runs. A viewer with no
// GitHub account (a passkey signup) leads with it; a GitHub viewer gets it
// as the second choice; a server with no GitHub App offers only it.

type plainCreateEnv struct {
	base, sid string
	opts      uiserver.Options
	creates   *[]uiserver.RepoCreateRequest
}

// plainCreateServer is a server with one signed-in viewer u, the GitHub App
// when app is set, and Options.CreateRepo: create when given, else the JSON
// API's own create over the same stores.
func plainCreateServer(t *testing.T, u users.User, app bool, create func(uiserver.RepoCreateRequest) (registry.Repo, error)) plainCreateEnv {
	t.Helper()
	var reqs []uiserver.RepoCreateRequest
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *uiserver.Options) {
		if app {
			provider, err := githubapp.NewProvider(config.GitHubAppConfig{Mode: "local", LocalRepoRoot: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			o.GitHubAppEnabled = true
			o.GitHubAppMode = "github"
			o.GitHubAppProvider = provider
			o.CreateGitHubRepo = func(context.Context, uiserver.GitHubCreateRequest) (registry.Repo, bool, error) {
				t.Error("the GitStack-only create reached the GitHub create")
				return registry.Repo{}, false, nil
			}
		}
		if create != nil {
			o.CreateRepo = func(_ context.Context, req uiserver.RepoCreateRequest) (registry.Repo, error) {
				reqs = append(reqs, req)
				return create(req)
			}
			return
		}
		api, err := httpapi.New(&config.Config{RepoRoot: o.RepoRoot}, "", o.Users, o.Repos, o.Sessions, o.Devices, o.Bus)
		if err != nil {
			t.Fatal(err)
		}
		api.WithOrgNamespaces(o.OrgNamespaces)
		api.WithOrgMembers(o.OrgMembers)
		o.CreateRepo = func(ctx context.Context, req uiserver.RepoCreateRequest) (registry.Repo, error) {
			reqs = append(reqs, req)
			return api.CreateRepo(ctx, req)
		}
	})
	u.ULID, _ = ulid.New()
	u.CreatedAt = "2026-05-22T00:00:00Z"
	if err := opts.Users.Add(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	sid := randID(t)
	opts.Sessions.Put(context.Background(), sid, sessions.Session{UserULID: u.ULID, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour)})
	return plainCreateEnv{base: hs.URL, sid: sid, opts: opts, creates: &reqs}
}

// post sends the card's form to path the way htmx does.
func (e plainCreateEnv) post(t *testing.T, path string, form url.Values) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.base+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-fixture-token")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: e.sid})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

func readBody(t *testing.T, res *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// createCard is the create card's markup in a page.
func createCard(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, `id="github-create-card"`)
	if i < 0 {
		t.Fatalf("no create card:\n%s", body)
	}
	j := strings.Index(body[i:], "</details>")
	if j < 0 {
		t.Fatalf("create card not closed:\n%s", body[i:])
	}
	return body[i : i+j]
}

func TestCreateCard_NoGitHubAccountLeadsWithPlainCreate(t *testing.T) {
	t.Parallel()
	e := plainCreateServer(t, users.User{Handle: "pk"}, true, nil)
	card := createCard(t, connectFirstGet(t, e.base, e.sid, "/pk"))
	for _, want := range []string{
		`hx-post="/pk/-/create"`, `formaction="/pk/-/create"`, `data-gs-plain-create`,
		">Create</button>", "Create on GitHub",
	} {
		if !strings.Contains(card, want) {
			t.Errorf("card missing %q\n%s", want, card)
		}
	}
	if strings.Contains(card, `id="github-create-owner"`) {
		t.Errorf("card asks for a GitHub account:\n%s", card)
	}
	if strings.Contains(card, "Create without GitHub") {
		t.Errorf("plain-first card repeats the plain create:\n%s", card)
	}
	if i, j := strings.Index(card, "data-gs-plain-create"), strings.Index(card, "Create on GitHub"); i > j {
		t.Errorf("Create on GitHub comes before the plain create:\n%s", card)
	}
	assertNoEmDash(t, card)
}

func TestCreateCard_GitHubViewerGetsPlainCreateSecond(t *testing.T) {
	t.Parallel()
	e := plainCreateServer(t, users.User{Handle: "pk", GitHubID: 41, GitHubLogin: "pk-gh"}, true, nil)
	card := createCard(t, connectFirstGet(t, e.base, e.sid, "/pk"))
	if owner := ownerField(t, card); !strings.Contains(owner, `value="pk-gh"`) || !strings.Contains(owner, "required") {
		t.Errorf("owner field: %s", owner)
	}
	i, j := strings.Index(card, ">Create</button>"), strings.Index(card, "Create without GitHub")
	if i < 0 || j < 0 || j < i {
		t.Errorf("want the GitHub Create, then Create without GitHub:\n%s", card)
	}
	for _, want := range []string{`hx-post="/pk/-/create"`, "formnovalidate", "gs-btn-secondary"} {
		if !strings.Contains(card[i:], want) {
			t.Errorf("plain create button missing %q\n%s", want, card[i:])
		}
	}
}

func TestCreateCard_NoGitHubAppOffersOnlyPlainCreate(t *testing.T) {
	t.Parallel()
	e := plainCreateServer(t, users.User{Handle: "pk"}, false, nil)
	card := createCard(t, connectFirstGet(t, e.base, e.sid, "/pk"))
	if !strings.Contains(card, `hx-post="/pk/-/create"`) {
		t.Errorf("no plain create:\n%s", card)
	}
	for _, unwanted := range []string{"Create on GitHub", "Create without GitHub", `id="github-create-owner"`, "/github/app/user/start"} {
		if strings.Contains(card, unwanted) {
			t.Errorf("card without a GitHub App shows %q\n%s", unwanted, card)
		}
	}
}

// The create goes through the API's own create, and the browser is sent to
// the new repo's page, which shows how to push to the empty repo.
func TestPlainCreate_CreatesAndGoesToTheRepo(t *testing.T) {
	t.Parallel()
	e := plainCreateServer(t, users.User{Handle: "pk"}, true, nil)
	res := e.post(t, "/pk/-/create", url.Values{"name": {"widget"}, "visibility": {"public"}, "github_owner": {""}})
	if res.StatusCode != http.StatusNoContent || res.Header.Get("HX-Redirect") != "/pk/widget" {
		t.Fatalf("create: %d HX-Redirect=%q\n%s", res.StatusCode, res.Header.Get("HX-Redirect"), readBody(t, res))
	}
	rec, ok := e.opts.Repos.Get(context.Background(), "pk", "widget")
	if !ok {
		t.Fatal("repo not registered")
	}
	if rec.Visibility != registry.VisibilityPublic || rec.GitHubLink.Owner != "" {
		t.Errorf("repo = %+v, want public with no GitHub link", rec)
	}
	if got := *e.creates; len(got) != 1 || got[0].Namespace != "pk" || got[0].Name != "widget" || got[0].Seed {
		t.Errorf("create requests = %+v", got)
	}

	page := connectFirstGet(t, e.base, e.sid, "/pk/widget")
	if !strings.Contains(page, `data-testid="repo-empty"`) || !strings.Contains(page, "gs clone pk/widget") || !strings.Contains(page, "git remote add origin ") {
		t.Errorf("new repo page has no push instructions:\n%s", page)
	}

	// A second create of the same name is refused in the card.
	res = e.post(t, "/pk/-/create", url.Values{"name": {"widget"}})
	body := readBody(t, res)
	if res.StatusCode != http.StatusOK || !strings.Contains(body, "A GitStack repository with that name already exists.") {
		t.Errorf("duplicate: %d\n%s", res.StatusCode, body)
	}
	if !strings.Contains(body, `value="widget"`) || !strings.Contains(body, `hx-post="/pk/-/create"`) {
		t.Errorf("refused card lost the form:\n%s", body)
	}
}

// Who may create where is the API's call: another user's namespace is
// refused there, and the card says so.
func TestPlainCreate_OwnerIsTheAPIs(t *testing.T) {
	t.Parallel()
	e := plainCreateServer(t, users.User{Handle: "pk"}, false, nil)
	other, _ := ulid.New()
	if err := e.opts.Users.Add(context.Background(), users.User{ULID: other, Handle: "someone", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	body := readBody(t, e.post(t, "/someone/-/create", url.Values{"name": {"widget"}}))
	if !strings.Contains(body, "You can&#39;t create repositories here.") {
		t.Errorf("other namespace:\n%s", body)
	}
	if _, ok := e.opts.Repos.Get(context.Background(), "someone", "widget"); ok {
		t.Error("created in another user's namespace")
	}
}

func TestPlainCreate_RefusalsReadInTheCard(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"plan limit", &uiserver.GitHubRepoError{Status: http.StatusPaymentRequired, Code: "plan_required",
			Message: "This namespace has reached its fair-use repository limit. Email help@example.com to raise it."},
			"This namespace has reached its fair-use repository limit."},
		{"overloaded", &uiserver.GitHubRepoError{Status: http.StatusServiceUnavailable, Code: "create_import_overloaded", Message: "x"},
			"Too many repositories are being created right now."},
		{"internal", &uiserver.GitHubRepoError{Status: http.StatusInternalServerError, Code: "git_init", Message: "internal error"},
			"GitStack repository creation failed."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := plainCreateServer(t, users.User{Handle: "pk"}, true, func(uiserver.RepoCreateRequest) (registry.Repo, error) {
				return registry.Repo{}, c.err
			})
			body := readBody(t, e.post(t, "/pk/-/create", url.Values{"name": {"widget"}}))
			if !strings.Contains(body, c.want) {
				t.Errorf("card missing %q\n%s", c.want, body)
			}
			// Still the passkey viewer's plain-first card.
			if strings.Contains(body, `id="github-create-owner"`) {
				t.Errorf("refused card switched to the GitHub form:\n%s", body)
			}
		})
	}
	// A bad name never reaches the create.
	e := plainCreateServer(t, users.User{Handle: "pk"}, true, func(uiserver.RepoCreateRequest) (registry.Repo, error) {
		t.Error("create called for a bad name")
		return registry.Repo{}, nil
	})
	if body := readBody(t, e.post(t, "/pk/-/create", url.Values{"name": {"no spaces"}})); !strings.Contains(body, "Repository name can use letters") {
		t.Errorf("bad name:\n%s", body)
	}
}

// A GitHub create's answer keeps the GitHub form, so a viewer partway
// through connecting GitHub is not switched back to the plain create.
func TestCreateCard_GitHubAnswerKeepsTheGitHubForm(t *testing.T) {
	t.Parallel()
	e := plainCreateServer(t, users.User{Handle: "pk"}, true, nil)
	body := readBody(t, e.post(t, "/pk/create/github", url.Values{"name": {"widget"}}))
	if !strings.Contains(body, `data-waiting-auth="true"`) {
		t.Fatalf("GitHub create did not wait on the connect:\n%s", body)
	}
	ownerField(t, body)
	if !strings.Contains(body, "Create without GitHub") {
		t.Errorf("GitHub form lost its plain create:\n%s", body)
	}
}

// An org takes web creates from its managers only, the same rule as the
// card and the GitHub create; a plain member is refused before the create.
func TestPlainCreate_OrgNeedsAManager(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		role    string
		created bool
	}{{registry.OrgRoleMember, false}, {registry.OrgRoleOwner, true}} {
		t.Run(c.role, func(t *testing.T) {
			e := plainCreateServer(t, users.User{Handle: "pk"}, false, nil)
			pk, _ := e.opts.Users.ByHandle(ctx, "pk")
			if err := e.opts.OrgNamespaces.Add(ctx, registry.OrgNamespace{
				Handle: "acme", DisplayName: "Acme", CreatedByULID: pk.ULID, CreatedAt: "2026-05-22T00:00:00Z",
			}); err != nil {
				t.Fatal(err)
			}
			if err := e.opts.OrgMembers.Upsert(ctx, registry.OrgMember{
				OrgHandle: "acme", UserULID: pk.ULID, Role: c.role, CreatedAt: "2026-05-22T00:00:00Z",
			}); err != nil {
				t.Fatal(err)
			}
			res := e.post(t, "/acme/-/create", url.Values{"name": {"widget"}})
			_, ok := e.opts.Repos.Get(ctx, "acme", "widget")
			if c.created {
				if res.StatusCode != http.StatusNoContent || res.Header.Get("HX-Redirect") != "/acme/widget" || !ok {
					t.Fatalf("manager create: %d HX-Redirect=%q created=%v\n%s", res.StatusCode, res.Header.Get("HX-Redirect"), ok, readBody(t, res))
				}
				return
			}
			if res.StatusCode != http.StatusNotFound || ok || len(*e.creates) != 0 {
				t.Fatalf("member create: %d created=%v creates=%+v", res.StatusCode, ok, *e.creates)
			}
		})
	}
}

// A namespace that is no user or org reads as a plain refusal.
func TestPlainCreate_UnknownNamespace(t *testing.T) {
	t.Parallel()
	e := plainCreateServer(t, users.User{Handle: "pk"}, false, nil)
	body := readBody(t, e.post(t, "/nobody/-/create", url.Values{"name": {"widget"}}))
	if !strings.Contains(body, "You can&#39;t create repositories here.") {
		t.Errorf("unknown namespace:\n%s", body)
	}
}
