package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/codesearch"
	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/nextpath"
	"github.com/alethi-dev/gitstack/ui/views"
)

// urlPathParam reads a chi URL param and percent-unescapes it. chi captures
// params from the raw, still-escaped request path, so a route segment that
// carries a user-controlled name with URL-special characters — a branch or
// rev like "gh-pr/7" — arrives as "gh-pr%2F7". Without unescaping here, the
// ref lookup fails and the page 404s for every slash-containing branch.
// Falls back to the raw value when the param is not valid percent-encoding.
func urlPathParam(r *http.Request, key string) string {
	raw := chi.URLParam(r, key)
	if decoded, err := url.PathUnescape(raw); err == nil {
		return decoded
	}
	return raw
}

// escapePath percent-escapes each segment of a slash-separated path,
// preserving the "/" separators, so redirect targets and raw URLs built
// from file paths stay valid for names with URL-special characters.
func escapePath(p string) string {
	if p == "" {
		return ""
	}
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// pageCodeBrowsePath decodes the wildcard path and rejects traversal. On
// failure it writes an HTML-friendly error and returns ok=false.
func pageCodeBrowsePath(w http.ResponseWriter, r *http.Request) (string, bool) {
	path, err := url.PathUnescape(chi.URLParam(r, "*"))
	if err != nil {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return "", false
	}
	if slices.Contains(strings.Split(path, "/"), "..") || strings.HasPrefix(path, "/") {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return "", false
	}
	return path, true
}

// resolveReadableRepo authenticates the request, looks up ns/name, and
// enforces read permission via gateRepoRead. Anonymous callers may
// proceed when the repo is public; private repos send anonymous to
// /login and authed-but-unauthorized to 404.
func (s *Server) resolveReadableRepo(w http.ResponseWriter, r *http.Request, ns, name string) (csrf string, ok bool) {
	rec, _ := s.opts.Repos.Get(r.Context(), ns, name)
	_, csrf, ok = s.gateRepoRead(w, r, rec)
	return csrf, ok
}

func (s *Server) handleTreePage(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	rev := urlPathParam(r, "rev")
	path, ok := pageCodeBrowsePath(w, r)
	if !ok {
		return
	}
	if redirectBranchSwitch(w, r, ns, name, "tree", rev, path) {
		return
	}
	csrf, ok := s.resolveReadableRepo(w, r, ns, name)
	if !ok {
		return
	}
	ctx := r.Context()
	ct, err := openCodeTree(ctx, s.opts.Git, s.repoID(ctx, ns, name), rev)
	if err != nil {
		if errors.Is(err, ErrUnknownRev) {
			s.renderUnknownRev(w, r, s.repoID(ctx, ns, name), rev)
		} else {
			s.serverError(w, r, "tree load failed", err)
		}
		return
	}
	tree, err := ct.list(ctx, path, true)
	if err != nil {
		switch {
		case errors.Is(err, ErrUnknownRev), errors.Is(err, ErrPathNotFound):
			s.renderNotFound(w, r)
		case errors.Is(err, ErrNotATree):
			http.Redirect(w, r, "/"+ns+"/"+name+"/blob/"+url.PathEscape(rev)+"/"+escapePath(path), http.StatusFound)
		default:
			s.serverError(w, r, "tree load failed", err)
		}
		return
	}

	rows := treeRows(tree.Entries)
	sidebar, err := codeSidebarRows(ctx, ct, tree.Path, sidebarExpandedPaths(r))
	if err != nil {
		s.serverError(w, r, "tree load failed", err)
		return
	}
	data := views.TreePageData{
		CodeBrowseShellData: views.CodeBrowseShellData{
			Namespace:     ns,
			DemoSearch:    demoseed.IsDemo(ns, name),
			Name:          name,
			Rev:           rev,
			Path:          tree.Path,
			ResolvedSHA:   tree.ResolvedSHA,
			CSRF:          csrf,
			Breadcrumbs:   views.BuildCodePathBreadcrumbs(ns, name, rev, tree.Path),
			Sidebar:       sidebar,
			OnBranch:      ct.onBranch,
			Kind:          "tree",
			LastChangeURL: views.CodeLastChangeURL(ns, name, rev, tree.ResolvedSHA, tree.Path),
			PaneOnly:      scopedCodeBrowseNav(r),
		},
		Entries: rows,
	}
	if tree.Path == "" {
		data.Readme = loadReadme(ctx, ct, ns, name, tree.Entries)
	}
	writeCodeBrowseHeaders(w)
	_ = views.TreePage(data).Render(withCodePanels(r), w)
}

func (s *Server) handleBlobPage(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	rev := urlPathParam(r, "rev")
	path, ok := pageCodeBrowsePath(w, r)
	if !ok {
		return
	}
	if redirectBranchSwitch(w, r, ns, name, "blob", rev, path) {
		return
	}
	csrf, ok := s.resolveReadableRepo(w, r, ns, name)
	if !ok {
		return
	}
	ctx := r.Context()
	ct, err := openCodeTree(ctx, s.opts.Git, s.repoID(ctx, ns, name), rev)
	if err != nil {
		if errors.Is(err, ErrUnknownRev) {
			s.renderUnknownRev(w, r, s.repoID(ctx, ns, name), rev)
		} else {
			s.serverError(w, r, "blob load failed", err)
		}
		return
	}
	// A raster image renders from its raw URL, so the page needs its size,
	// not its (possibly multi-MB) bytes.
	var blob *BlobResponse
	if isRasterImagePath(path) {
		blob, err = ct.blobInfo(ctx, path)
	} else {
		blob, err = ct.loadBlob(ctx, path, sharedHighlightCache)
	}
	if err != nil {
		switch {
		case errors.Is(err, ErrUnknownRev):
			s.renderNotFound(w, r)
		case errors.Is(err, ErrPathNotFound):
			s.renderMissingBlobPage(w, r, ns, name, rev, path, ct, csrf)
		case errors.Is(err, ErrNotABlob):
			http.Redirect(w, r, "/"+ns+"/"+name+"/tree/"+url.PathEscape(rev)+"/"+escapePath(path), http.StatusFound)
		case errors.Is(err, ErrBlobTooLarge):
			http.Error(w, "file too large to display", http.StatusRequestEntityTooLarge)
		default:
			s.serverError(w, r, "blob load failed", err)
		}
		return
	}
	sidebar, err := codeSidebarRows(ctx, ct, blob.Path, sidebarExpandedPaths(r))
	if err != nil {
		s.serverError(w, r, "tree load failed", err)
		return
	}
	markdownHTML := ""
	if isMarkdownPath(blob.Path) && len(blob.body) > 0 {
		if rendered, err := renderRepositoryMarkdownHTML(ctx, ct, ns, name, blob.Path, blob.BlobSHA, string(blob.body)); err == nil {
			markdownHTML = rendered
		}
	}
	// A license file at the root previews as its license's summary and
	// text, markdown or not.
	var license *views.LicenseDoc
	if isRootLicensePath(blob.Path) && len(blob.body) > 0 {
		doc := licenseDoc(blob.Path, identifyLicense(blob.BlobSHA, blob.body).ID, blob.body, markdownHTML)
		license = &doc
	}
	isSVG := isInlineSVGPath(blob.Path)
	rawURL := "/api/v1/repos/" + ns + "/" + name + "/blob/" + url.PathEscape(rev) + "/" + escapePath(blob.Path) + "?raw=1"
	if isSVG {
		// SVGs render in an <img> only when the raw endpoint serves them as
		// image/svg+xml, which is gated behind inline_image=1 (plus the
		// server-side safety check in rawContentType). Without the flag the
		// endpoint serves the file as text/plain and the <img> would break.
		rawURL += "&inline_image=1"
	}
	// chroma lexes SVG as XML; show the friendlier "SVG" label instead.
	lang := blob.Lang
	if isSVG {
		lang = "SVG"
	}
	// chroma names no language for a license's plain text.
	if license != nil && lang == "" {
		lang = "text"
	}
	preview := (markdownHTML != "" || license != nil) && r.URL.Query().Get("view") != "source"
	svgRendered := isSVG && r.URL.Query().Get("view") != "source"
	// The scope bar only rides over highlighted source, never over a
	// rendered markdown or SVG view.
	scopes := ""
	if blob.ContentHTML != "" && !preview && !svgRendered {
		scopes = sharedHighlightCache.blobScopeRanges(blob.BlobSHA, blob.Path, blob.body)
	}
	showOutline := blob.ContentHTML != "" && !preview && !isSVG && hasCodeOutline(blob.Path, blob.Lang)
	var outlineEntries []views.OutlineEntry
	if showOutline {
		outlineEntries = blobOutline(blob.body)
	}
	data := views.BlobPageData{
		CodeBrowseShellData: views.CodeBrowseShellData{
			Namespace:     ns,
			DemoSearch:    demoseed.IsDemo(ns, name),
			Name:          name,
			Rev:           rev,
			Path:          blob.Path,
			ResolvedSHA:   blob.ResolvedSHA,
			CSRF:          csrf,
			Breadcrumbs:   views.BuildCodePathBreadcrumbs(ns, name, rev, blob.Path),
			Sidebar:       sidebar,
			OnBranch:      ct.onBranch,
			Kind:          "blob",
			LastChangeURL: views.CodeLastChangeURL(ns, name, rev, blob.ResolvedSHA, blob.Path),
			PaneOnly:      scopedCodeBrowseNav(r),
		},
		Size:      blob.Size,
		Lang:      lang,
		LineCount: blob.LineCount,
		Binary:    blob.Binary,
		TooLarge:  blob.TooLarge,
		Image:     isImagePath(blob.Path),
		SVG:       isSVG,
		// SVGs render as an image by default; ?view=source shows the markup,
		// mirroring the markdown source/preview toggle.
		SVGRendered:  svgRendered,
		ContentHTML:  blob.ContentHTML,
		MarkdownHTML: markdownHTML,
		License:      license,
		Preview:      preview,
		RawURL:       rawURL,
		Scopes:       scopes,
		ShowOutline:  showOutline,
		Outline:      outlineEntries,
	}
	writeCodeBrowseHeaders(w)
	_ = views.BlobPage(data).Render(withCodePanels(r), w)
}

// scopedCodeBrowseNav reports whether r is a scoped code-browse navigation
// (a boosted click inside the sidebar or the pane, see tree.templ), which
// swaps in only the pane and the regions it refreshes out of band, so the
// response can be just those. A history restore (a back/forward cache
// miss) re-renders the whole page, so it always gets the full page.
func scopedCodeBrowseNav(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "true" &&
		r.Header.Get("HX-Target") == "cb-pane" &&
		r.Header.Get("HX-History-Restore-Request") != "true"
}

// writeCodeBrowseHeaders sets a code-browse page's response headers. The
// same URL serves the full page and the scoped-navigation fragment, so
// caches (and the back button) must not hand one out for the other.
func writeCodeBrowseHeaders(w http.ResponseWriter) {
	w.Header().Add("Vary", "HX-Request, HX-Target, HX-History-Restore-Request")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
}

// handleLastChange serves GET /{ns}/{name}/-/last-change: the code
// browser's last-change bar (views.CodeBrowseLastChangeBar), which the
// page loads after it renders rather than walking the path's history on
// every view. rev is the page's resolved commit and branch the rev it was
// browsed at (for the History link); path is "" at the repo root.
func (s *Server) handleLastChange(w http.ResponseWriter, r *http.Request) {
	_, sha, ok := s.codeSearchTarget(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	path := strings.Trim(q.Get("path"), "/")
	if len(path) > codeSearchMaxPath || slices.Contains(strings.Split(path, "/"), "..") {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}
	branch := q.Get("branch")
	if !gitserver.ValidRev(branch) {
		branch = sha
	}
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	lc := s.codeLastChange(r.Context(), ns, name, branch, sha, path)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.CodeBrowseLastChangeBar(lc).Render(r.Context(), w)
}

// hasCodeOutline reports whether a file gets the outline rail: source in a
// recognized language. Prose (markdown, plain text) is left out, since the
// declaration pattern reads sentences that begin "type ..." or "let ..."
// as declarations.
func hasCodeOutline(path, lang string) bool {
	if lang == "" || isMarkdownPath(path) {
		return false
	}
	switch strings.ToLower(lang) {
	case "plaintext", "plain text", "text", "markdown":
		return false
	}
	return true
}

// blobOutline lists the file's declarations for the outline rail.
func blobOutline(body []byte) []views.OutlineEntry {
	decls := codesearch.Outline(body)
	out := make([]views.OutlineEntry, 0, len(decls))
	for _, d := range decls {
		out = append(out, views.OutlineEntry{Name: d.Name, Kind: d.Kind, Line: d.Line})
	}
	return out
}

func isMarkdownPath(path string) bool {
	lower := strings.ToLower(path)
	return strings.HasSuffix(lower, ".md") || strings.HasSuffix(lower, ".markdown")
}

func isRasterImagePath(path string) bool {
	lower := strings.ToLower(path)
	return strings.HasSuffix(lower, ".png") ||
		strings.HasSuffix(lower, ".jpg") ||
		strings.HasSuffix(lower, ".jpeg") ||
		strings.HasSuffix(lower, ".gif") ||
		strings.HasSuffix(lower, ".webp")
}

// isImagePath reports whether the blob should render in the image preview frame:
// raster formats plus SVG. SVG additionally needs inline_image=1 on its raw URL
// (see handleBlobPage) so the server serves it as a sanitized image/svg+xml.
func isImagePath(path string) bool {
	return isRasterImagePath(path) || isInlineSVGPath(path)
}

func isInlineSVGPath(path string) bool {
	return strings.HasSuffix(strings.ToLower(path), ".svg")
}

// redirectBranchSwitch sends a tree or blob page asked for ?branch=<other>
// to that branch's URL. It never redirects to a target a browser would read
// as another host (an empty namespace starts it "//"): the page answers as
// it would without ?branch.
func redirectBranchSwitch(w http.ResponseWriter, r *http.Request, ns, name, kind, rev, path string) bool {
	next := strings.TrimSpace(r.URL.Query().Get("branch"))
	if next == "" || next == rev {
		return false
	}
	base := "/" + ns + "/" + name + "/" + kind + "/" + url.PathEscape(next) + "/"
	target := base + escapePath(strings.Trim(path, "/"))
	if nextpath.OffHost(target) {
		return false
	}
	http.Redirect(w, r, target, http.StatusFound)
	return true
}

func codeBrowseBranchOptions(ctx context.Context, git gitserver.Reads, repo gitserver.RepoID, current string) ([]views.CodeBrowseBranchOption, error) {
	refs, err := git.Refs(ctx, repo)
	if err != nil {
		return nil, err
	}
	out := make([]views.CodeBrowseBranchOption, 0, len(refs.Branches))
	for _, branch := range refs.Branches {
		out = append(out, views.CodeBrowseBranchOption{
			Name:      branch.Name,
			IsCurrent: branch.Name == current,
		})
	}
	return out, nil
}

// handleCodeBrowseBranchMenu serves GET /{ns}/{name}/-/branch-menu: the
// code browser's branch switcher list (views.CodeBrowseBranchMenu), which
// loads when the menu first opens. kind, rev and path are the page's, so
// each branch links to the same path there.
func (s *Server) handleCodeBrowseBranchMenu(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := chi.URLParam(r, "name")
	if _, ok := s.resolveReadableRepo(w, r, ns, name); !ok {
		return
	}
	q := r.URL.Query()
	kind := q.Get("kind")
	path := strings.Trim(q.Get("path"), "/")
	if (kind != "tree" && kind != "blob") || slices.Contains(strings.Split(path, "/"), "..") {
		http.Error(w, "invalid menu", http.StatusBadRequest)
		return
	}
	rev := q.Get("rev")
	branches, err := codeBrowseBranchOptions(r.Context(), s.opts.Git, s.repoID(r.Context(), ns, name), rev)
	if err != nil {
		s.serverError(w, r, "branch list failed", err)
		return
	}
	data := views.CodeBrowseShellData{Namespace: ns, Name: name, Rev: rev, Path: path, Kind: kind}
	writeNavFragment(w, r, views.CodeBrowseBranchMenu(data, branches))
}

func (s *Server) renderMissingBlobPage(
	w http.ResponseWriter,
	r *http.Request,
	ns, name, rev, path string,
	ct *codeTree,
	csrf string,
) {
	path = strings.Trim(path, "/")
	sidebar, err := codeSidebarRows(r.Context(), ct, path, sidebarExpandedPaths(r))
	if err != nil {
		s.serverError(w, r, "tree load failed", err)
		return
	}
	data := views.BlobPageData{
		CodeBrowseShellData: views.CodeBrowseShellData{
			Namespace:   ns,
			DemoSearch:  demoseed.IsDemo(ns, name),
			Name:        name,
			Rev:         rev,
			Path:        path,
			ResolvedSHA: ct.resolvedSHA,
			CSRF:        csrf,
			Breadcrumbs: views.BuildCodePathBreadcrumbs(ns, name, rev, path),
			Sidebar:     sidebar,
			OnBranch:    ct.onBranch,
			Kind:        "blob",
			PaneOnly:    scopedCodeBrowseNav(r),
		},
		Missing: true,
	}
	writeCodeBrowseHeaders(w)
	_ = views.BlobPage(data).Render(withCodePanels(r), w)
}

func treeRows(entries []TreeEntry) []views.TreeRow {
	rows := make([]views.TreeRow, 0, len(entries))
	for _, e := range entries {
		rows = append(rows, views.TreeRow{
			Name:  e.Name,
			Path:  e.Name,
			IsDir: e.Kind == TreeEntryKindTree,
			Size:  e.Size,
			Mode:  e.Mode,
		})
	}
	return rows
}

// sidebarExpandedMax bounds how many expanded directories one request may
// ask the sidebar to render; paths past the cap are ignored.
const sidebarExpandedMax = 100

// sidebarExpandedPaths parses X-Cb-Expanded, the header shell.js adds to
// scoped code-browse navigations: comma-separated, URL-escaped paths of
// directories the user has open in the sidebar. The server renders those
// expanded in addition to the active path's ancestor chain, so browsing
// elsewhere doesn't fold every other folder shut. Absent on real page loads
// — like the collapse Set in shell.js, expansion state is a browsing
// convenience that resets with the tab.
func sidebarExpandedPaths(r *http.Request) map[string]bool {
	raw := r.Header.Get("X-Cb-Expanded")
	if raw == "" {
		return nil
	}
	expanded := make(map[string]bool)
	for _, part := range strings.Split(raw, ",") {
		path, err := url.QueryUnescape(strings.TrimSpace(part))
		if err != nil {
			continue
		}
		path = strings.Trim(path, "/")
		if path == "" || strings.Contains(path, "..") {
			continue
		}
		expanded[path] = true
		if len(expanded) == sidebarExpandedMax {
			break
		}
	}
	return expanded
}

// codeSidebarRows lists the sidebar's rows: the root, with the active
// path's ancestors and the client's expanded folders opened in place. It
// reads every listing it can need in one batch, without file sizes, which
// the sidebar doesn't show.
func codeSidebarRows(ctx context.Context, ct *codeTree, activePath string, expanded map[string]bool) ([]views.TreeRow, error) {
	activePath = strings.Trim(activePath, "/")
	listings, err := ct.lists(ctx, sidebarListPaths(activePath, expanded))
	if err != nil {
		return nil, err
	}
	rows, _ := codeSidebarChildRows(listings, activePath, "", 0, expanded)
	return rows, nil
}

// sidebarListPaths is every directory codeSidebarRows may open: the root,
// the active path's ancestors (and the path itself), and each expanded
// folder whose ancestors are all open too, so it renders.
func sidebarListPaths(activePath string, expanded map[string]bool) []string {
	open := func(dir string) bool { return expanded[dir] || sidebarPathContains(activePath, dir) }
	paths := []string{""}
	if activePath != "" {
		segs := strings.Split(activePath, "/")
		for i := range segs {
			paths = append(paths, strings.Join(segs[:i+1], "/"))
		}
	}
	for dir := range expanded {
		if sidebarPathContains(activePath, dir) {
			continue // listed above
		}
		segs := strings.Split(dir, "/")
		visible := true
		for i := 1; i < len(segs) && visible; i++ {
			visible = open(strings.Join(segs[:i], "/"))
		}
		if visible {
			paths = append(paths, dir)
		}
	}
	return paths
}

// codeSidebarChildRows lists dirPath's entries as sidebar rows at depth,
// recursing into subdirectories that are on the active path's ancestor
// chain or in the client's expanded set. ok is false when dirPath has no
// listing: an expanded path can be stale (gone on this rev after a branch
// switch, or not a directory at all), and a stale path should render as a
// plain collapsed row rather than fail the whole page.
func codeSidebarChildRows(listings map[string][]TreeEntry, activePath, dirPath string, depth int, expanded map[string]bool) ([]views.TreeRow, bool) {
	entries, ok := listings[dirPath]
	if !ok {
		return nil, false
	}
	rows := make([]views.TreeRow, 0, len(entries))
	for _, entry := range entries {
		childPath := strings.Trim(dirPath+"/"+entry.Name, "/")
		row := views.TreeRow{
			Name:  entry.Name,
			Path:  childPath,
			IsDir: entry.Kind == TreeEntryKindTree,
			Mode:  entry.Mode,
			Depth: depth,
		}
		if row.IsDir && (sidebarPathContains(activePath, childPath) || expanded[childPath]) {
			children, ok := codeSidebarChildRows(listings, activePath, childPath, depth+1, expanded)
			row.Expanded = ok
			rows = append(rows, row)
			rows = append(rows, children...)
			continue
		}
		rows = append(rows, row)
	}
	return rows, true
}

func sidebarPathContains(activePath, dirPath string) bool {
	activePath = strings.Trim(activePath, "/")
	dirPath = strings.Trim(dirPath, "/")
	return activePath == dirPath || strings.HasPrefix(activePath, dirPath+"/")
}

// withCodePanels carries the reader's remembered panel sizes (the
// views.CodeRailCookie and views.CodeTreeCookie cookies) to the page's
// <html>, so it paints at those sizes.
func withCodePanels(r *http.Request) context.Context {
	panel := func(name string) *views.CodePanel {
		c, err := r.Cookie(name)
		if err != nil {
			return nil
		}
		p, ok := views.ParseCodePanel(c.Value)
		if !ok {
			return nil
		}
		return &p
	}
	return views.WithCodePanels(r.Context(), panel(views.CodeRailCookie), panel(views.CodeTreeCookie))
}
