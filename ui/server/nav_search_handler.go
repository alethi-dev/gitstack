package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/codesearch"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

// navSearchShortSHA is how many characters of a commit id a commit row
// shows.
const navSearchShortSHA = 8

// navSearchStatusLabel is a review row's status word.
var navSearchStatusLabel = map[string]string{
	store.StatusOpen:      "Open",
	store.StatusLanded:    "Landed",
	store.StatusAbandoned: "Abandoned",
}

// handleNavSearch renders the global search's results for
// GET /-/nav/search?q=&kind=&scope=&repo=.
//
//   - q is the query; an empty one renders a hint, under the Recent group
//     when recent names repos or reviews the viewer opened lately
//     (nav_search_recent.go).
//   - kind narrows to one group: all (default), reviews, commits, repos,
//     files.
//   - repo is the page's repo as "ns/name", if it has one. It must be a
//     repo the viewer can read; anything else is a 404, the same answer a
//     repo page gives, so the endpoint never confirms a private repo exists.
//   - scope is "all" (everywhere the viewer can read, the default) or
//     "repo" (only the page's repo).
//   - expand is a group whose "N more" row the viewer picked (files,
//     symbols); it shows more rows.
//   - rev is the branch or revision the page browses (code browser pages);
//     file results come from it and link to it. Empty means the repo's
//     default branch. It is resolved in-process and never reaches git.
func (s *Server) handleNavSearch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	query := r.URL.Query()
	viewer, ok := s.navSearchViewer(w, r)
	if !ok {
		return
	}
	p := navSearchParams{
		Query:  normalizeNavSearchQuery(query.Get("q")),
		Kind:   parseNavSearchKind(query.Get("kind")),
		Expand: parseNavSearchExpand(query.Get("expand")),
	}
	if query.Get("repo") != "" {
		if p.Repo, p.Rev, p.SHA, ok = s.navPageRepo(w, r, viewer); !ok {
			return
		}
	}
	p.Everywhere = viewer != nil && (p.Repo == nil || query.Get("scope") != "repo")

	res := s.navSearch(ctx, viewer, p)
	shaPrefix, isSHA := navSearchSHAPrefix(p.Query)
	view := views.NavSearch{
		Query:      p.Query,
		Kind:       string(p.Kind),
		Everywhere: p.Everywhere,
		HasRepo:    p.Repo != nil,
		SHAQuery:   isSHA,
	}
	if p.Kind == navSearchKindAll && viewer != nil {
		view.GoTo = navGoTo(s.navGoToEnvFor(ctx, viewer, p.Repo), p.Query)
	}
	if p.Query == "" && viewer != nil {
		view.Recent = s.navSearchRecent(ctx, viewer, query.Get("recent"))
	}
	view.Issues, view.Actions = s.navSearchIssues(ctx, viewer, p)
	now := time.Now()
	for _, c := range res.Commits {
		short := c.SHA[:min(len(c.SHA), navSearchShortSHA)]
		row := views.NavSearchCommit{
			ShortSHA: short,
			HitLen:   min(len(shaPrefix), len(short)),
			Subject:  c.Subject,
			URL:      navRepoURL(p.Repo.Namespace, p.Repo.Name) + "/commit/" + url.PathEscape(c.SHA),
			Repo:     p.Repo.QualifiedName(),
			ReviewID: c.ReviewID,
			LandedBy: c.LandedBy,
		}
		if !c.When.IsZero() {
			row.When = agoLabel(c.When, now)
			row.WhenTitle = c.When.UTC().Format("2006-01-02 15:04 MST")
		}
		view.Commits = append(view.Commits, row)
	}
	for _, rv := range res.Reviews {
		row := views.NavSearchReview{
			ID:      rv.ReviewID,
			Title:   rv.Title,
			Status:  navSearchStatusLabel[rv.Status],
			URL:     navRepoURL(rv.Namespace, rv.RepoName) + "/reviews/" + url.PathEscape(rv.ReviewID),
			Exact:   rv.Exact,
			Landed:  rv.LandedMatch,
			Snippet: rv.Snippet,
		}
		// A scoped id ("other R12") can find another repo's review under
		// This repo, so the label follows the row, not the scope.
		if repo := rv.Namespace + "/" + rv.RepoName; p.Everywhere || repo != p.Repo.QualifiedName() {
			row.Repo = repo
		}
		view.Reviews = append(view.Reviews, row)
	}
	for _, rp := range res.Repos {
		view.Repos = append(view.Repos, views.NavSearchRepo{
			Name:        rp.Rec.QualifiedName(),
			URL:         navRepoURL(rp.Rec.Namespace, rp.Rec.Name),
			IconURL:     views.RepoIconURL(rp.Rec.Namespace, rp.Rec.Name, rp.Rec.IconVersion),
			OpenReviews: rp.OpenReviews,
			Private:     rp.Rec.Visibility == registry.VisibilityPrivate,
			Exact:       rp.Exact,
		})
	}
	for _, f := range res.Files {
		view.Files = append(view.Files, views.NavSearchFile{
			Path: f.Path,
			Line: f.Line,
			URL:  navBlobURL(f.Namespace, f.RepoName, f.Rev, f.Path, f.Line),
		})
	}
	if p.Expand != navSearchKindFiles {
		view.FilesMore = res.FilesTotal - len(res.Files)
	}
	if sy := res.Symbols; sy != nil {
		for _, sym := range sy.Symbols {
			view.Symbols = append(view.Symbols, views.NavSearchSymbol{
				Name: sym.Name,
				Kind: navSymbolGlyphs[sym.Kind],
				Path: sym.Path,
				Line: sym.Line,
				URL:  navBlobURL(p.Repo.Namespace, p.Repo.Name, p.Rev, sym.Path, sym.Line),
			})
		}
		if p.Expand != navSearchKindSymbols {
			view.SymbolsMore = sy.Total - len(sy.Symbols)
		}
	}
	if c := res.Code; c != nil && c.MatchCount > 0 {
		for _, f := range c.Files {
			for _, l := range f.Lines {
				if len(view.Code) == navSearchCodeRows {
					break
				}
				view.Code = append(view.Code, views.NavSearchCodeLine{
					Path: f.Path,
					Line: l.Line,
					URL:  navBlobURL(p.Repo.Namespace, p.Repo.Name, p.Rev, f.Path, l.Line),
					Segs: views.CodeSegs(l.Text, l.Ranges),
				})
			}
		}
		view.CodeAll = &views.NavSearchCodeAll{Matches: c.MatchCount, Files: c.FileCount, More: c.Truncated}
	}
	writeNavFragment(w, r, views.NavSearchBody(view))
}

// navSearchViewer is the caller of a bar search endpoint (the results, the
// code view and its preview): the signed-in viewer, or nil for a signed-out
// visitor searching the demo repo, the one repo whose pages offer them the
// search (views.ConsoleShellData.DemoSearch) for the homepage's live demo.
// A nil viewer's search covers only that repo. Anyone else gets a 401; on
// ok=false the response has been written.
func (s *Server) navSearchViewer(w http.ResponseWriter, r *http.Request) (*users.User, bool) {
	if viewer, _, signedIn := s.currentUser(r); signedIn {
		return viewer, true
	}
	if ns, name, _ := strings.Cut(r.URL.Query().Get("repo"), "/"); demoseed.IsDemo(ns, name) {
		return nil, true
	}
	http.Error(w, "sign in required", http.StatusUnauthorized)
	return nil, false
}

// navPageRepo resolves the ?repo= and ?rev= of a bar search request: the
// page's repo, and the rev the search runs at with its
// commit id (see navSearchRev). The repo must be one the viewer can read;
// anything else is a 404, the same answer a repo page gives, so no search
// endpoint confirms a private repo exists. On ok=false the response has
// been written.
func (s *Server) navPageRepo(w http.ResponseWriter, r *http.Request, viewer *users.User) (rec *registry.Repo, rev, sha string, ok bool) {
	query := r.URL.Query()
	ns, name, _ := strings.Cut(query.Get("repo"), "/")
	if err := gsrepo.Validate(ns, name); err != nil {
		http.Error(w, "invalid repo", http.StatusBadRequest)
		return nil, "", "", false
	}
	rec, found := s.opts.Repos.Get(r.Context(), ns, name)
	if !found || !authz.CanRead(viewer, rec) {
		http.NotFound(w, r)
		return nil, "", "", false
	}
	rev = query.Get("rev")
	if rev != "" && !gitserver.ValidRev(rev) {
		http.Error(w, "invalid rev", http.StatusBadRequest)
		return nil, "", "", false
	}
	rev, sha = s.navSearchRev(r.Context(), rec, rev)
	return rec, rev, sha, true
}

// navSearchRev resolves the rev a search runs at: the page's rev, or rec's
// default branch when the page names none. sha is "" when rev names no
// commit (an empty repo, a branch deleted since the page loaded).
func (s *Server) navSearchRev(ctx context.Context, rec *registry.Repo, rev string) (name, sha string) {
	if rev == "" {
		rev = rec.BaseBranch()
	}
	if err := gsrepo.Validate(rec.Namespace, rec.Name); err != nil {
		return rev, ""
	}
	sha, err := resolveCommitID(ctx, s.gitReads(), rec.RepoID(), rev)
	if err != nil {
		if !errors.Is(err, ErrUnknownRev) {
			log.WarnContext(ctx, "nav search resolve rev", "repo", rec.QualifiedName(), "err", err)
		}
		return rev, ""
	}
	return rev, sha
}

// navSymbolGlyphs maps a codesearch symbol kind onto its row glyph.
var navSymbolGlyphs = map[string]string{
	codesearch.SymbolFunc:  views.NavSymbolFunc,
	codesearch.SymbolType:  views.NavSymbolType,
	codesearch.SymbolConst: views.NavSymbolConst,
	codesearch.SymbolVar:   views.NavSymbolVar,
}

// navBlobURL is the code browser's page for p at rev, at line when it is
// positive.
func navBlobURL(ns, name, rev, p string, line int) string {
	u := navRepoURL(ns, name) + "/blob/" + url.PathEscape(rev) + "/" + escapePath(p)
	if line > 0 {
		u += "#L" + strconv.Itoa(line)
	}
	return u
}

// navRepoURL is a repo's home page path.
func navRepoURL(ns, name string) string {
	return "/" + url.PathEscape(ns) + "/" + url.PathEscape(name)
}
