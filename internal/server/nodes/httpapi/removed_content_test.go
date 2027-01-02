package httpapinode

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/gitcaches"
	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local/rewrite/rewritetest"
	"github.com/alethi-dev/gitstack/internal/server/httpapi"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// marker is the text a history rewrite removes here. It is in a file's
// text, a file's name, a folder's name, a commit's message, the README and
// a patchset that never landed.
const marker = "zqcanaryq"

// probe says how the test asks one GET route for the marker.
type probe struct {
	// paths are requests of the route. {c} stands for the id of every
	// commit that has the marker, in full and shortened, and for main;
	// {full} for the full ids; {obj} for the id of a folder and of a file
	// that has it.
	paths []string
	// shows: at least one of the requests has the marker in its answer
	// before the rewrite. A probe that shows nothing proves nothing, so
	// every route that reads content says so.
	shows bool
	// none is why the route has nothing of a repo's content to ask for.
	none string
}

// repoProbes has every GET route under a repo. A route added without an
// entry fails the test: say how to ask it for content, or why it has none.
var repoProbes = map[string]probe{
	"/{ns}/{name}":                                    {paths: []string{"/acme/leak"}, shows: true},
	"/{ns}/{name}.git/":                               {none: "git's transport, which the storage core's tests ask with a real client"},
	"/{ns}/{name}.git/info/refs":                      {none: "git's transport, as above"},
	"/{ns}/{name}/-/branch-menu":                      {paths: []string{"/acme/leak/-/branch-menu?rev={c}&kind=tree"}},
	"/{ns}/{name}/-/repo-branch-menu":                 {paths: []string{"/acme/leak/-/repo-branch-menu"}},
	"/{ns}/{name}/-/code-search":                      {paths: []string{"/acme/leak/-/code-search?q=is+the+key&rev={c}"}, shows: true},
	"/{ns}/{name}/-/last-change":                      {paths: []string{"/acme/leak/-/last-change?rev={c}&sha={full}&path=dir-" + marker, "/acme/leak/-/last-change?rev=main&sha={full}"}, shows: true},
	"/{ns}/{name}/-/line-map":                         {paths: []string{"/acme/leak/-/line-map?rev=main&from={c}&path=code.go&start=1&end=3"}},
	"/{ns}/{name}/-/references":                       {paths: []string{"/acme/leak/-/references?name=" + marker + "&rev={c}"}, shows: true},
	"/{ns}/{name}/-/stack-cards":                      {paths: []string{"/acme/leak/-/stack-cards"}},
	"/{ns}/{name}/blob/{rev}/*":                       {paths: []string{"/acme/leak/blob/{c}/code.go", "/acme/leak/blob/{c}/README.md", "/acme/leak/blob/{obj}/code.go"}, shows: true},
	"/{ns}/{name}/tree/{rev}":                         {paths: []string{"/acme/leak/tree/{c}", "/acme/leak/tree/{obj}"}},
	"/{ns}/{name}/tree/{rev}/*":                       {paths: []string{"/acme/leak/tree/{c}/", "/acme/leak/tree/{c}/dir-" + marker}, shows: true},
	"/{ns}/{name}/branches/{branch}":                  {paths: []string{"/acme/leak/branches/side", "/acme/leak/branches/feat"}},
	"/{ns}/{name}/branches/{branch}/uncovered":        {paths: []string{"/acme/leak/branches/side/uncovered"}},
	"/{ns}/{name}/commit/{sha}":                       {paths: []string{"/acme/leak/commit/{c}"}, shows: true},
	"/{ns}/{name}/commits":                            {paths: []string{"/acme/leak/commits", "/acme/leak/commits?branch={c}"}},
	"/{ns}/{name}/history":                            {paths: []string{"/acme/leak/history", "/acme/leak/history?branch={c}"}},
	"/{ns}/{name}/history/approvers":                  {paths: []string{"/acme/leak/history/approvers?q=a"}},
	"/{ns}/{name}/history/commits":                    {paths: []string{"/acme/leak/history/commits", "/acme/leak/history/commits?branch={c}", "/acme/leak/history/commits?path=code.go"}, shows: true},
	"/{ns}/{name}/history/paths":                      {paths: []string{"/acme/leak/history/paths?q=" + marker, "/acme/leak/history/paths?q=" + marker + "&branch={c}"}, shows: true},
	"/{ns}/{name}/icon":                               {paths: []string{"/acme/leak/icon"}},
	"/{ns}/{name}/issues":                             {none: "issues are the app's own text"},
	"/{ns}/{name}/issues/{ref}":                       {none: "issues are the app's own text"},
	"/{ns}/{name}/issues/new":                         {paths: []string{"/acme/leak/issues/new"}},
	"/{ns}/{name}/issues/similar":                     {none: "issues are the app's own text"},
	"/{ns}/{name}/issues/suggest":                     {none: "issues are the app's own text"},
	"/{ns}/{name}/reviews/{reviewId}":                 {paths: []string{"/acme/leak/reviews/R1", "/acme/leak/reviews/R2", "/acme/leak/reviews/R1?file=code.go"}, shows: true},
	"/{ns}/{name}/reviews/{reviewId}/{patchset}":      {paths: []string{"/acme/leak/reviews/R1/1", "/acme/leak/reviews/R2/1"}, shows: true},
	"/{ns}/{name}/reviews/{reviewId}/{patchset}/rail": {paths: []string{"/acme/leak/reviews/R1/1/rail", "/acme/leak/reviews/R2/1/rail"}},
	"/{ns}/{name}/reviews/{reviewId}/pr-comments":     {none: "a GitHub pull request's comments"},
	"/{ns}/{name}/reviews/from-branches/preview":      {paths: []string{"/acme/leak/reviews/from-branches/preview?branch=side&base=main"}},
	"/{ns}/{name}/reviews/merged":                     {paths: []string{"/acme/leak/reviews/merged"}},
	"/{ns}/{name}/settings":                           {paths: []string{"/acme/leak/settings"}},
	"/{ns}/{name}/settings/removed-file":              {none: "a form that names a file to an owner who has its id"},
	"/{ns}/{name}/settings/rewrites/{id}":             {none: "asked once there is a rewrite (rewritePages)"},
	"/{ns}/{name}/settings/rewrites/{id}/commits":     {none: "as above"},
	"/{ns}/{name}/settings/rewrites/{id}/diff":        {none: "as above"},
	"/{ns}/{name}/settings/rewrites/{id}/status":      {none: "as above"},
	"/{ns}/{name}/stacks":                             {paths: []string{"/acme/leak/stacks"}},

	"/api/v1/repos/{ns}/{name}/":                                 {paths: []string{"/api/v1/repos/acme/leak/"}},
	"/api/v1/repos/{ns}/{name}/blob/{rev}/*":                     {paths: []string{"/api/v1/repos/acme/leak/blob/{c}/code.go", "/api/v1/repos/acme/leak/blob/{c}/code.go?raw=1", "/api/v1/repos/acme/leak/blob/{obj}/code.go"}, shows: true},
	"/api/v1/repos/{ns}/{name}/blocks":                           {none: "accounts the repo blocks"},
	"/api/v1/repos/{ns}/{name}/branches/{branch}/manifest":       {paths: []string{"/api/v1/repos/acme/leak/branches/feat/manifest"}},
	"/api/v1/repos/{ns}/{name}/branches/{branch}/uncovered/diff": {paths: []string{"/api/v1/repos/acme/leak/branches/side/uncovered/diff?file=code.go"}},
	"/api/v1/repos/{ns}/{name}/builders":                         {none: "the repo's CI builders"},
	"/api/v1/repos/{ns}/{name}/cla":                              {paths: []string{"/api/v1/repos/acme/leak/cla"}},
	"/api/v1/repos/{ns}/{name}/commit/{sha}/diff":                {paths: []string{"/api/v1/repos/acme/leak/commit/{c}/diff?file=code.go", "/api/v1/repos/acme/leak/commit/{full}/diff?file=code.go&rv=" + uiserver.DiffRenderVersion()}, shows: true},
	"/api/v1/repos/{ns}/{name}/commit/{sha}/review":              {paths: []string{"/api/v1/repos/acme/leak/commit/{c}/review"}},
	"/api/v1/repos/{ns}/{name}/commits/{sha}/checks":             {paths: []string{"/api/v1/repos/acme/leak/commits/{full}/checks"}},
	"/api/v1/repos/{ns}/{name}/compare/*":                        {paths: []string{"/api/v1/repos/acme/leak/compare/base...{c}"}, shows: true},
	"/api/v1/repos/{ns}/{name}/diff-context":                     {paths: []string{"/api/v1/repos/acme/leak/diff-context?path=code.go&sha={full}&start=1&end=3"}, shows: true},
	"/api/v1/repos/{ns}/{name}/events":                           {none: "a stream of ids"},
	"/api/v1/repos/{ns}/{name}/integrations":                     {none: "the repo's connections"},
	"/api/v1/repos/{ns}/{name}/issues":                           {none: "issues are the app's own text"},
	"/api/v1/repos/{ns}/{name}/issues/{ref}":                     {none: "issues are the app's own text"},
	"/api/v1/repos/{ns}/{name}/issues/templates":                 {paths: []string{"/api/v1/repos/acme/leak/issues/templates"}},
	"/api/v1/repos/{ns}/{name}/lanes":                            {paths: []string{"/api/v1/repos/acme/leak/lanes"}},
	"/api/v1/repos/{ns}/{name}/rewritten-commits":                {paths: []string{"/api/v1/repos/acme/leak/rewritten-commits?sha={full}"}},
	"/api/v1/repos/{ns}/{name}/log":                              {paths: []string{"/api/v1/repos/acme/leak/log?rev={c}", "/api/v1/repos/acme/leak/log?path=code.go"}, shows: true},
	"/api/v1/repos/{ns}/{name}/mirror/github/removal":            {none: "the GitHub link"},
	"/api/v1/repos/{ns}/{name}/mirror/status":                    {none: "the GitHub link"},
	"/api/v1/repos/{ns}/{name}/references":                       {paths: []string{"/api/v1/repos/acme/leak/references?name=" + marker + "&rev={c}"}, shows: true},
	"/api/v1/repos/{ns}/{name}/reviewer-candidates":              {paths: []string{"/api/v1/repos/acme/leak/reviewer-candidates"}},
	"/api/v1/repos/{ns}/{name}/reviews":                          {paths: []string{"/api/v1/repos/acme/leak/reviews?status=all"}},
	"/api/v1/repos/{ns}/{name}/reviews/{review_id}/":             {paths: []string{"/api/v1/repos/acme/leak/reviews/R1/", "/api/v1/repos/acme/leak/reviews/R2/"}},
	"/api/v1/repos/{ns}/{name}/reviews/{review_id}/commits":      {paths: []string{"/api/v1/repos/acme/leak/reviews/R1/commits", "/api/v1/repos/acme/leak/reviews/R2/commits"}, shows: true},
	"/api/v1/repos/{ns}/{name}/reviews/{review_id}/diff": {paths: []string{"/api/v1/repos/acme/leak/reviews/R1/diff?file=code.go", "/api/v1/repos/acme/leak/reviews/R2/diff?file=never.txt",
		"/api/v1/repos/acme/leak/reviews/R1/diff?patchset=1&file=code.go&rv=" + uiserver.DiffRenderVersion()}, shows: true},
	"/api/v1/repos/{ns}/{name}/reviews/{review_id}/findings":            {none: "checks' own reports, which the app tables' rewrite covers"},
	"/api/v1/repos/{ns}/{name}/reviews/{review_id}/findings/dismissals": {none: "checks' own reports"},
	"/api/v1/repos/{ns}/{name}/reviews/{review_id}/patch":               {paths: []string{"/api/v1/repos/acme/leak/reviews/R1/patch", "/api/v1/repos/acme/leak/reviews/R2/patch"}, shows: true},
	"/api/v1/repos/{ns}/{name}/reviews/{review_id}/revert":              {paths: []string{"/api/v1/repos/acme/leak/reviews/R1/revert"}},
	"/api/v1/repos/{ns}/{name}/rewrites":                                {paths: []string{"/api/v1/repos/acme/leak/rewrites"}},
	"/api/v1/repos/{ns}/{name}/search":                                  {paths: []string{"/api/v1/repos/acme/leak/search?q=is+the+key&rev={c}"}, shows: true},
	"/api/v1/repos/{ns}/{name}/symbols":                                 {paths: []string{"/api/v1/repos/acme/leak/symbols?q=zqcan&rev={c}"}, shows: true},
	"/api/v1/repos/{ns}/{name}/tree/{rev}/*":                            {paths: []string{"/api/v1/repos/acme/leak/tree/{c}/", "/api/v1/repos/acme/leak/tree/{c}/dir-" + marker, "/api/v1/repos/acme/leak/tree/{obj}/"}, shows: true},
	"/api/v1/repos/{ns}/{name}/vouch":                                   {paths: []string{"/api/v1/repos/acme/leak/vouch"}},

	"/admin/repos/{ns}/{name}":                     {paths: []string{"/admin/repos/acme/leak"}},
	"/admin/storage/{ns}/{name}":                   {paths: []string{"/admin/storage/acme/leak"}},
	"/api/v1/admin/repos/{ns}/{name}":              {paths: []string{"/api/v1/admin/repos/acme/leak"}},
	"/api/v1/admin/repos/{ns}/{name}/github-link":  {none: "the GitHub link"},
	"/api/v1/admin/repos/{ns}/{name}/review-audit": {paths: []string{"/api/v1/admin/repos/acme/leak/review-audit"}},
	"/og/repo/{ns}/{file}":                         {none: "a picture of the repo's name and description"},
}

// crossRepoProbes are the routes outside a repo that show some of one.
// The rest of those routes are accounts, the public site and static files.
var crossRepoProbes = []string{
	"/acme", "/dashboard", "/-/dashboard/repo-rows", "/-/dashboard/review-rows", "/-/dashboard/stack-cards",
	"/-/nav/code?q=is+the+key&repo=acme/leak", "/-/nav/search?q=" + marker, "/-/nav/search?q=f-&repo=acme/leak",
	"/-/nav/repos?q=leak", "/-/nav/queue", "/-/nav/queue/count",
	"/api/v1/repos", "/admin/repos", "/admin/storage",
}

type leakSite struct {
	t       *testing.T
	core    *repocachetest.Core
	handler http.Handler
	router  chi.Routes
	git     *local.Server
	repo    gitserver.RepoID
	owner   string
	applied string // the rewrite's id
	bare    string
	// old are the commits that have the marker, oldest first.
	old     []string
	objects []string
}

type noAppTables struct{}

func (noAppTables) CommitRewrite(context.Context, refstore.Tx, gitserver.AppliedRewrite) error {
	return nil
}
func (noAppTables) MirrorRules(context.Context, gitserver.RepoID, []string) (string, map[string]string, error) {
	return "", nil, nil
}

func (noAppTables) PushMirror(context.Context, gitserver.RepoID, []gitserver.MirrorMove) error {
	return nil
}

func (noAppTables) UpdateRewritten(context.Context, gitserver.RewrittenRepo) error { return nil }

func newLeakSite(t *testing.T) *leakSite {
	t.Helper()
	ctx := context.Background()
	core := onCore(t)
	root := t.TempDir()
	if err := repotest.Create(root, "acme", "leak"); err != nil {
		t.Fatal(err)
	}
	const owner = "01HY0000000000000000000A01"
	s := &leakSite{t: t, core: core, repo: repotest.RepoID("acme", "leak"), bare: repotest.Path(root, "acme", "leak"), owner: owner}
	code := "package a\n\n// " + marker + " is the key.\nfunc " + marker + "() {}\n"
	when := time.Now().Add(-time.Hour)
	commits := gittest.WriteCommits(t, s.bare,
		gittest.Commit{Ref: "refs/heads/main", When: when, Message: "one", Files: map[string]string{"README.md": "# leak\n", "code.go": "package a\n"}},
		gittest.Commit{Ref: "refs/heads/base", Parent: gittest.Mark(1), When: when, Message: "a branch from before", Files: map[string]string{"b": "b\n"}},
		gittest.Commit{Ref: "refs/heads/main", Parent: gittest.Mark(1), When: when, Message: "add " + marker, Files: map[string]string{
			"README.md": "# leak\n\n" + marker + "\n", "code.go": code, "dir-" + marker + "/f-" + marker + ".txt": marker + "\n"}},
		gittest.Commit{Ref: "refs/heads/side", Parent: gittest.Mark(3), When: when, Message: "side " + marker, Files: map[string]string{"side.txt": marker + "\n"}},
		gittest.Commit{Ref: "refs/heads/never", Parent: gittest.Mark(1), When: when, Message: "never " + marker, Files: map[string]string{"never.txt": marker + "\n"}},
	)
	s.old = []string{commits[2], commits[3], commits[4]}
	rev := func(spec string) string {
		out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: s.bare}, "rev-parse", spec).Output()
		if err != nil {
			t.Fatalf("rev-parse %s: %v", spec, err)
		}
		return strings.TrimSpace(string(out))
	}
	s.objects = []string{rev("main^{tree}"), rev("main:dir-" + marker), rev("main:code.go")}
	for _, r := range []struct{ id, branch, status, tip string }{
		{"R1", "feat", store.StatusLanded, commits[2]},
		{"R2", "never", store.StatusAbandoned, commits[4]},
	} {
		at := when.UTC().Format(time.RFC3339)
		review := &store.Review{ReviewID: r.id, Repo: "acme/leak", BranchName: r.branch, BaseBranch: "main", PositionInStack: 1, AuthorULID: owner,
			Title: r.branch, Status: r.status, CreatedAt: at, DefaultMergeKind: store.MergeKindSquash,
			Patchsets: []store.Patchset{{Num: 1, Kind: store.PatchsetKindInitial, BaseSHA: commits[0], BaseTreeSHA: rev(commits[0] + "^{tree}"),
				TipSHA: r.tip, TipTreeSHA: rev(r.tip + "^{tree}"), CommitSHAs: []string{r.tip}, CreatedAt: at}}}
		if r.status == store.StatusLanded {
			review.LandedAt, review.LandedMergeKind, review.LandedCommitSHA, review.LandedByULID = at, store.MergeKindSquash, r.tip, owner
			review.LandedBaseSHA = commits[0]
		} else {
			review.AbandonedAt = at
		}
		if _, err := storetest.SaveReview(ctx, s.bare, review, ""); err != nil {
			t.Fatal(err)
		}
		if err := store.WritePatchsetPin(ctx, s.bare, r.id, 1, r.tip); err != nil {
			t.Fatal(err)
		}
	}
	storeOnCore(t, s.bare)

	db := dbtest.Open(t)
	us, repos, sess, devs := users.NewPostgresStore(db), registry.NewPostgresStore(db), sessions.NewStore(nil), devices.NewPostgresStore(db)
	if err := us.Add(ctx, users.User{ULID: owner, Handle: "acme", DisplayName: "Acme", CreatedAt: "2026-05-20T10:00:00Z", IsAdmin: true}); err != nil {
		t.Fatal(err)
	}
	if err := repos.Create(ctx, registry.Repo{ID: s.repo.ID, Namespace: "acme", Name: "leak", OwnerULID: owner, CreatedAt: "2026-05-20T10:00:00Z", Visibility: registry.VisibilityPrivate}); err != nil {
		t.Fatal(err)
	}
	sess.Put(ctx, "owner", sessions.Session{UserULID: owner, CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour), AuthedAt: time.Now()})
	s.git = local.New(root, local.WithRewriter(noAppTables{}))
	bus := events.New()
	srv, err := httpapi.New(&config.Config{Listen: "127.0.0.1:0", RepoRoot: root, Hosted: true}, "", us, repos, sess, devs, bus)
	if err != nil {
		t.Fatal(err)
	}
	srv.WithAdminDB(db)
	srv.WithRewrites(s.git)
	if err := uiserver.RegisterRoutes(srv.Router(), uiserver.Options{Hosted: true, Users: us, Repos: repos, RepoRoot: root, Sessions: sess, Bus: bus,
		Devices: devs, Feedback: feedback.NewPostgresStore(db), ReviewAggregate: srv.LiveReviewAggregate, Rewrites: s.git}); err != nil {
		t.Fatal(err)
	}
	s.handler, s.router = srv.Handler(), srv.Router()
	return s
}

// expand puts every id in a probe's path that its placeholder stands for.
func (s *leakSite) expand(path string) []string {
	out := []string{path}
	for name, ids := range map[string][]string{"{c}": append(append(slices.Clone(s.old), "main"), s.short()...), "{full}": s.old, "{obj}": s.objects} {
		var next []string
		for _, p := range out {
			if !strings.Contains(p, name) {
				next = append(next, p)
				continue
			}
			for _, id := range ids {
				next = append(next, strings.ReplaceAll(p, name, id))
			}
		}
		out = next
	}
	return out
}

func (s *leakSite) short() []string {
	var out []string
	for _, id := range s.old {
		out = append(out, id[:10])
	}
	return out
}

func (s *leakSite) get(path, etag string) *httptest.ResponseRecorder {
	s.t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: "owner"})
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, req)
	return w
}

// said counts word in w, its headers included.
func said(w *httptest.ResponseRecorder, word string) int {
	text := w.Body.String()
	for _, vs := range w.Header() {
		text += "\n" + strings.Join(vs, "\n")
	}
	return strings.Count(strings.ToLower(text), word)
}

// leaks reports whether the answer to path has the marker. A page repeats
// what it is asked for (a search box, a link to itself), so a path that
// names the marker is held against the same one with a word that never was
// in the repo.
func (s *leakSite) leaks(path, etag string) (*httptest.ResponseRecorder, bool) {
	s.t.Helper()
	const never = "zqnothingq"
	w := s.get(path, etag)
	n := said(w, marker)
	if n > 0 && strings.Contains(path, marker) {
		n -= said(s.get(strings.ReplaceAll(path, marker, never), ""), never)
	}
	return w, n > 0
}

// answer is what one request got before the rewrite.
type answer struct {
	path, etag string
	leaked     bool
}

// warm asks every probe, and returns what it got.
func (s *leakSite) warm() []answer {
	s.t.Helper()
	probed := map[string]bool{}
	var out []answer
	ask := func(path string) bool {
		w, leaked := s.leaks(path, "")
		a := answer{path: path, etag: w.Header().Get("ETag"), leaked: leaked}
		out = append(out, a)
		return a.leaked
	}
	if err := chi.Walk(s.router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		p, known := repoProbes[route]
		if method != http.MethodGet || (!known && !strings.Contains(route, "{ns}/{")) || probed[route] {
			return nil
		}
		probed[route] = true
		if !known {
			s.t.Errorf("GET %s has no entry in repoProbes: say how to ask it for a repo's content, or why it has none", route)
			return nil
		}
		shown := false
		for _, path := range p.paths {
			for _, path := range s.expand(path) {
				shown = ask(path) || shown
			}
		}
		if shown != p.shows {
			s.t.Errorf("GET %s showed the marker: %v; its entry says %v", route, shown, p.shows)
		}
		return nil
	}); err != nil {
		s.t.Fatal(err)
	}
	for route := range repoProbes {
		if !probed[route] {
			s.t.Errorf("repoProbes has %s, which the server does not serve", route)
		}
	}
	for _, path := range crossRepoProbes {
		ask(path)
	}
	return out
}

// rewrite takes the marker out of the repo's history.
func (s *leakSite) rewrite() map[string]string {
	s.t.Helper()
	ctx := context.Background()
	now := s.core.Truth(s.t, s.repo.ID)
	var names []string
	for name := range now {
		names = append(names, name)
	}
	slices.Sort(names)
	bundle, commits := rewritetest.Upload(s.t, s.core.Dir(s.t, s.repo.ID), names, func(stream string) string { return strings.ReplaceAll(stream, marker, "xxxxxxxxx") })
	f, err := os.Open(bundle)
	if err != nil {
		s.t.Fatal(err)
	}
	defer f.Close()
	rw, err := s.git.CheckRewrite(ctx, gitserver.CheckRewriteRequest{Repo: s.repo, Bundle: io.Reader(f),
		CommitMap: strings.NewReader(rewritetest.CommitMap(commits)), Lease: now, ActorULID: s.owner})
	if err != nil {
		s.t.Fatal(err)
	}
	if rw.ID == "" {
		s.t.Fatalf("the rewrite cannot be applied: %+v", rw.Report)
	}
	s.applied = rw.ID
	for path, shows := range s.rewritePages(commits) {
		if w, shown := s.leaks(path, ""); shown != shows || w.Code != http.StatusOK {
			s.t.Errorf("GET %s of a waiting rewrite = %d, has the marker: %v, want %v", path, w.Code, shown, shows)
		}
	}
	if _, err := s.git.ApplyRewrite(ctx, gitserver.ApplyRewriteRequest{Repo: s.repo, ID: rw.ID, ActorULID: s.owner, Reason: "a key leaked"}); err != nil {
		s.t.Fatal(err)
	}
	return commits
}

// rewritePages are the addresses of the rewrite, and whether each shows what
// it removes while it waits.
func (s *leakSite) rewritePages(commits map[string]string) map[string]bool {
	page := "/acme/leak/settings/rewrites/" + s.applied
	pair := "old=" + s.old[0] + "&new=" + commits[s.old[0]]
	return map[string]bool{
		page:                                true,
		page + "/status":                    false,
		page + "/commits?" + pair:           true,
		page + "/diff?file=code.go":         true,
		page + "/diff?file=code.go&" + pair: true,
		page + "/commits?ref=refs/heads/main&skip=0": false, // the titles are the new ones
	}
}

// TestRemovedContentIsGone is the proof of a history rewrite: once it is
// applied, no route of the server answers with what it removed, whatever
// the server had read before, whichever id is asked for, and whatever the
// browser says it holds. It runs on the server that applied the rewrite,
// and on another one, which learns of it from its next read.
func TestRemovedContentIsGone(t *testing.T) {
	for _, other := range []bool{false, true} {
		name := "the server that applied it"
		if other {
			name = "another server"
		}
		t.Run(name, func(t *testing.T) {
			gitcaches.Clear()
			s := newLeakSite(t)
			before := s.warm()
			var commits map[string]string
			if other {
				// A second server on the same database and bucket applies it.
				// It shares this process, so it must leave this one's memory
				// alone.
				applier := repocachetest.New(t, repocachetest.Options{Bucket: s.core.Bucket, Forget: func() {}})
				mine := s.core
				applier.Use(t)
				s.core = applier
				commits = s.rewrite()
				s.core = mine
				mine.Use(t)
			} else {
				commits = s.rewrite()
			}
			for _, a := range before {
				for _, etag := range slices.Compact([]string{"", a.etag}) {
					w, leaked := s.leaks(a.path, etag)
					if leaked {
						t.Errorf("GET %s (If-None-Match %q) = %d and still has the marker", a.path, etag, w.Code)
					}
					if a.leaked && w.Code == http.StatusNotModified {
						t.Errorf("GET %s tells a browser to keep its copy with the marker", a.path)
					}
				}
			}
			// Its own record says what it did, and no longer names files.
			for path, want := range map[string]string{"/acme/leak/settings/rewrites/" + s.applied: "Removed content from", "/api/v1/repos/acme/leak/rewrites": s.applied} {
				if w, leaked := s.leaks(path, ""); w.Code != http.StatusOK || leaked || !strings.Contains(w.Body.String(), want) {
					t.Errorf("GET %s = %d, has the marker: %v", path, w.Code, leaked)
				}
			}
			for path := range s.rewritePages(commits) {
				if w, leaked := s.leaks(path, ""); leaked {
					t.Errorf("GET %s = %d after the rewrite, and still has the marker", path, w.Code)
				}
			}
			s.oldIDsLeadOn(commits)
		})
	}
}

// oldIDsLeadOn checks where the id of a replaced commit leads: to the same
// page of the new commit, and in the API to an answer that names it.
func (s *leakSite) oldIDsLeadOn(commits map[string]string) {
	s.t.Helper()
	old := s.old[0]
	now := commits[old]
	for _, c := range []struct {
		path, want string
		code       int
	}{
		{"/acme/leak/commit/" + old, "/acme/leak/commit/" + now, http.StatusFound},
		{"/acme/leak/commit/" + old[:10], "/acme/leak/commit/" + now, http.StatusFound},
		{"/acme/leak/blob/" + old + "/code.go?plain=1", "/acme/leak/blob/" + now + "/code.go?plain=1", http.StatusFound},
		{"/acme/leak/tree/" + old + "~1/", "/acme/leak/tree/" + now + "~1/", http.StatusFound},
		{"/acme/leak/history?branch=" + old, "/acme/leak/history?branch=" + now, http.StatusFound},
		{"/api/v1/repos/acme/leak/tree/" + old + "/", now, http.StatusGone},
		{"/api/v1/repos/acme/leak/commit/" + old[:10] + "/diff?file=code.go", now, http.StatusGone},
		{"/api/v1/repos/acme/leak/diff-context?path=code.go&start=1&end=1&sha=" + old, now, http.StatusGone},
		{"/api/v1/repos/acme/leak/log?rev=" + old, now, http.StatusGone},
		{"/api/v1/repos/acme/leak/commit/" + old + "/review", `"R1"`, http.StatusOK},
	} {
		w := s.get(c.path, "")
		got := w.Body.String()
		if c.code == http.StatusFound {
			got = w.Header().Get("Location")
		}
		if w.Code != c.code || !strings.Contains(got, c.want) || c.code == http.StatusGone && !strings.Contains(got, "commit_rewritten") {
			s.t.Errorf("GET %s = %d %.300q; want %d with %q", c.path, w.Code, got, c.code, c.want)
		}
	}
}
