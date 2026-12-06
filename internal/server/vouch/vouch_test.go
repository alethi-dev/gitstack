package vouch

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// fakeGit is every repo's base branch at one commit, "tip-<id>": a map of
// path to file per repo id.
type fakeGit struct {
	files   map[string]map[string]string
	readErr error
	opens   int
}

func (f *fakeGit) ReadConfig(_ context.Context, repo gitserver.RepoID, _ string, paths []string) (gitserver.ConfigFiles, error) {
	if f.readErr != nil {
		return nil, f.readErr
	}
	out := gitserver.ConfigFiles{}
	for _, p := range paths {
		if body, ok := f.files[repo.ID][p]; ok {
			out[p] = []byte(body)
		}
	}
	return out, nil
}

func (f *fakeGit) ResolveRev(_ context.Context, repo gitserver.RepoID, _ string) (gitserver.ResolvedRev, error) {
	if _, ok := f.files[repo.ID]; !ok {
		return gitserver.ResolvedRev{}, gitserver.ErrUnknownRev
	}
	return gitserver.ResolvedRev{SHA: "tip-" + repo.ID, Branch: true}, nil
}

func (f *fakeGit) StatBlob(_ context.Context, req gitserver.BlobRequest) (gitserver.BlobInfo, error) {
	body, ok := f.files[req.Repo.ID][req.Path]
	if !ok {
		return gitserver.BlobInfo{}, gitserver.ErrPathNotFound
	}
	return gitserver.BlobInfo{BlobSHA: "blob:" + body, Size: int64(len(body))}, nil
}

func (f *fakeGit) OpenBlob(ctx context.Context, req gitserver.BlobRequest) (gitserver.BlobInfo, io.ReadCloser, error) {
	f.opens++
	info, err := f.StatBlob(ctx, req)
	if err != nil {
		return info, nil, err
	}
	return info, io.NopCloser(strings.NewReader(f.files[req.Repo.ID][req.Path])), nil
}

type fakeRepos map[string]*registry.Repo

func (r fakeRepos) Get(_ context.Context, ns, name string) (*registry.Repo, bool) {
	rec, ok := r[ns+"/"+name]
	return rec, ok
}

type fakeAccounts []Account

func (a fakeAccounts) ByNames(_ context.Context, logins, handles []string) ([]Account, error) {
	var out []Account
	for _, acc := range a {
		for _, l := range logins {
			if strings.EqualFold(acc.GitHubLogin, l) {
				out = append(out, acc)
			}
		}
		for _, h := range handles {
			if strings.EqualFold(acc.Handle, h) {
				out = append(out, acc)
			}
		}
	}
	return out, nil
}

var (
	widget = &registry.Repo{ID: "w", Namespace: "acme", Name: "widget", OwnerULID: "OWNER", Visibility: registry.VisibilityPublic, WriteCollabs: []string{"WRITER"}}
	alice  = &users.User{ULID: "ALICE", Handle: "alice", GitHubID: 7, GitHubLogin: "Alice-GH"}
	bob    = &users.User{ULID: "BOB", Handle: "bob"}
	writer = &users.User{ULID: "WRITER", Handle: "wren"}
)

func gateFor(t *testing.T, policy, list string, extra ...func(*fakeGit, fakeRepos)) (*Gate, *fakeGit) {
	t.Helper()
	files := map[string]string{}
	if policy != "" {
		files[reviewpolicy.PolicyPath] = policy
	}
	if list != "" {
		files[".github/VOUCHED.td"] = list
	}
	git := &fakeGit{files: map[string]map[string]string{"w": files}}
	repos := fakeRepos{"acme/widget": widget}
	for _, f := range extra {
		f(git, repos)
	}
	return New(Config{Settings: git, Reads: git, Repos: repos, PublicURL: "https://gitstack.sh"}), git
}

const lanesPolicy = "[vouch]\nrequire = [\"lanes\"]\nrequest = \"#1\"\n"

func TestCheck(t *testing.T) {
	cases := []struct {
		name    string
		policy  string
		list    string
		user    *users.User
		surface Surface
		want    string // refusal code, "" for allowed
	}{
		{"no vouch table gates nothing", "[issues]\nrequire_fixes = false\n", "-github:alice-gh\n", alice, SurfaceLanes, ""},
		{"no policy gates nothing", "", "", bob, SurfaceLanes, ""},
		{"writer passes unvouched", lanesPolicy, "", writer, SurfaceLanes, ""},
		{"writer passes denounced", lanesPolicy, "-gitstack:wren\n", writer, SurfaceComments, ""},
		{"server actor passes", lanesPolicy, "", &users.User{ULID: refs.SystemULID, Handle: "system"}, SurfaceLanes, ""},
		{"unvouched refused on lanes", lanesPolicy, "", bob, SurfaceLanes, CodeRequired},
		{"unvouched may comment", lanesPolicy, "", bob, SurfaceComments, ""},
		{"issues not required", lanesPolicy, "", bob, SurfaceIssues, ""},
		{"issues required", "[vouch]\nrequire = [\"issues\"]\n", "", bob, SurfaceIssues, CodeRequired},
		{"no require gates lanes", "[vouch]\n", "", bob, SurfaceLanes, CodeRequired},
		{"no require leaves issues open", "[vouch]\n", "", bob, SurfaceIssues, ""},
		{"no require still refuses a denounced issue", "[vouch]\n", "-gitstack:bob\n", bob, SurfaceIssues, CodeDenounced},
		{"empty require gates no one unvouched", "[vouch]\nrequire = []\n", "", bob, SurfaceLanes, ""},
		{"empty require still refuses denounced", "[vouch]\nrequire = []\n", "-gitstack:bob\n", bob, SurfaceLanes, CodeDenounced},
		{"vouched by github login", lanesPolicy, "github:alice-gh\n", alice, SurfaceLanes, ""},
		{"vouched by bare login", lanesPolicy, "Alice-GH first PR\n", alice, SurfaceLanes, ""},
		{"vouched by handle", lanesPolicy, "gitstack:alice\n", alice, SurfaceLanes, ""},
		{"bare handle is github's, not ours", lanesPolicy, "bob\n", bob, SurfaceLanes, CodeRequired},
		{"another server's platform does not match", lanesPolicy, "git.acme.com:bob\n", bob, SurfaceLanes, CodeRequired},
		{"denounced refused on comments", lanesPolicy, "-github:alice-gh spam\n", alice, SurfaceComments, CodeDenounced},
		{"denounce wins over a vouch under another name", lanesPolicy, "gitstack:alice\n-alice-gh\n", alice, SurfaceLanes, CodeDenounced},
		{"first entry decides within a name", lanesPolicy, "github:alice-gh\n-alice-gh\n", alice, SurfaceLanes, ""},
		{"invalid vouch table gates both", "[vouch]\nrequire = [\"prs\"]\n", "", bob, SurfaceIssues, CodeRequired},
		{"denounced from invalid table", "[vouch]\nbogus = 1\n", "-gitstack:bob\n", bob, SurfaceComments, CodeDenounced},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g, _ := gateFor(t, tc.policy, tc.list)
			got := g.Check(context.Background(), widget, tc.user, tc.surface)
			switch {
			case tc.want == "" && got != nil:
				t.Fatalf("refused %v; want allowed", got)
			case tc.want != "" && (got == nil || got.Code != tc.want):
				t.Fatalf("got %v; want %s", got, tc.want)
			}
		})
	}
}

// The refusals read as the design shows them.
func TestRefusalText(t *testing.T) {
	g, _ := gateFor(t, lanesPolicy, "-gitstack:bob\n")
	got := g.Check(context.Background(), widget, alice, SurfaceLanes)
	want := "remote: error: vouch_required: acme/widget takes lane stacks only from vouched contributors.\n" +
		"remote: A maintainer can add github:alice-gh to .github/VOUCHED.td. Ask at https://gitstack.sh/acme/widget/issues/1\n"
	if got == nil || got.Remote() != want {
		t.Fatalf("refusal = %q\nwant %q", got.Remote(), want)
	}
	if got.Entry != "github:alice-gh" || got.File != ".github/VOUCHED.td" || got.RequestURL != "https://gitstack.sh/acme/widget/issues/1" || got.HTTPStatus() != 403 {
		t.Fatalf("refusal fields = %+v", got)
	}
	d := g.Check(context.Background(), widget, bob, SurfaceComments)
	if d == nil || d.Remote() != "remote: error: vouch_denounced: the maintainers of acme/widget denounced you in .github/VOUCHED.td\n" {
		t.Fatalf("denounce = %v", d)
	}
	g, _ = gateFor(t, "[vouch]\nrequire = [\"issues\"]\n", "")
	i := g.Check(context.Background(), widget, bob, SurfaceIssues)
	if i == nil || i.Text() != "acme/widget takes issues only from vouched contributors. A maintainer can add gitstack:bob to .github/VOUCHED.td." {
		t.Fatalf("issue refusal = %v", i)
	}
}

// The entry names the list in force, wherever it lives.
func TestRefusalNamesListInForce(t *testing.T) {
	g, _ := gateFor(t, lanesPolicy, "", func(git *fakeGit, _ fakeRepos) { git.files["w"]["VOUCHED.td"] = "carol\n" })
	if r := g.Check(context.Background(), widget, bob, SurfaceLanes); r == nil || r.File != "VOUCHED.td" {
		t.Fatalf("root list: %+v", r)
	}
	g, _ = gateFor(t, "[vouch]\nfile = \"docs/TRUST.td\"\n", "gitstack:bob\n")
	if r := g.Check(context.Background(), widget, bob, SurfaceLanes); r == nil || r.File != "docs/TRUST.td" {
		t.Fatalf("named list that does not exist yet: %+v (the default place is not read when file is set)", r)
	}
}

func TestFailsClosed(t *testing.T) {
	g, git := gateFor(t, lanesPolicy, "gitstack:bob\n")
	git.readErr = errors.New("disk on fire")
	if r := g.Check(context.Background(), widget, bob, SurfaceComments); r == nil || r.Code != CodeUnavailable || r.HTTPStatus() != 503 {
		t.Fatalf("unreadable policy: %v", r)
	}
	g, _ = gateFor(t, lanesPolicy, "gitstack:bob\n"+strings.Repeat("#\n", MaxFileBytes/2))
	if r := g.Check(context.Background(), widget, bob, SurfaceLanes); r == nil || r.Code != CodeUnavailable {
		t.Fatalf("list over 1 MiB: %v", r)
	}
	if _, err := g.List(context.Background(), widget); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("List over 1 MiB: %v", err)
	}
}

func TestListIsCachedByBlob(t *testing.T) {
	g, git := gateFor(t, lanesPolicy, "gitstack:bob\n")
	for range 3 {
		if r := g.Check(context.Background(), widget, bob, SurfaceLanes); r != nil {
			t.Fatal(r)
		}
	}
	if git.opens != 1 {
		t.Fatalf("read the list %d times; want once", git.opens)
	}
}

// A GitHub login two accounts hold (one stale after a rename) vouches for
// neither and denounces both.
func TestSharedLogin(t *testing.T) {
	stale := Account{ULID: "OLD", Handle: "old", GitHubID: 9, GitHubLogin: "alice-gh"}
	accounts := fakeAccounts{{ULID: alice.ULID, Handle: alice.Handle, GitHubID: 7, GitHubLogin: "Alice-GH"}, stale}
	for _, tc := range []struct {
		list string
		want string
	}{{"github:alice-gh\n", CodeRequired}, {"-github:alice-gh\n", CodeDenounced}, {"github:alice-gh\ngitstack:alice\n", ""}} {
		g, _ := gateFor(t, lanesPolicy, tc.list)
		g.cfg.Accounts = accounts
		r := g.Check(context.Background(), widget, alice, SurfaceLanes)
		if (tc.want == "" && r != nil) || (tc.want != "" && (r == nil || r.Code != tc.want)) {
			t.Errorf("%q: got %v; want %q", tc.list, r, tc.want)
		}
	}
}

func TestDenounceFrom(t *testing.T) {
	shared := &registry.Repo{ID: "s", Namespace: "acme", Name: "shared-trust", Visibility: registry.VisibilityPublic}
	secret := &registry.Repo{ID: "p", Namespace: "acme", Name: "secret", Visibility: registry.VisibilityPrivate}
	other := &registry.Repo{ID: "o", Namespace: "acme", Name: "custom", Visibility: registry.VisibilityPublic}
	setup := func(git *fakeGit, repos fakeRepos) {
		repos["acme/shared-trust"], repos["acme/secret"], repos["acme/custom"] = shared, secret, other
		git.files["s"] = map[string]string{"VOUCHED.td": "gitstack:carol\n-gitstack:bob spam\n"}
		git.files["p"] = map[string]string{"VOUCHED.td": "-gitstack:dan\n"}
		git.files["o"] = map[string]string{reviewpolicy.PolicyPath: "[vouch]\nfile = \"T.td\"\n", "T.td": "-gitstack:erin\n"}
	}
	policy := "[vouch]\nrequire = [\"lanes\"]\ndenounce_from = [\"acme/shared-trust\", \"acme/secret\", \"acme/gone\", \"acme/custom\", \"acme/widget\"]\n"
	g, _ := gateFor(t, policy, "gitstack:bob\n", setup)
	ctx := context.Background()
	r := g.Check(ctx, widget, bob, SurfaceComments)
	if r == nil || r.Code != CodeDenounced || r.Source != "acme/shared-trust" || r.Message != "the maintainers of acme/widget denounced you in acme/shared-trust" {
		t.Fatalf("imported denounce beats the repo's own vouch: %+v", r)
	}
	carol := &users.User{ULID: "CAROL", Handle: "carol"}
	if r := g.Check(ctx, widget, carol, SurfaceLanes); r == nil || r.Code != CodeRequired {
		t.Fatalf("an imported vouch must never apply: %v", r)
	}
	if r := g.Check(ctx, widget, &users.User{ULID: "DAN", Handle: "dan"}, SurfaceComments); r != nil {
		t.Fatalf("a private repo's list was applied: %v", r)
	}
	if r := g.Check(ctx, widget, &users.User{ULID: "ERIN", Handle: "erin"}, SurfaceComments); r == nil || r.Source != "acme/custom" {
		t.Fatalf("the listed repo's own [vouch] file: %v", r)
	}
	list, err := g.List(ctx, widget)
	if err != nil {
		t.Fatal(err)
	}
	var skipped []string
	for _, imp := range list.Imports {
		if imp.Skipped != "" {
			skipped = append(skipped, imp.Repo+": "+imp.Skipped)
		}
	}
	want := []string{"acme/secret: no public repository by that name on this server", "acme/gone: no public repository by that name on this server"}
	if strings.Join(skipped, "|") != strings.Join(want, "|") || len(list.Imports) != 4 {
		t.Fatalf("imports = %+v", list.Imports)
	}
}

func TestPlatform(t *testing.T) {
	for in, want := range map[string]string{
		"https://gitstack.sh":          "gitstack",
		"https://GitStack.sh/":         "gitstack",
		"https://git.acme.com:8443":    "git.acme.com",
		"https://127.0.0.1:24123":      "127.0.0.1",
		"http://localhost:8080":        "localhost",
		"":                             "localhost",
		"https://[::1]:9000/somewhere": "--1",
	} {
		if got := Platform(in); got != want {
			t.Errorf("Platform(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEntryFor(t *testing.T) {
	g, _ := gateFor(t, "", "")
	if got := g.EntryFor(alice); got != "github:alice-gh" {
		t.Errorf("linked account: %q", got)
	}
	if got := g.EntryFor(bob); got != "gitstack:bob" {
		t.Errorf("unlinked account: %q", got)
	}
}
