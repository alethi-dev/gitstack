// Package changelog holds GitStack's user-facing release notes: one markdown
// file per entry in this directory, named YYYY-MM-DD-<slug>.md. The server
// reads them for the help menu's What's new panel, its unread dot, and the
// launch card; the public /changelog page and its RSS feed render the same
// entries (ui/server/site.go).
//
// An entry opens with a frontmatter block of "key: value" lines:
//
//	---
//	title: Stacks can land into any branch
//	date: 2026-10-01
//	summary: Start a stack on a release branch with --base, or retarget one later.
//	surface: both
//	gs_version: 0.7.0
//	highlight: true
//	link: /docs/reviews#gs-review-rebase
//	link_label: How retargeting works
//	---
//
// title, date, summary, and surface are required. surface is web, cli, or
// both; gs_version (the gs release that ships the change) is required for
// cli and both. highlight makes the entry eligible for the launch card, and
// fix tags it as a bug fix. quiet lists the entry in the panel and on
// /changelog without counting it as unread, so it never lights the help
// menu's dot; it cannot be combined with highlight. link and link_label are
// optional but come as a pair. Values are plain
// text: no quotes are needed, and there are no inline comments. The body
// after the block is markdown for the /changelog page.
package changelog

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Entries are named YYYY-MM-DD-<slug>.md, so the pattern skips any other
// markdown file a contributor might add here.
//
//go:embed [0-9]*.md
var files embed.FS

// Surface says where a change shows up.
type Surface string

const (
	SurfaceWeb  Surface = "web"
	SurfaceCLI  Surface = "cli"
	SurfaceBoth Surface = "both"
)

// MaxSummary caps an entry's summary, in characters. The What's new panel
// shows it in two lines.
const MaxSummary = 160

// Entry is one changelog entry.
type Entry struct {
	// Slug is the file name without its date prefix and extension. It is the
	// entry's ID and its anchor on the /changelog page.
	Slug string
	// File is the entry's file name.
	File    string
	Title   string
	Date    time.Time // midnight UTC of the entry's date
	Summary string
	Surface Surface
	// GSVersion is the gs release that ships a cli or both entry ("" for a
	// web entry).
	GSVersion string
	Highlight bool
	// Fix tags the entry as a bug fix rather than something new.
	Fix bool
	// Quiet keeps the entry out of the unread count: it is listed, but never
	// lights the help menu's dot or the panel's unread marker.
	Quiet     bool
	Link      string
	LinkLabel string
	// Body is the markdown after the frontmatter block.
	Body string
}

// Web reports whether the entry shows up in the web app.
func (e Entry) Web() bool { return e.Surface == SurfaceWeb || e.Surface == SurfaceBoth }

// CLI reports whether the entry ships in a gs release.
func (e Entry) CLI() bool { return e.Surface == SurfaceCLI || e.Surface == SurfaceBoth }

// DateString is the entry's date as written in its file, YYYY-MM-DD.
func (e Entry) DateString() string { return e.Date.Format(time.DateOnly) }

var (
	allOnce sync.Once
	all     []Entry
)

// All returns every embedded entry, newest first. Entries that fail to parse
// or validate are left out; TestEmbeddedEntries fails the build on them, so
// in practice none are. The slice is shared: callers must not modify it.
func All() []Entry {
	allOnce.Do(func() {
		all, _ = Load(files)
	})
	return all
}

// Load parses and validates every YYYY-MM-DD-<slug>.md file at the root of
// fsys and returns the valid entries, newest first (title breaks ties,
// ignoring case, so the order is stable and reads alphabetically). The error
// joins every problem found, including slugs that more than one file uses;
// entries are returned either way.
func Load(fsys fs.FS) ([]Entry, error) {
	names, err := fs.Glob(fsys, "[0-9]*.md")
	if err != nil {
		return nil, err
	}
	var (
		out   []Entry
		errs  []error
		slugs = map[string]string{}
	)
	for _, name := range names {
		raw, err := fs.ReadFile(fsys, name)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			continue
		}
		e, err := Parse(name, raw)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if prev, dup := slugs[e.Slug]; dup {
			errs = append(errs, fmt.Errorf("%s: slug %q is also used by %s", name, e.Slug, prev))
			continue
		}
		slugs[e.Slug] = name
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Date.Equal(out[j].Date) {
			return out[i].Date.After(out[j].Date)
		}
		if a, b := strings.ToLower(out[i].Title), strings.ToLower(out[j].Title); a != b {
			return a < b
		}
		return out[i].Title < out[j].Title
	})
	return out, errors.Join(errs...)
}

var fileNameRe = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})-([a-z0-9]+(?:-[a-z0-9]+)*)\.md$`)

// versionRe is a gs release version, without the leading v.
var versionRe = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// Parse reads one entry file. name is its file name (YYYY-MM-DD-<slug>.md),
// which supplies the slug and must agree with the date field.
func Parse(name string, raw []byte) (Entry, error) {
	fail := func(format string, args ...any) (Entry, error) {
		return Entry{}, fmt.Errorf("%s: %s", name, fmt.Sprintf(format, args...))
	}
	base := path.Base(name)
	m := fileNameRe.FindStringSubmatch(base)
	if m == nil {
		return fail("file name must be YYYY-MM-DD-<slug>.md with a lowercase, hyphenated slug")
	}
	meta, body, err := splitFrontmatter(string(raw))
	if err != nil {
		return fail("%v", err)
	}
	e := Entry{
		Slug:      m[2],
		File:      base,
		Title:     meta["title"],
		Summary:   meta["summary"],
		Surface:   Surface(meta["surface"]),
		GSVersion: meta["gs_version"],
		Link:      meta["link"],
		LinkLabel: meta["link_label"],
		Body:      strings.TrimSpace(body),
	}
	for key := range meta {
		if !knownKeys[key] {
			return fail("unknown frontmatter key %q", key)
		}
	}
	date, ok := meta["date"]
	if !ok {
		return fail("missing date")
	}
	e.Date, err = time.Parse(time.DateOnly, date)
	if err != nil {
		return fail("date %q is not YYYY-MM-DD", date)
	}
	if date != m[1] {
		return fail("date %s does not match the file name's %s", date, m[1])
	}
	for key, dst := range map[string]*bool{"highlight": &e.Highlight, "fix": &e.Fix, "quiet": &e.Quiet} {
		v, ok := meta[key]
		if !ok {
			continue
		}
		if *dst, err = strconv.ParseBool(v); err != nil {
			return fail("%s %q is not true or false", key, v)
		}
	}
	if err := e.validate(); err != nil {
		return fail("%v", err)
	}
	return e, nil
}

var knownKeys = map[string]bool{
	"title": true, "date": true, "summary": true, "surface": true,
	"gs_version": true, "highlight": true, "fix": true, "quiet": true, "link": true, "link_label": true,
}

// validate checks the rules every entry follows.
func (e Entry) validate() error {
	switch {
	case e.Title == "":
		return errors.New("missing title")
	case e.Summary == "":
		return errors.New("missing summary")
	case utf8.RuneCountInString(e.Summary) > MaxSummary:
		return fmt.Errorf("summary is %d characters; the cap is %d", utf8.RuneCountInString(e.Summary), MaxSummary)
	}
	switch e.Surface {
	case SurfaceWeb:
		if e.GSVersion != "" {
			return errors.New("gs_version is only for cli and both entries")
		}
	case SurfaceCLI, SurfaceBoth:
		if e.GSVersion == "" {
			return fmt.Errorf("surface %s needs gs_version", e.Surface)
		}
		if !versionRe.MatchString(e.GSVersion) {
			return fmt.Errorf("gs_version %q is not X.Y.Z", e.GSVersion)
		}
	case "":
		return errors.New("missing surface")
	default:
		return fmt.Errorf("surface %q is not web, cli, or both", e.Surface)
	}
	if e.Quiet && e.Highlight {
		return errors.New("quiet and highlight cannot both be set")
	}
	if (e.Link == "") != (e.LinkLabel == "") {
		return errors.New("link and link_label go together")
	}
	if e.Link != "" && !strings.HasPrefix(e.Link, "/") && !strings.HasPrefix(e.Link, "https://") {
		return fmt.Errorf("link %q must be a site path or an https URL", e.Link)
	}
	for field, text := range map[string]string{
		"title": e.Title, "summary": e.Summary, "link_label": e.LinkLabel, "body": e.Body,
	} {
		if err := checkDashes(text); err != nil {
			return fmt.Errorf("%s: %w", field, err)
		}
	}
	return nil
}

// checkDashes rejects em dashes anywhere, and en dashes anywhere but between
// two digits (a range like 1–3). User-facing copy reads better without them.
func checkDashes(s string) error {
	if strings.ContainsRune(s, '—') {
		return errors.New("contains an em dash; reword or use a plain hyphen")
	}
	runes := []rune(s)
	for i, r := range runes {
		if r != '–' {
			continue
		}
		if i > 0 && i < len(runes)-1 && isDigit(runes[i-1]) && isDigit(runes[i+1]) {
			continue
		}
		return errors.New("contains an en dash used as a dash; reword or use a plain hyphen")
	}
	return nil
}

func isDigit(r rune) bool { return r >= '0' && r <= '9' }

// splitFrontmatter splits raw into its "key: value" frontmatter and the body
// after it. The block must open the file.
func splitFrontmatter(raw string) (map[string]string, string, error) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	rest, ok := strings.CutPrefix(raw, "---\n")
	if !ok {
		return nil, "", errors.New("missing frontmatter: the file must start with ---")
	}
	block, body, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		if block, ok = strings.CutSuffix(rest, "\n---"); !ok {
			return nil, "", errors.New("frontmatter is not closed with ---")
		}
		body = ""
	}
	meta := map[string]string{}
	for i, line := range strings.Split(block, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return nil, "", fmt.Errorf("frontmatter line %d is not key: value", i+1)
		}
		if _, dup := meta[key]; dup {
			return nil, "", fmt.Errorf("frontmatter key %q appears twice", key)
		}
		meta[key] = unquote(strings.TrimSpace(value))
	}
	return meta, body, nil
}

// unquote strips one pair of matching surrounding quotes, so a value may be
// quoted when it starts with a character that would read oddly bare.
func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

// Unread reports whether e counts as new for a viewer who last opened the
// changelog at seen. A quiet entry never does.
func (e Entry) Unread(seen time.Time) bool { return !e.Quiet && e.Date.After(seen) }

// UnreadCount is how many of entries are unread as of seen.
func UnreadCount(entries []Entry, seen time.Time) int {
	n := 0
	for _, e := range entries {
		if e.Unread(seen) {
			n++
		}
	}
	return n
}

// LatestHighlight is the newest entry marked highlight, if any.
func LatestHighlight(entries []Entry) (Entry, bool) {
	for _, e := range entries {
		if e.Highlight {
			return e, true
		}
	}
	return Entry{}, false
}

// LatestGSVersion is the gs release of the newest entry that ships in one
// (entries newest first, as All returns them), or "" when none does.
func LatestGSVersion(entries []Entry) string {
	for _, e := range entries {
		if e.CLI() && e.GSVersion != "" {
			return e.GSVersion
		}
	}
	return ""
}
