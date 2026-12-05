package views

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/a-h/templ"

	"github.com/alethi-dev/gitstack/ui/components"
)

// escapePath percent-escapes each segment of a slash-separated path,
// preserving the "/" separators, so file names with URL-special
// characters (spaces, #, ?, %) produce valid links that round-trip
// through the handlers' url.PathUnescape.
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

// TreePageData is the view-model for TreePage. It deliberately holds no
// ui/server wire types — the page handler maps the loader's response into
// these presentation fields so ui/views stays free of a ui/server import
// (enforced by the architecture test).
type TreePageData struct {
	CodeBrowseShellData
	Entries []TreeRow
	// Readme is populated only for the repository root, where the
	// directory listing is short and the README orients first-time
	// visitors (same loader as the repo home page).
	Readme RepoHomeReadme
}

// CodeBrowseShellData is the shared page chrome for tree and blob views.
// Both routes render the same dark console code-browser shell so browsing from
// a directory into a file does not switch visual modes.
type CodeBrowseShellData struct {
	Namespace   string
	Name        string
	Rev         string
	Path        string
	ResolvedSHA string
	CSRF        string
	Breadcrumbs []components.BreadcrumbSegment
	Sidebar     []TreeRow
	// OnBranch is true when Rev names a branch rather than a commit.
	OnBranch bool
	Kind     string
	// Missing marks a blob path that is not on this revision: the header
	// then offers no permalink, since there is nothing at the path to pin.
	Missing bool
	// PaneOnly renders just the fragment a scoped navigation swaps in
	// (see cbPaneFragment) instead of the whole page.
	PaneOnly bool
	// DemoSearch offers the top bar's search to a signed-out visitor: set
	// on the demo repo, whose pages the homepage's live demo walks through
	// (ConsoleShellData.DemoSearch).
	DemoSearch bool
	// LastChangeURL loads the last-change bar (CodeBrowseLastChangeBar)
	// for Path on this revision; "" shows none.
	LastChangeURL string
}

// CodeBrowseLastChange is the code browser's last-change bar.
type CodeBrowseLastChange struct {
	Author     HistoryPerson // the review's author for a landed review, else the git author
	Subject    string
	SHA        string
	ShortSHA   string
	CommitURL  string
	ReviewID   string // the review it landed via ("" for none)
	ReviewURL  string
	When       string // relative, "3h ago"
	WhenTitle  string // full UTC timestamp; history.js shows it in the viewer's zone
	At         string // RFC3339
	HistoryURL string // History's Commits tab filtered to this path
}

// CodeBrowseBranchOption is one branch in the code-browser switcher.
type CodeBrowseBranchOption struct {
	Name      string
	IsCurrent bool
}

// TreeRow is one rendered directory entry.
type TreeRow struct {
	Name  string
	Path  string
	IsDir bool
	Size  int64
	Mode  string
	Depth int
	// Expanded marks a sidebar directory whose children are rendered
	// immediately below it (active-path ancestors plus any dirs the client
	// re-requested via X-Cb-Expanded); only these rows get a disclosure
	// toggle, since only they have something client-side collapse can hide.
	Expanded bool
}

// BlobPageData is the view-model for BlobPage.
type BlobPageData struct {
	CodeBrowseShellData
	Size      int64
	Lang      string
	LineCount int
	Binary    bool
	TooLarge  bool
	Missing   bool
	Image     bool
	// SVG marks an .svg blob, which can be shown either rendered (as an image)
	// or as source. SVGRendered is true for the default rendered view and false
	// for the ?view=source markup view — driving the rendered/source tabs.
	SVG         bool
	SVGRendered bool
	// ContentHTML is the chroma-rendered markup, emitted via templ.Raw.
	ContentHTML  string
	MarkdownHTML string
	// License is set for a license file at the repo root, which previews
	// as its license's summary and text (LicenseDocument) instead.
	License *LicenseDoc
	Preview bool
	// RawURL points at the ?raw=1 endpoint for this blob.
	RawURL string
	// Scopes is the source view's enclosing-scope ranges for the pinned
	// scope bar, "start-end,start-end" (see blobScopeRanges in ui/server);
	// "" shows no bar.
	Scopes string
	// ShowOutline puts the outline rail beside the source view; Outline is
	// what it lists (possibly nothing).
	ShowOutline bool
	Outline     []OutlineEntry
}

// OutlineEntry is one declaration in the outline rail. Kind is "func",
// "type", "const", or "var" (codesearch.Symbol kinds).
type OutlineEntry struct {
	Name string
	Kind string
	Line int
}

// treeChildHref builds the /tree/ link for a subdirectory entry.
func treeChildHref(d TreePageData, childName string) string {
	return treePathHref(d.Namespace, d.Name, d.Rev, joinPath(d.Path, childName))
}

// blobHref builds the /blob/ link for a file entry.
func blobHref(d TreePageData, childName string) string {
	return blobPathHref(d.Namespace, d.Name, d.Rev, joinPath(d.Path, childName))
}

func codeBrowseCurrentHref(d CodeBrowseShellData) string {
	if d.Kind == "blob" {
		return blobPathHref(d.Namespace, d.Name, d.Rev, d.Path)
	}
	return treePathHref(d.Namespace, d.Name, d.Rev, d.Path)
}

func blobSourceHref(d BlobPageData) string {
	return blobPathHref(d.Namespace, d.Name, d.Rev, d.Path) + "?view=source"
}

func blobPreviewHref(d BlobPageData) string {
	return blobPathHref(d.Namespace, d.Name, d.Rev, d.Path)
}

func blobSourceTabClass(d BlobPageData) string {
	if d.Preview {
		return "c__blob-tab"
	}
	return "c__blob-tab c__blob-tab--active"
}

func blobPreviewTabClass(d BlobPageData) string {
	if d.Preview {
		return "c__blob-tab c__blob-tab--active"
	}
	return "c__blob-tab"
}

// svgRenderedTabClass / svgSourceTabClass drive the SVG rendered/source toggle,
// mirroring the markdown source/preview tabs. The default (no ?view=source) is
// the rendered image; ?view=source shows the highlighted markup.
func svgRenderedTabClass(d BlobPageData) string {
	if d.SVGRendered {
		return "c__blob-tab c__blob-tab--active"
	}
	return "c__blob-tab"
}

func svgSourceTabClass(d BlobPageData) string {
	if d.SVGRendered {
		return "c__blob-tab"
	}
	return "c__blob-tab c__blob-tab--active"
}

func treeParentHref(d CodeBrowseShellData) string {
	path := strings.Trim(d.Path, "/")
	if path == "" {
		return ""
	}
	parts := strings.Split(path, "/")
	return treePathHref(d.Namespace, d.Name, d.Rev, strings.Join(parts[:len(parts)-1], "/"))
}

func treePathHref(ns, name, rev, path string) string {
	base := "/" + ns + "/" + name + "/tree/" + url.PathEscape(rev) + "/"
	path = strings.Trim(path, "/")
	if path == "" {
		return base
	}
	return base + escapePath(path)
}

func blobPathHref(ns, name, rev, path string) string {
	return "/" + ns + "/" + name + "/blob/" + url.PathEscape(rev) + "/" + escapePath(strings.Trim(path, "/"))
}

func joinPath(dir, child string) string {
	dir = strings.Trim(dir, "/")
	if dir == "" {
		return child
	}
	return dir + "/" + child
}

func sidebarEntryHref(d CodeBrowseShellData, e TreeRow) string {
	path := e.Path
	if path == "" {
		path = e.Name
	}
	if e.IsDir {
		return treePathHref(d.Namespace, d.Name, d.Rev, path)
	}
	return blobPathHref(d.Namespace, d.Name, d.Rev, path)
}

// sidebarNode is one sidebar row plus, for an expanded directory, the rows
// rendered under it. The server hands the view a flat pre-order row list
// (codeSidebarRows); nesting it lets each expanded folder wrap its children
// in one group, which is what scopes that folder's sticky header to its own
// rows and draws the indentation guide beside them.
type sidebarNode struct {
	Row      TreeRow
	Children []sidebarNode
}

// sidebarTree nests the flat, pre-order sidebar rows: every row that
// follows an expanded directory with a greater depth belongs under it.
func sidebarTree(rows []TreeRow) []sidebarNode {
	nodes, _ := sidebarNodesAt(rows, 0, 0)
	return nodes
}

func sidebarNodesAt(rows []TreeRow, i, depth int) ([]sidebarNode, int) {
	var out []sidebarNode
	for i < len(rows) && rows[i].Depth >= depth {
		n := sidebarNode{Row: rows[i]}
		i++
		if n.Row.IsDir && n.Row.Expanded {
			n.Children, i = sidebarNodesAt(rows, i, depth+1)
		}
		out = append(out, n)
	}
	return out, i
}

// sidebarEntryPath returns e's path relative to the repo root, trimmed of
// leading/trailing slashes. Top-level rows carry their name in Path already;
// this also covers the (defensive) empty case by falling back to Name.
func sidebarEntryPath(e TreeRow) string {
	p := strings.Trim(e.Path, "/")
	if p == "" {
		return e.Name
	}
	return p
}

// sidebarIsCurrent reports whether e is the page's own file or directory.
// Only that row is highlighted: its ancestors are already marked by being
// expanded (and pinned as sticky headers while their rows scroll by).
func sidebarIsCurrent(d CodeBrowseShellData, e TreeRow) bool {
	return strings.Trim(d.Path, "/") == sidebarEntryPath(e)
}

// isTestFileName reports whether name looks like a test or spec file
// (foo_test.go, foo.test.ts, foo.spec.tsx), which the tree dims so the
// files a reader usually wants stand out.
func isTestFileName(name string) bool {
	return strings.Contains(name, "_test.") || strings.Contains(name, ".test.") || strings.Contains(name, ".spec.")
}

// sidebarRowClass styles one tree row: file, collapsed folder, or the
// visible part of an expanded folder's header.
func sidebarRowClass(d CodeBrowseShellData, e TreeRow) string {
	cls := "flex h-[26px] min-w-0 items-center gap-[7px] rounded-md pl-2 pr-2.5 whitespace-nowrap no-underline hover:no-underline focus-visible:outline focus-visible:outline-1 focus-visible:-outline-offset-1 focus-visible:outline-console-blue"
	switch {
	case sidebarIsCurrent(d, e):
		return cls + " bg-console-blue/15 font-medium text-console-ink-95 ring-1 ring-inset ring-console-blue/35"
	case e.IsDir:
		return cls + " font-medium text-console-ink-95 hover:bg-console-bg-2"
	case isTestFileName(e.Name):
		return cls + " text-console-ink-50 hover:bg-console-bg-2 hover:text-console-ink-80"
	default:
		return cls + " text-console-ink-80 hover:bg-console-bg-2 hover:text-console-ink-95"
	}
}

// sidebarFileIconClass colors a file row's glyph: tests recede with their
// name.
func sidebarFileIconClass(e TreeRow) string {
	if isTestFileName(e.Name) {
		return "h-[13px] w-[13px] shrink-0 text-console-ink-38"
	}
	return "h-[13px] w-[13px] shrink-0 text-console-blue/75"
}

// sidebarStickyTop pins an expanded folder's header below its ancestors'
// headers (each row is 26px), so scrolling through a deep folder keeps the
// whole ancestor chain in view. Tailwind needs literal class names, so
// the ladder is spelled out; folders nested deeper than it share the last
// rung, overlapping the header above rather than drifting off screen.
func sidebarStickyTop(depth int) string {
	tops := []string{"top-0", "top-[26px]", "top-[52px]", "top-[78px]", "top-[104px]", "top-[130px]", "top-[156px]", "top-[182px]"}
	return tops[min(max(depth, 0), len(tops)-1)]
}

// sidebarStickyZ stacks a shallower header above a deeper one: when a
// nested folder's rows end, its header slides up under its parent's.
func sidebarStickyZ(depth int) string {
	zs := []string{"z-[8]", "z-[7]", "z-[6]", "z-[5]", "z-[4]", "z-[3]", "z-[2]", "z-[1]"}
	return zs[min(max(depth, 0), len(zs)-1)]
}

// sidebarChildCount labels an expanded folder's header with how many
// entries it holds.
func sidebarChildCount(n sidebarNode) string {
	return fmt.Sprintf("%d", len(n.Children))
}

// sidebarActivePath is the current directory/file path (trimmed, no
// leading/trailing slash). Exposed to the client as data-cb-active-path so
// the sidebar's collapse-state JS can force-expand any folder the user has
// navigated into, even if they had previously collapsed it there.
func sidebarActivePath(d CodeBrowseShellData) string {
	return strings.Trim(d.Path, "/")
}

// codeBrowseRepoKey scopes client-side sidebar state (collapsed folders) to
// one repo, exposed as data-cb-repo, so an in-memory collapse set doesn't
// bleed between repos browsed in the same tab session.
func codeBrowseRepoKey(d CodeBrowseShellData) string {
	return d.Namespace + "/" + d.Name
}

// formatSize renders a byte count as a short human string.
func formatSize(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	}
}

// formatLines renders a line count ("1 line" / "N lines").
func formatLines(n int) string {
	if n == 1 {
		return "1 line"
	}
	return fmt.Sprintf("%d lines", n)
}

func treePagePathLabel(path string) string {
	path = strings.Trim(path, "/")
	if path == "" {
		return "/"
	}
	return path
}

func treeEntryCountLabel(n int) string {
	if n == 1 {
		return "1 entry"
	}
	return fmt.Sprintf("%d entries", n)
}

func codeBrowseTitle(d CodeBrowseShellData) string {
	label := treePagePathLabel(d.Path)
	if d.Kind == "blob" {
		label = d.Path
	}
	return d.Namespace + "/" + d.Name + ": " + label
}

// BuildCodePathBreadcrumbs returns path-only breadcrumbs for the code browser.
// Repo, branch, and commit context live elsewhere in the chrome, so the
// breadcrumb stays focused on the current directory/file path.
func BuildCodePathBreadcrumbs(ns, name, rev, path string) []components.BreadcrumbSegment {
	revSeg := url.PathEscape(rev)
	root := components.BreadcrumbSegment{Label: "/", Href: "/" + ns + "/" + name + "/tree/" + revSeg + "/"}
	path = strings.Trim(path, "/")
	if path == "" {
		root.Href = ""
		return []components.BreadcrumbSegment{root}
	}
	segs := []components.BreadcrumbSegment{root}
	cur := "/" + ns + "/" + name + "/tree/" + revSeg
	parts := strings.Split(path, "/")
	for i, p := range parts {
		cur = cur + "/" + url.PathEscape(p)
		href := cur
		if i == len(parts)-1 {
			href = ""
		}
		segs = append(segs, components.BreadcrumbSegment{Label: p, Href: href})
	}
	return segs
}

// cbCrumbLabel names a path crumb; the root crumb (labeled "/") reads as
// the repository's name, which is where it leads.
func cbCrumbLabel(d CodeBrowseShellData, label string) string {
	if label == "/" {
		return d.Name
	}
	return label
}

// cbPathTitle is the path crumbs' tooltip: the repo and the full path,
// which the crumbs may show only part of.
func cbPathTitle(d CodeBrowseShellData) string {
	if d.Path == "" {
		return d.Name
	}
	return d.Name + "/" + d.Path
}

// cbCrumbFolders are the crumbs the path can fold away: the folders
// between the repo and the page itself.
func cbCrumbFolders(d CodeBrowseShellData) []components.BreadcrumbSegment {
	if len(d.Breadcrumbs) < 3 {
		return nil
	}
	return d.Breadcrumbs[1 : len(d.Breadcrumbs)-1]
}

// cbCrumbIndentClass indents a folded folder in the crumbs' menu by its
// depth, so the list reads as the nesting it came from.
func cbCrumbIndentClass(depth int) string {
	// The menu row's own padding is px-2.5; each level adds 8px to it.
	indents := []string{"", "pl-4.5", "pl-6.5", "pl-8.5", "pl-10.5", "pl-12.5"}
	return indents[min(depth, len(indents)-1)]
}

// cbCrumbLinkClass styles a crumb that links to the repo or a folder.
func cbCrumbLinkClass() string {
	return "min-w-[2ch] truncate text-console-ink-65 no-underline hover:text-console-ink-95 hover:no-underline"
}

// cbCurrentCrumbClass colors the path's last segment, the page itself. A
// path missing on this revision stays muted.
func cbCurrentCrumbClass(d CodeBrowseShellData) string {
	if d.Missing {
		return "text-console-ink-65"
	}
	return "font-medium text-console-ink-95"
}

// cbBranchMenuURL loads the branch switcher's list (CodeBrowseBranchMenu)
// for the page's path.
func cbBranchMenuURL(d CodeBrowseShellData) string {
	return "/" + url.PathEscape(d.Namespace) + "/" + url.PathEscape(d.Name) + "/-/branch-menu?" +
		url.Values{"kind": {d.Kind}, "rev": {d.Rev}, "path": {d.Path}}.Encode()
}

// cbScopedNavAttrs scope a boosted link inside the code browser to the
// content pane: the swap replaces #cb-pane and refreshes the sidebar rows
// and the top bar search's rev field out of band (see CodeBrowseShell).
func cbScopedNavAttrs() templ.Attributes {
	return templ.Attributes{
		"hx-target":     "#cb-pane",
		"hx-select":     "#cb-pane",
		"hx-select-oob": "#cb-sidebar,#global-search-rev",
		"hx-swap":       "outerHTML show:none",
	}
}

// cbBranchHref links to the page's path on another branch. It goes
// through the ?branch= redirect (redirectBranchSwitch in ui/server), the
// same one the old branch <select> submitted to.
func cbBranchHref(d CodeBrowseShellData, branch string) string {
	href := codeBrowseCurrentHref(d)
	if branch == d.Rev {
		return href
	}
	return href + "?branch=" + url.QueryEscape(branch)
}

// cbPermalinkHref is the page's path pinned to the resolved commit, so the
// link keeps showing this exact content after the branch moves. "" when
// there is nothing to pin.
func cbPermalinkHref(d CodeBrowseShellData) string {
	if d.ResolvedSHA == "" || d.Missing {
		return ""
	}
	if d.Kind == "blob" {
		return blobPathHref(d.Namespace, d.Name, d.ResolvedSHA, d.Path)
	}
	return treePathHref(d.Namespace, d.Name, d.ResolvedSHA, d.Path)
}

// blobShellData is the shell chrome for a file page; a path missing on
// this revision drops the permalink.
func blobShellData(d BlobPageData) CodeBrowseShellData {
	shell := d.CodeBrowseShellData
	shell.Missing = d.Missing
	return shell
}

// blobFacts is the header's one-line file summary: "Go · 314 lines ·
// 10.4 KB", leaving out whatever is unknown (binary files have no language
// or line count).
func blobFacts(d BlobPageData) string {
	parts := make([]string, 0, 3)
	if d.Lang != "" {
		parts = append(parts, d.Lang)
	}
	if d.LineCount > 0 {
		parts = append(parts, formatLines(d.LineCount))
	}
	parts = append(parts, formatSize(d.Size))
	return strings.Join(parts, " · ")
}

// CodeLastChangeURL loads the last-change bar for path browsed at rev,
// pinned to rev's resolved commit sha.
func CodeLastChangeURL(ns, name, rev, sha, path string) string {
	return "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/-/last-change?" +
		url.Values{"rev": {sha}, "branch": {rev}, "path": {path}}.Encode()
}

// blobViewSwitchClass frames the markdown and SVG view switches as one
// segmented control.
func blobViewSwitchClass() string {
	return "inline-flex items-center gap-0.5 rounded-lg border border-console-line bg-console-bg-1 p-0.5"
}

// outlineGlyph is an outline entry's one-letter kind badge.
func outlineGlyph(kind string) string {
	switch kind {
	case "func":
		return "f"
	case "type":
		return "T"
	case "const":
		return "c"
	default:
		return "v"
	}
}

// outlineKindLabel names an outline entry's kind for its tooltip.
func outlineKindLabel(kind string) string {
	switch kind {
	case "func":
		return "Function"
	case "type":
		return "Type"
	case "const":
		return "Constant"
	default:
		return "Variable"
	}
}

// outlineGlyphClass tints the kind badge: functions blue, types amber,
// values green.
func outlineGlyphClass(kind string) string {
	base := "flex h-4 w-4 shrink-0 items-center justify-center rounded font-console-mono text-[9.5px] font-semibold "
	switch kind {
	case "func":
		return base + "bg-console-blue/15 text-console-blue"
	case "type":
		return base + "bg-console-amber/15 text-console-amber"
	default:
		return base + "bg-console-add/15 text-console-add"
	}
}

// blobHasRefs reports whether a clicked name in the source can be looked
// up: the rail shows the results, and lookups pin to the page's commit.
func blobHasRefs(d BlobPageData) bool {
	return d.ShowOutline && d.ResolvedSHA != ""
}

// blobLineAttrs gives the source view's scroller what codebrowse.js needs
// to make line links that follow their lines (#L10-L14@<commit>) and to
// follow one made on another commit: the line map endpoint, the commit the
// page shows, the file's path, and the prefix of a blob link (for the lines
// on the link's own commit, when they changed since).
func blobLineAttrs(d BlobPageData) templ.Attributes {
	if d.ResolvedSHA == "" {
		return nil
	}
	return templ.Attributes{
		"data-cb-line-map":  "/" + d.Namespace + "/" + d.Name + "/-/line-map",
		"data-cb-line-sha":  d.ResolvedSHA,
		"data-cb-line-path": d.Path,
		"data-cb-line-blob": "/" + d.Namespace + "/" + d.Name + "/blob/",
	}
}

// blobRefsAttrs gives the source view's scroller what codebrowse.js needs
// to look up a clicked name: the references endpoint, the commit the page
// shows (so every lookup matches the lines on screen), the file's path,
// and the prefix of a blob link on the page's revision. Only files with
// the rail get them, since that is where the results show.
func blobRefsAttrs(d BlobPageData) templ.Attributes {
	if !blobHasRefs(d) {
		return nil
	}
	return templ.Attributes{
		"data-cb-refs-url":  "/" + d.Namespace + "/" + d.Name + "/-/references",
		"data-cb-sha":       d.ResolvedSHA,
		"data-cb-path":      d.Path,
		"data-cb-blob-href": "/" + d.Namespace + "/" + d.Name + "/blob/" + url.PathEscape(d.Rev) + "/",
	}
}
