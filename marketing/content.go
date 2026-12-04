package marketing

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf16"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
)

// The docs and the blog: markdown files under content/docs and
// content/blog, each a page with no registration step. The slug, title,
// description, ordering and the rest come from the filename and the
// frontmatter, as they did on the React site this replaced, so URLs and
// share tags stay what they were.
//
// Frontmatter (all optional), one `key: value` per line between --- lines:
//
//	title:             page title (falls back to the first H1, then the slug)
//	description:       meta description (falls back to an excerpt of the body)
//	section:           docs only: "guides" (default), "reference" or
//	                   "self-host"
//	order:             docs only: sort key in the section (falls back to the
//	                   NN- filename prefix, then 99)
//	slug:              URL slug (falls back to the filename minus its prefix)
//	date:              YYYY-MM-DD (blog: falls back to the YYYY-MM-DD- prefix)
//	author:            blog only: byline ("GitStack team" by default)
//	draft: true        hide the page (dev mode serves it; see ServeFromDisk)
//
// In a docs page's body, {{release}} becomes the newest published release
// (Release), so commands that name a version stay current without editing
// the page and never name one that is not out yet.
//	image:             share card override (default /og/<docs|blog>/<slug>.png)
//	socialTitle:       og:title / twitter:title override
//	socialDescription: og:description / twitter:description override
//	twitterCreator:    @handle for twitter:creator
//	tags: [a, b]       article:tag and JSON-LD keywords
//	aliases: [a, b]    blog only: old slugs that redirect to this post

//go:embed content
var contentFS embed.FS

// Doc sections, in reading order.
const (
	SectionGuides    = "guides"
	SectionReference = "reference"
	SectionSelfHost  = "self-host"
)

// DocSections is the docs' section order: guides, then reference, then
// self-hosting, which is for whoever runs a server rather than uses one.
var DocSections = []string{SectionGuides, SectionReference, SectionSelfHost}

// SectionLabel is a docs section's display name.
func SectionLabel(section string) string {
	switch section {
	case SectionReference:
		return "Reference"
	case SectionSelfHost:
		return "Self-hosting"
	}
	return "Guides"
}

// ReleasePlaceholder in a docs page's body is replaced with Release, such
// as 0.12.2.
const ReleasePlaceholder = "{{release}}"

// releaseSource is SetRelease's function; nil reads buildinfo.Release.
var releaseSource atomic.Pointer[func() string]

// SetRelease makes {{release}} follow release, read again on every Docs
// call: the server passes its release check's newest published release
// (internal/server/release), so a docs page names a release only once it
// is out, even when the commit that bumps buildinfo.Release deploys before
// the release is published. release returning "" (the check is off or has
// not answered yet) or nil falls back to buildinfo.Release. Call it at
// startup, before serving.
func SetRelease(release func() string) {
	if release == nil {
		releaseSource.Store(nil)
		return
	}
	releaseSource.Store(&release)
}

// plainRelease is a release version as {{release}} may name it.
var plainRelease = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

// Release is the version {{release}} stands for now: SetRelease's answer
// when it is a plain X.Y.Z, else buildinfo.Release.
func Release() string {
	if f := releaseSource.Load(); f != nil {
		if v := (*f)(); plainRelease.MatchString(v) {
			return v
		}
	}
	return buildinfo.Release
}

// DefaultAuthor is a blog post's byline when its frontmatter names none.
const DefaultAuthor = "GitStack team"

// Page is one docs page or blog post.
type Page struct {
	Slug        string
	Title       string
	Description string
	// Section is the docs section (one of DocSections); "" for a blog
	// post.
	Section string
	// Order sorts docs within their section.
	Order int
	// Date is YYYY-MM-DD, or "".
	Date string
	// Author is a blog post's byline; "" for docs.
	Author string
	// Body is the markdown after the frontmatter, as written.
	Body              string
	Image             string
	SocialTitle       string
	SocialDescription string
	TwitterCreator    string
	Tags              []string
	// Aliases are a renamed post's old slugs, so links to them keep
	// working.
	Aliases []string
	// File is the source file's name, e.g. "01-getting-started.md".
	File string
	// Source is the source file's path from the repo root, e.g.
	// "marketing/content/docs/01-getting-started.md".
	Source string
	// BodyLine is the 1-based line of the source file that Body starts on:
	// 1 with no frontmatter, else the line after its closing ---.
	BodyLine int
}

// ShareTitle is og:title: the socialTitle override, else the title.
func (p Page) ShareTitle() string {
	if p.SocialTitle != "" {
		return p.SocialTitle
	}
	return p.Title
}

// ShareDescription is the meta and og description: the socialDescription
// override, else the description.
func (p Page) ShareDescription() string {
	if p.SocialDescription != "" {
		return p.SocialDescription
	}
	return p.Description
}

// embedded is the embedded content, loaded for one release and loaded
// again when Release moves; embeddedMu serializes the loads.
var (
	embedded   atomic.Pointer[contentSet]
	embeddedMu sync.Mutex
)

// contentSet is one load of the docs and the blog.
type contentSet struct {
	docs  []Page
	posts []Page
	// release is the Release the docs' {{release}} became.
	release string
	// version changes whenever a source file or the release does.
	version string
}

// current is the content to serve: the embedded files, loaded once per
// Release, or the files on disk in dev mode (ServeFromDisk).
func current() *contentSet {
	if root := DevRoot(); root != "" {
		return diskContent(root)
	}
	rel := Release()
	if set := embedded.Load(); set != nil && set.release == rel {
		return set
	}
	embeddedMu.Lock()
	defer embeddedMu.Unlock()
	if set := embedded.Load(); set != nil && set.release == rel {
		return set
	}
	set := &contentSet{
		docs:    loadDocs(contentFS, false, rel),
		posts:   loadPosts(contentFS, false),
		release: rel,
		version: "embedded " + rel,
	}
	embedded.Store(set)
	return set
}

// Docs returns every published docs page in reading order: guides before
// reference, then by order, then by title. Prev / next follow this order.
func Docs() []Page {
	return current().docs
}

// Blog returns every published blog post, newest first (title breaks
// ties). Prev / next follow this order: prev is newer, next is older.
func Blog() []Page {
	return current().posts
}

// ContentVersion identifies the content Docs and Blog return. It changes
// whenever Release does and, in dev mode, whenever a file on disk does, so
// callers caching work derived from the content know when to redo it.
func ContentVersion() string {
	return current().version
}

// Dev mode serves the content from a checkout's files instead of the
// embedded copy, so a saved markdown change shows on the next request with
// no restart. The local sandbox turns it on (GITSTACK_SITE_DEV_ROOT); a
// deployed server never does.
var (
	devMu      sync.Mutex
	devRoot    string
	devContent contentSet
	devStamp   string
)

// ServeFromDisk switches the site to the markdown under
// root/marketing/content (root is a checkout of this repo), read again
// whenever a file there changes, with drafts served like any other page,
// and to root/marketing/public for the files Handler serves. "" switches back to the embedded content. Call it at
// startup, before serving.
func ServeFromDisk(root string) {
	devMu.Lock()
	defer devMu.Unlock()
	devRoot, devStamp, devContent = root, "", contentSet{}
}

// DevRoot is the checkout ServeFromDisk named, or "" when the site serves
// its embedded content.
func DevRoot() string {
	devMu.Lock()
	defer devMu.Unlock()
	return devRoot
}

// diskContent is the content under root, reloaded when a file's name,
// size or modification time changes since the last load. The root is part
// of the stamp, so pointing at another checkout always reloads.
func diskContent(root string) *contentSet {
	fsys := os.DirFS(filepath.Join(root, "marketing"))
	rel := Release()
	stamp := root + "\n" + rel + "\n" + contentStamp(fsys)
	devMu.Lock()
	defer devMu.Unlock()
	if stamp != devStamp || devContent.version == "" {
		sum := sha256.Sum256([]byte(stamp))
		devContent = contentSet{
			docs:    loadDocs(fsys, true, rel),
			posts:   loadPosts(fsys, true),
			release: rel,
			version: hex.EncodeToString(sum[:8]),
		}
		devStamp = stamp
	}
	set := devContent
	return &set
}

// contentStamp lists every markdown file under content/docs and
// content/blog with its size and modification time.
func contentStamp(fsys fs.FS) string {
	var b strings.Builder
	for _, dir := range []string{"content/docs", "content/blog"} {
		entries, _ := fs.ReadDir(fsys, dir)
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			fmt.Fprintf(&b, "%s/%s %d %d\n", dir, e.Name(), info.Size(), info.ModTime().UnixNano())
		}
	}
	return b.String()
}

// FindDoc returns the docs page with slug and its index in Docs().
func FindDoc(slug string) (Page, int, bool) {
	return find(Docs(), slug)
}

// FindPost returns the blog post with slug and its index in Blog().
func FindPost(slug string) (Page, int, bool) {
	return find(Blog(), slug)
}

// FindPostAlias returns the blog post that lists slug among its aliases.
func FindPostAlias(slug string) (Page, bool) {
	for _, p := range Blog() {
		for _, a := range p.Aliases {
			if a == slug {
				return p, true
			}
		}
	}
	return Page{}, false
}

func find(pages []Page, slug string) (Page, int, bool) {
	for i, p := range pages {
		if p.Slug == slug {
			return p, i, true
		}
	}
	return Page{}, -1, false
}

var (
	orderPrefix = regexp.MustCompile(`^(\d+)-`)
	datePrefix  = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})-`)
	firstH1     = regexp.MustCompile(`(?m)^#\s+(.+)$`)
)

// loadDocs reads the docs under content/docs, drafts too when drafts is
// set, with {{release}} in their bodies replaced by release.
func loadDocs(fsys fs.FS, drafts bool, release string) []Page {
	var out []Page
	for _, f := range markdownFiles(fsys, "content/docs") {
		meta, body := parseFrontmatter(f.raw)
		if !drafts && str(meta["draft"]) == "true" {
			continue
		}
		order := 99
		if raw := str(meta["order"]); raw != "" {
			if n, ok := leadingInt(raw); ok {
				order = n
			}
		} else if m := orderPrefix.FindStringSubmatch(f.name); m != nil {
			order, _ = strconv.Atoi(m[1])
		}
		slug := str(meta["slug"])
		if slug == "" {
			slug = strings.TrimSuffix(orderPrefix.ReplaceAllString(f.name, ""), ".md")
		}
		section := SectionGuides
		if s := str(meta["section"]); slices.Contains(DocSections, s) {
			section = s
		}
		p := page(f, slug, meta, strings.ReplaceAll(body, ReleasePlaceholder, release))
		p.Section = section
		p.Order = order
		out = append(out, p)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Section != b.Section {
			return sectionIndex(a.Section) < sectionIndex(b.Section)
		}
		if a.Order != b.Order {
			return a.Order < b.Order
		}
		return a.Title < b.Title
	})
	return out
}

// loadPosts reads the posts under content/blog, drafts too when drafts is
// set.
func loadPosts(fsys fs.FS, drafts bool) []Page {
	var out []Page
	for _, f := range markdownFiles(fsys, "content/blog") {
		meta, body := parseFrontmatter(f.raw)
		if !drafts && str(meta["draft"]) == "true" {
			continue
		}
		slug := str(meta["slug"])
		if slug == "" {
			slug = strings.TrimSuffix(datePrefix.ReplaceAllString(f.name, ""), ".md")
		}
		p := page(f, slug, meta, body)
		if p.Date == "" {
			if m := datePrefix.FindStringSubmatch(f.name); m != nil {
				p.Date = m[1]
			}
		}
		p.Author = str(meta["author"])
		if p.Author == "" {
			p.Author = DefaultAuthor
		}
		out = append(out, p)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Date != b.Date {
			return a.Date > b.Date
		}
		return a.Title < b.Title
	})
	return out
}

// page fills the fields docs and posts share.
func page(f contentFile, slug string, meta map[string]any, body string) Page {
	title := str(meta["title"])
	if title == "" {
		if m := firstH1.FindStringSubmatch(body); m != nil {
			title = m[1]
		} else {
			title = strings.ReplaceAll(slug, "-", " ")
		}
	}
	description := str(meta["description"])
	if description == "" {
		description = Excerpt(body, 160)
	}
	return Page{
		Slug:              slug,
		Title:             title,
		Description:       description,
		Date:              str(meta["date"]),
		Body:              body,
		Image:             str(meta["image"]),
		SocialTitle:       str(meta["socialTitle"]),
		SocialDescription: str(meta["socialDescription"]),
		TwitterCreator:    str(meta["twitterCreator"]),
		Tags:              strs(meta["tags"]),
		Aliases:           strs(meta["aliases"]),
		File:              f.name,
		Source:            f.path,
		// The body is the tail of the file: the lines before it are the
		// frontmatter's.
		BodyLine: strings.Count(f.raw[:len(f.raw)-len(body)], "\n") + 1,
	}
}

func sectionIndex(section string) int {
	for i, s := range DocSections {
		if s == section {
			return i
		}
	}
	return len(DocSections)
}

type contentFile struct {
	name string
	// path is the file's path from the repo root.
	path string
	raw  string
}

// markdownFiles reads the .md files directly under dir, by name.
func markdownFiles(fsys fs.FS, dir string) []contentFile {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil
	}
	var out []contentFile
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		raw, err := fs.ReadFile(fsys, path.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		out = append(out, contentFile{name: e.Name(), path: path.Join("marketing", dir, e.Name()), raw: string(raw)})
	}
	return out
}

var frontmatterRE = regexp.MustCompile(`(?s)^---\r?\n(.*?)\r?\n---\r?\n(.*)$`)

// parseFrontmatter splits a content file into its frontmatter and body.
// Values are strings, or []string for an inline [a, b] list; a matching
// pair of quotes around a value (or a list item) is dropped. A file without
// a frontmatter block is all body.
func parseFrontmatter(raw string) (map[string]any, string) {
	m := frontmatterRE.FindStringSubmatch(raw)
	if m == nil {
		return map[string]any{}, raw
	}
	meta := map[string]any{}
	for _, line := range strings.Split(m[1], "\n") {
		idx := strings.Index(line, ":")
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		value := strings.TrimSpace(line[idx+1:])
		if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") {
			inner := strings.TrimSpace(value[1 : len(value)-1])
			items := []string{}
			if inner != "" {
				for _, part := range strings.Split(inner, ",") {
					items = append(items, unquote(strings.TrimSpace(part)))
				}
			}
			meta[key] = items
			continue
		}
		meta[key] = unquote(value)
	}
	return meta, m[2]
}

func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
		return v[1 : len(v)-1]
	}
	return v
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// strs is a list value, or a one-item list for a non-empty string.
func strs(v any) []string {
	switch v := v.(type) {
	case []string:
		return v
	case string:
		if v != "" {
			return []string{v}
		}
	}
	return nil
}

// leadingInt parses the leading decimal digits of s, as JavaScript's
// parseInt did for the React site.
func leadingInt(s string) (int, bool) {
	end := 0
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	n, err := strconv.Atoi(s[:end])
	return n, err == nil
}

var (
	excerptHeading = regexp.MustCompile(`^#{1,3}\s`)
	excerptLink    = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	excerptMarks   = regexp.MustCompile("[*_`#>]")
	excerptTail    = regexp.MustCompile(`\s\S*$`)
)

// Excerpt is a page's fallback description: its first prose lines (code
// fences and headings skipped, links reduced to their text, markdown marks
// dropped) joined by spaces, cut at a word boundary to at most max
// characters with a trailing "...". Lengths count UTF-16 units, as the
// React site did, so the cut lands where it always has.
func Excerpt(body string, max int) string {
	var parts []string
	inCode := false
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), "```") {
			inCode = !inCode
			continue
		}
		if inCode || excerptHeading.MatchString(line) || strings.TrimSpace(line) == "" {
			continue
		}
		clean := strings.TrimSpace(excerptMarks.ReplaceAllString(excerptLink.ReplaceAllString(line, "$1"), ""))
		if clean != "" {
			parts = append(parts, clean)
		}
		if UTF16Len(strings.Join(parts, " ")) >= max {
			break
		}
	}
	text := strings.Join(parts, " ")
	if UTF16Len(text) <= max {
		return text
	}
	units := utf16.Encode([]rune(text))
	cut := string(utf16.Decode(units[:max-3]))
	return excerptTail.ReplaceAllString(cut, "") + "..."
}

// UTF16Len is s's length in UTF-16 units: JavaScript's string length, which
// the React site measured excerpts and search snippets in.
func UTF16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}
