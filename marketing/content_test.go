package marketing

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
)

func TestParseFrontmatter(t *testing.T) {
	meta, body := parseFrontmatter("---\r\ntitle: \"Quoted: yes\"\ntags: [a, 'b c', \"d\"]\nempty: []\nnot a pair\n---\n# Body\n")
	if got := str(meta["title"]); got != "Quoted: yes" {
		t.Errorf("title = %q", got)
	}
	if got := strs(meta["tags"]); !reflect.DeepEqual(got, []string{"a", "b c", "d"}) {
		t.Errorf("tags = %q", got)
	}
	if got := strs(meta["empty"]); len(got) != 0 {
		t.Errorf("empty = %q", got)
	}
	if body != "# Body\n" {
		t.Errorf("body = %q", body)
	}
	if meta, body := parseFrontmatter("no frontmatter"); len(meta) != 0 || body != "no frontmatter" {
		t.Errorf("no frontmatter: %v %q", meta, body)
	}
}

// Docs sort by section (guides, reference, self-hosting; an unknown
// section is guides), then by order (frontmatter, else the
// NN- prefix, else 99), then by title; drafts are hidden; slugs drop the
// prefix unless set.
func TestLoadDocs(t *testing.T) {
	fsys := fstest.MapFS{
		"content/docs/01-start.md":    {Data: []byte("---\ntitle: Start\n---\nIntro text.\n")},
		"content/docs/10-zeta.md":     {Data: []byte("---\ntitle: Zeta\nsection: reference\n---\n")},
		"content/docs/11-alpha.md":    {Data: []byte("---\ntitle: Alpha\nsection: reference\norder: 10\n---\n")},
		"content/docs/12-last.md":     {Data: []byte("---\nsection: reference\norder: 90\nslug: custom\n---\n# From H1\n")},
		"content/docs/nonum.md":       {Data: []byte("---\ntitle: No number\n---\n")},
		"content/docs/13-draft.md":    {Data: []byte("---\ntitle: Draft\ndraft: true\n---\n")},
		"content/docs/notes.txt":      {Data: []byte("ignored")},
		"content/docs/14-untitled.md": {Data: []byte("plain body")},
		"content/docs/02-host.md":     {Data: []byte("---\ntitle: Host\nsection: self-host\n---\n")},
		"content/docs/15-typo.md":     {Data: []byte("---\ntitle: Typo\nsection: refrence\n---\n")},
	}
	var got []string
	for _, p := range loadDocs(fsys, false, buildinfo.Release) {
		got = append(got, p.Section+"/"+p.Slug+"/"+p.Title)
	}
	want := []string{
		"guides/start/Start",
		"guides/untitled/untitled",
		"guides/typo/Typo",
		"guides/nonum/No number",
		"reference/alpha/Alpha",
		"reference/zeta/Zeta",
		"reference/custom/From H1",
		"self-host/host/Host",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("docs:\n got %q\nwant %q", got, want)
	}
}

// A docs body's {{release}} becomes the release it is loaded for; a post's is left
// alone, since posts are dated and keep the version they were written for.
func TestLoadDocsRelease(t *testing.T) {
	fsys := fstest.MapFS{
		"content/docs/01-a.md":            {Data: []byte("---\ntitle: A\n---\nRun `curl .../v{{release}}/compose.yaml`.\n")},
		"content/blog/2026-01-01-post.md": {Data: []byte("---\ntitle: P\n---\nOn {{release}}.\n")},
	}
	docs := loadDocs(fsys, false, buildinfo.Release)
	if len(docs) != 1 || !strings.Contains(docs[0].Body, "/v"+buildinfo.Release+"/compose.yaml") || strings.Contains(docs[0].Body, ReleasePlaceholder) {
		t.Errorf("docs body = %q, want {{release}} replaced with %s", docs[0].Body, buildinfo.Release)
	}
	posts := loadPosts(fsys, false)
	if len(posts) != 1 || !strings.Contains(posts[0].Body, ReleasePlaceholder) {
		t.Errorf("post body = %q, want {{release}} kept", posts[0].Body)
	}
}

// Posts sort newest first; the date and slug fall back to the filename's
// YYYY-MM-DD- prefix, the author to DefaultAuthor.
func TestLoadPosts(t *testing.T) {
	fsys := fstest.MapFS{
		"content/blog/2026-07-01-older.md": {Data: []byte("---\ntitle: Older\nauthor: Jo\n---\n")},
		"content/blog/2026-08-01-newer.md": {Data: []byte("---\ntitle: Newer\ndate: 2026-08-02\n---\n")},
		"content/blog/2026-09-01-draft.md": {Data: []byte("---\ntitle: Draft\ndraft: true\n---\n")},
	}
	posts := loadPosts(fsys, false)
	if len(posts) != 2 {
		t.Fatalf("posts = %+v", posts)
	}
	if p := posts[0]; p.Slug != "newer" || p.Date != "2026-08-02" || p.Author != DefaultAuthor {
		t.Errorf("first = %+v", p)
	}
	if p := posts[1]; p.Slug != "older" || p.Date != "2026-07-01" || p.Author != "Jo" {
		t.Errorf("second = %+v", p)
	}
}

// Drafts load only when asked for (dev mode).
func TestLoadDrafts(t *testing.T) {
	fsys := fstest.MapFS{
		"content/docs/01-draft.md":         {Data: []byte("---\ntitle: Draft doc\ndraft: true\n---\n")},
		"content/blog/2026-09-01-draft.md": {Data: []byte("---\ntitle: Draft post\ndraft: true\n---\n")},
	}
	if docs, posts := loadDocs(fsys, false, buildinfo.Release), loadPosts(fsys, false); len(docs)+len(posts) != 0 {
		t.Errorf("drafts loaded without drafts: %+v %+v", docs, posts)
	}
	if docs, posts := loadDocs(fsys, true, buildinfo.Release), loadPosts(fsys, true); len(docs) != 1 || len(posts) != 1 {
		t.Errorf("drafts: got %d docs, %d posts; want 1 each", len(docs), len(posts))
	}
}

func TestExcerpt(t *testing.T) {
	body := "# Title\n\n```bash\ncode\n```\n\nSee [the docs](/docs) for **more**.\n\n## Next\n\nAnother line here.\n"
	if got, want := Excerpt(body, 160), "See the docs for more. Another line here."; got != want {
		t.Errorf("Excerpt = %q; want %q", got, want)
	}
	if got, want := Excerpt("one two three four five", 12), "one two..."; got != want {
		t.Errorf("Excerpt cut = %q; want %q", got, want)
	}
}

// The embedded content parses: every page has a title and description, and
// slugs are unique per section of the site.
func TestEmbeddedContent(t *testing.T) {
	for name, pages := range map[string][]Page{"docs": Docs(), "blog": Blog()} {
		if len(pages) == 0 {
			t.Fatalf("no %s pages", name)
		}
		seen := map[string]bool{}
		for _, p := range pages {
			if p.Title == "" || p.Description == "" || p.Slug == "" {
				t.Errorf("%s %s: missing title, description or slug: %+v", name, p.File, p)
			}
			if seen[p.Slug] {
				t.Errorf("%s: duplicate slug %q", name, p.Slug)
			}
			seen[p.Slug] = true
		}
	}
	if d := Docs()[0]; d.Slug != "getting-started" {
		t.Errorf("first doc = %q; want getting-started", d.Slug)
	}
}

// Every page has its committed share card (`cd ui && bun run og`, run by
// hand), which its og:image names. No doc takes a
// section's name as its slug: /docs/<section>.md serves the section.
func TestEmbeddedContent_Cards(t *testing.T) {
	for dir, pages := range map[string][]Page{"docs": Docs(), "blog": Blog()} {
		for _, p := range pages {
			if p.Image != "" {
				continue
			}
			if _, err := os.Stat(filepath.Join("public", "og", dir, p.Slug+".png")); err != nil {
				t.Errorf("%s/%s: no share card (run cd ui && bun run og): %v", dir, p.Slug, err)
			}
		}
	}
	for _, p := range Docs() {
		for _, section := range DocSections {
			if p.Slug == section {
				t.Errorf("doc %s takes the section name %q as its slug", p.File, section)
			}
		}
	}
}
