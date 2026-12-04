package issues_test

import (
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/issues"
)

func TestParseTemplate(t *testing.T) {
	got := issues.ParseTemplate("bug_report", "---\nname: Bug report\nabout: Something is broken\ntitle: \"Bug: \"\nlabels: bug, triage\n---\n\n**Steps**\n1. Do it\n")
	if got.Slug != "bug_report" || got.Name != "Bug report" || got.About != "Something is broken" || got.Title != "Bug: " ||
		!slices.Equal(got.Labels, []string{"bug", "triage"}) || got.Body != "**Steps**\n1. Do it\n" {
		t.Fatalf("parsed %+v", got)
	}
	list := issues.ParseTemplate("feature", "---\r\nname: 'Feature request'\r\nlabels:\r\n  - feature\r\n  - \"needs design\"\r\n---\r\nWhat should it do?")
	if list.Name != "Feature request" || !slices.Equal(list.Labels, []string{"feature", "needs design"}) || list.Body != "What should it do?" {
		t.Fatalf("parsed %+v", list)
	}
	bracket := issues.ParseTemplate("x", "---\nlabels: [a, \"b\", a]\n---\n")
	if !slices.Equal(bracket.Labels, []string{"a", "b"}) || bracket.Name != "x" {
		t.Fatalf("parsed %+v", bracket)
	}
	plain := issues.ParseTemplate("plain", "No front matter here.\n")
	if plain.Name != "plain" || plain.Body != "No front matter here.\n" {
		t.Fatalf("parsed %+v", plain)
	}
	if got := got.TitleWith("Refunds are off"); got != "Bug: Refunds are off" {
		t.Errorf("TitleWith = %q", got)
	}
	if got := got.TitleWith("bug: already"); got != "bug: already" {
		t.Errorf("TitleWith kept = %q", got)
	}
	if tpl, ok := issues.FindTemplate([]issues.Template{got, list}, "feature request"); !ok || tpl.Slug != "feature" {
		t.Errorf("FindTemplate by name = %+v %v", tpl, ok)
	}
}
