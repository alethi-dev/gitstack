package views_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/views"
)

// Each tracker gets its prefixes, a visibility choice on a public repo and
// the default checkbox when it files issues; only the built-in one turns
// off, and a built-in one that is off turns on.
func TestRepoIssuesSection(t *testing.T) {
	t.Parallel()
	c := &views.RepoSettingsIssues{
		Action: "/acme/web/settings/issues", Public: true,
		Trackers: []views.RepoSettingsIssueTracker{
			{ID: "01GS", Kind: "gitstack", Label: "GitStack", Prefixes: "I", Example: "I12", Public: true, Default: true, CanDefault: true, Builtin: true,
				Labels: []views.RepoSettingsIssueLabel{{Chip: views.IssueLabel{Name: "bug", Tint: "--lh: 20; --lc: 0.14"}, Color: "#d73a4a"}}},
			{ID: "01GH", Kind: "github", Label: "GitHub", Prefixes: "#", Example: "#12", CanDefault: true},
		},
		Error: "# is the prefix of this repo's GitHub issues.", ErrorID: "01GS",
	}
	var buf bytes.Buffer
	if err := views.RepoIssuesSection(c).Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	doc := htmltest.Parse(t, buf.String())
	doc.Assert("form[data-issues-form=gitstack][hx-post='/acme/web/settings/issues/01GS'] input[name=prefixes][value=I]",
		"[data-issues-public=gitstack] option[value=true][selected]", "[data-issues-public=github] option[value=false][selected]",
		"[data-issues-tracker=gitstack] [data-issues-default]", "[data-issues-turn-off=gitstack]", "input[data-issues-make-default=gitstack][checked]")
	doc.AssertNone("[data-issues-turn-off=github]", "[data-issues-tracker=github] [data-issues-default]", "main .rounded-full")
	doc.AssertText("[data-issues-error=gitstack]", "# is the prefix of this repo's GitHub issues.")
	// GitStack's labels each get a color box that saves their color.
	doc.Assert("[data-issues-labels=gitstack] form[data-issues-label=bug][hx-post='/acme/web/settings/issues/01GS/labels'] input[name=name][value=bug]",
		"[data-issues-label=bug] input[type=color][name=color][value='#d73a4a']", "[data-issues-label=bug] .iss-tint")
	doc.AssertNone("[data-issues-labels=github]")

	c.Trackers, c.Error, c.Public = c.Trackers[1:], "", false
	c.Off = []views.RepoSettingsIssueOff{{Kind: "gitstack", Label: "GitStack"}}
	buf.Reset()
	if err := views.RepoIssuesSection(c).Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	doc = htmltest.Parse(t, buf.String())
	doc.Assert("[data-issues-on=gitstack]")
	doc.AssertNone("[data-issues-public]")
}
