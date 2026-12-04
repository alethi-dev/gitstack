package marketing

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/render/markdown"
)

// The h2 / h3 ids the site renders must stay the ones the React site gave
// the same headings: deep links, search hits and outside links (alethi.dev
// links to blog sections) point at them. testdata/heading-ids.json was
// produced by running the React renderer's extractHeadingIds over every
// docs, blog and changelog file before it was removed, keyed by
// repo-relative path. Every file it names must still exist and render the
// same ids, and every docs page and blog post must be in it, so a new
// page's anchors are pinned from the start (the failure prints the entry to
// add). Changelog entries are not required: new ones arrive weekly and
// their anchors live on one shared page.
func TestHeadingIDsMatchReactSite(t *testing.T) {
	raw, err := os.ReadFile("testdata/heading-ids.json")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string][]string
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	files := make([]string, 0, len(want))
	for f := range want {
		files = append(files, f)
	}
	sort.Strings(files)
	for _, f := range files {
		src, err := os.ReadFile(filepath.Join("..", f))
		if err != nil {
			t.Errorf("%s: %v (a page deleted on purpose takes its anchors with it: drop its entry from testdata/heading-ids.json)", f, err)
			continue
		}
		if got, w := renderedIDs(t, f, src), want[f]; !reflect.DeepEqual(got, w) && !(len(got) == 0 && len(w) == 0) {
			t.Errorf("%s heading ids:\n got %q\nwant %q", f, got, w)
		}
	}

	for _, dir := range []string{"content/docs", "content/blog"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			key := "marketing/" + dir + "/" + e.Name()
			if !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			if _, ok := want[key]; ok {
				continue
			}
			src, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			entry, _ := json.Marshal(map[string][]string{key: renderedIDs(t, key, src)})
			t.Errorf("%s is not in testdata/heading-ids.json; add its ids so later edits keep them: %s", key, entry)
		}
	}
}

// renderedIDs is the h2 / h3 ids a content file renders with.
func renderedIDs(t *testing.T, name string, src []byte) []string {
	t.Helper()
	_, body := parseFrontmatter(string(src))
	doc, err := markdown.RenderSiteDoc(body)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	ids := []string{}
	for _, h := range doc.Headings {
		ids = append(ids, h.ID)
	}
	return ids
}
