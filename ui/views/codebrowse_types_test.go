package views

import (
	"strings"
	"testing"
)

// TestBuildCodePathBreadcrumbsEscapesSegments verifies path segments with
// URL-special characters are percent-escaped in hrefs while labels keep
// the raw name for display.
func TestBuildCodePathBreadcrumbsEscapesSegments(t *testing.T) {
	segs := BuildCodePathBreadcrumbs("alice", "site", "main", "a b/c#d")
	var found bool
	for _, s := range segs {
		if s.Label != "a b" {
			continue
		}
		found = true
		if !strings.Contains(s.Href, "a%20b") {
			t.Errorf("href %q should escape the space", s.Href)
		}
		if strings.Contains(s.Href, "a b") {
			t.Errorf("href %q contains a raw space", s.Href)
		}
	}
	if !found {
		t.Fatalf("no 'a b' segment found in %+v", segs)
	}
}

// TestBuildCodePathBreadcrumbsRoot verifies subdirectory and file breadcrumbs
// keep a clickable root segment, and that the root is unlinked at the root
// itself.
func TestBuildCodePathBreadcrumbsRoot(t *testing.T) {
	segs := BuildCodePathBreadcrumbs("alice", "site", "main", "src/bar")
	if len(segs) != 3 {
		t.Fatalf("len(segs) = %d, want 3 (root + 2 path segments): %+v", len(segs), segs)
	}
	if segs[0].Label != "/" || segs[0].Href != "/alice/site/tree/main/" {
		t.Errorf("root segment = %+v, want linked '/'", segs[0])
	}
	if segs[2].Href != "" {
		t.Errorf("final segment should be unlinked, got %q", segs[2].Href)
	}

	rootOnly := BuildCodePathBreadcrumbs("alice", "site", "main", "")
	if len(rootOnly) != 1 || rootOnly[0].Href != "" {
		t.Errorf("root page breadcrumb = %+v, want single unlinked '/'", rootOnly)
	}
}

// The server hands the sidebar a flat pre-order row list; sidebarTree must
// nest each expanded folder's rows under it (and only those), so the view
// can scope sticky headers and indentation guides per folder.
func TestSidebarTreeNestsExpandedFolders(t *testing.T) {
	rows := []TreeRow{
		{Name: "README.md", Path: "README.md"},
		{Name: "src", Path: "src", IsDir: true, Expanded: true},
		{Name: "bar", Path: "src/bar", IsDir: true, Expanded: true, Depth: 1},
		{Name: "baz.go", Path: "src/bar/baz.go", Depth: 2},
		{Name: "qux", Path: "src/qux", IsDir: true, Depth: 1},
		{Name: "foo.go", Path: "src/foo.go", Depth: 1},
		{Name: "zzz.txt", Path: "zzz.txt"},
	}
	var render func(nodes []sidebarNode) string
	render = func(nodes []sidebarNode) string {
		var b strings.Builder
		for _, n := range nodes {
			b.WriteString(n.Row.Name)
			if len(n.Children) > 0 {
				b.WriteString("(" + render(n.Children) + ")")
			}
			b.WriteString(" ")
		}
		return strings.TrimSpace(b.String())
	}
	got := render(sidebarTree(rows))
	want := "README.md src(bar(baz.go) qux foo.go) zzz.txt"
	if got != want {
		t.Errorf("sidebarTree = %q, want %q", got, want)
	}
}

func TestIsTestFileName(t *testing.T) {
	for name, want := range map[string]bool{
		"handlers_test.go":  true,
		"app.test.ts":       true,
		"widget.spec.tsx":   true,
		"handlers.go":       false,
		"testdata":          false,
		"latest.go":         false,
		"contest_notes.md":  false,
		"spec.md":           false,
		"inspect.special.c": false,
	} {
		if got := isTestFileName(name); got != want {
			t.Errorf("isTestFileName(%q) = %v, want %v", name, got, want)
		}
	}
}

// Only the page's own row is highlighted; test files are dimmed.
func TestSidebarRowClass(t *testing.T) {
	d := CodeBrowseShellData{Path: "src/foo.go"}
	cur := sidebarRowClass(d, TreeRow{Name: "foo.go", Path: "src/foo.go"})
	if !strings.Contains(cur, "ring-console-blue/35") {
		t.Errorf("current row class %q missing the highlight", cur)
	}
	anc := sidebarRowClass(d, TreeRow{Name: "src", Path: "src", IsDir: true, Expanded: true})
	if strings.Contains(anc, "ring-console-blue") {
		t.Errorf("ancestor folder row %q should not be highlighted", anc)
	}
	test := sidebarRowClass(d, TreeRow{Name: "foo_test.go", Path: "src/foo_test.go"})
	if !strings.Contains(test, "text-console-ink-50") {
		t.Errorf("test file row class %q should be dimmed", test)
	}
}

// TestCbCrumbFolders verifies only the folders between the repo and the
// page itself can fold.
func TestCbCrumbFolders(t *testing.T) {
	d := CodeBrowseShellData{Breadcrumbs: BuildCodePathBreadcrumbs("alice", "site", "main", "a/b/c.go")}
	var labels []string
	for _, f := range cbCrumbFolders(d) {
		labels = append(labels, f.Label)
	}
	if got := strings.Join(labels, "/"); got != "a/b" {
		t.Errorf("folders = %q, want a/b", got)
	}
	d.Breadcrumbs = BuildCodePathBreadcrumbs("alice", "site", "main", "c.go")
	if got := cbCrumbFolders(d); len(got) != 0 {
		t.Errorf("a top-level file has folders %v", got)
	}
}
