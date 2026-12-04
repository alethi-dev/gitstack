package issues

import (
	"context"
	"errors"
	"io"
	"path"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Issue templates: Markdown files in .gitstack/issue_templates/ on the
// repo's default branch, each the text a new issue starts with under a
// front matter block:
//
//	---
//	name: Bug report
//	about: Something is broken
//	title: "Bug: "
//	labels: bug, triage
//	---
//	**Steps**
//
// name is what the form's chooser shows (the file's name when it has
// none), about a line under it, title the prefix the issue's title starts
// with, and labels the labels it gets: "a, b", "[a, b]" or a YAML list.

// TemplatesDir is where a repo keeps its issue templates.
const TemplatesDir = ".gitstack/issue_templates"

// templatesMax caps the templates read, and templateMaxBytes a template.
const (
	templatesMax     = 20
	templateMaxBytes = 64 << 10
)

// Template is one issue template.
type Template struct {
	// Slug is the file's name without ".md", how a template is picked
	// (?template=bug_report, gs issue create --template bug_report).
	Slug   string
	Name   string
	About  string
	Title  string
	Labels []string
	Body   string
}

// Templates is rec's issue templates on its default branch, by file name;
// none when it has none, an empty repo included.
func Templates(ctx context.Context, git gitserver.Reads, rec registry.Repo) ([]Template, error) {
	if git == nil {
		return nil, nil
	}
	rev, err := git.ResolveRev(ctx, rec.RepoID(), rec.BaseBranch())
	if errors.Is(err, gitserver.ErrUnknownRev) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	trees, err := git.ListTrees(ctx, gitserver.ListTreesRequest{Repo: rec.RepoID(), Commit: rev.SHA, Paths: []string{TemplatesDir}})
	if errors.Is(err, gitserver.ErrUnknownRev) {
		return nil, nil
	}
	if err != nil || len(trees) == 0 || trees[0].State != gitserver.TreeListed {
		return nil, err
	}
	var out []Template
	for _, e := range trees[0].Entries {
		if e.Kind != gitserver.EntryBlob || !strings.HasSuffix(strings.ToLower(e.Name), ".md") || len(out) >= templatesMax {
			continue
		}
		_, rc, err := git.OpenBlob(ctx, gitserver.BlobRequest{Repo: rec.RepoID(), Commit: rev.SHA,
			Path: path.Join(TemplatesDir, e.Name), MaxBytes: templateMaxBytes})
		if err != nil {
			continue // too large, or gone: the others still show
		}
		raw, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			continue
		}
		out = append(out, ParseTemplate(strings.TrimSuffix(e.Name, path.Ext(e.Name)), string(raw)))
	}
	slices.SortFunc(out, func(a, b Template) int { return strings.Compare(a.Slug, b.Slug) })
	return out, nil
}

// FindTemplate is the template among ts that name picks, by its slug or
// its name, ignoring case.
func FindTemplate(ts []Template, name string) (Template, bool) {
	name = strings.TrimSpace(name)
	for _, t := range ts {
		if strings.EqualFold(t.Slug, name) || strings.EqualFold(t.Name, name) {
			return t, true
		}
	}
	return Template{}, false
}

// ParseTemplate reads one template file named slug.
func ParseTemplate(slug, raw string) Template {
	t := Template{Slug: slug, Name: slug}
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	body := raw
	if rest, ok := strings.CutPrefix(raw, "---\n"); ok {
		if front, after, ok := strings.Cut(rest, "\n---"); ok {
			body = strings.TrimPrefix(after, "\n")
			if i := strings.IndexByte(body, '\n'); i >= 0 && strings.TrimSpace(body[:i]) == "" {
				body = body[i+1:]
			}
			t.readFront(front)
		}
	}
	t.Body = strings.TrimLeft(body, "\n")
	return t
}

// readFront fills t from its front matter's key: value lines.
func (t *Template) readFront(front string) {
	var listKey string
	for _, line := range strings.Split(front, "\n") {
		trimmed := strings.TrimSpace(line)
		if item, ok := strings.CutPrefix(trimmed, "- "); ok && listKey == "labels" {
			t.Labels = appendLabels(t.Labels, unquote(item))
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key, value = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
		listKey = key
		switch key {
		case "name":
			if v := unquote(value); v != "" {
				t.Name = v
			}
		case "about", "description":
			t.About = unquote(value)
		case "title":
			t.Title = unquote(value)
		case "labels":
			value = strings.TrimSuffix(strings.TrimPrefix(value, "["), "]")
			for _, l := range strings.Split(value, ",") {
				t.Labels = appendLabels(t.Labels, unquote(strings.TrimSpace(l)))
			}
		}
	}
}

func appendLabels(labels []string, l string) []string {
	if l == "" || slices.ContainsFunc(labels, func(x string) bool { return strings.EqualFold(x, l) }) {
		return labels
	}
	return append(labels, l)
}

// unquote drops a YAML scalar's quotes, keeping the spaces inside them
// (a title prefix "Bug: " keeps its space).
func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

// TitleWith is title under t's prefix: the prefix in front, unless the
// title starts with it already.
func (t Template) TitleWith(title string) string {
	p := t.Title
	if strings.TrimSpace(p) == "" || strings.HasPrefix(strings.ToLower(title), strings.ToLower(strings.TrimSpace(p))) {
		return title
	}
	return p + title
}
