package views

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
)

func renderRepoPolicySection(t *testing.T, p RepoSettingsPolicy) string {
	t.Helper()
	var buf bytes.Buffer
	if err := repoPolicySection(RepoSettingsData{Policy: &p}).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	return buf.String()
}

// With a policy.star the section shows it as code and links to it; it
// renders no control and no summary of the rules.
func TestRepoPolicySectionScriptReadOnly(t *testing.T) {
	script := renderRepoPolicySection(t, RepoSettingsPolicy{Branch: "main", RequireFixes: true,
		ScriptFileURL: "/a/b/blob/main/.gitstack/policy.star", PolicyFileURL: "/a/b/blob/main/.gitstack/policy.toml",
		ScriptLines: []string{`<span class="k">def</span> review(r):`, "    return []"}})
	doc := htmltest.Parse(t, script)
	doc.Assert(
		`[data-policy-script] a[href="/a/b/blob/main/.gitstack/policy.star"]`,
		`[data-policy-file-link][href="/a/b/blob/main/.gitstack/policy.toml"]`,
		`[data-policy-code] span.k`,
	)
	if got := doc.Count(`[data-policy-code] tr`); got != 2 {
		t.Errorf("code lines = %d", got)
	}
	if strings.Contains(script, "data-policy-lgtms") || !strings.Contains(script, "A stack lands only once it names one") {
		t.Error("script section shows a summary or drops the linked-issue row")
	}
	if strings.Contains(script, "<form") || strings.Contains(script, "<input") || strings.Contains(script, "<script") || strings.ContainsRune(script, '—') {
		t.Error("script section renders a control, a script or an em dash")
	}
}

// Without one, the section offers the starters: the picked one's script
// shows, the others wait hidden, and the no-builder warning links to
// Builders.
func TestRepoPolicySectionStarters(t *testing.T) {
	out := renderRepoPolicySection(t, RepoSettingsPolicy{Branch: "main", StarterAction: "/a/b/settings/policy/starter",
		StarterNoBuilder: true, StarterBuildersURL: "#builders",
		Starters: []RepoPolicyStarter{{Key: "solo", Label: "Solo", Sub: "Checks only", Lines: []string{"# Solo"}},
			{Key: "team", Label: "Team", Sub: "One LGTM and checks", Lines: []string{"# Team"}, Picked: true}}})
	doc := htmltest.Parse(t, out)
	doc.Assert(`form[action="/a/b/settings/policy/starter"] input[name="starter"][value="team"][checked]`,
		`[data-policy-starter-preview="solo"][hidden]`, `[data-policy-starter-preview="team"]:not([hidden])`,
		`[data-policy-starter-no-builder] a[href="#builders"]`, `[data-policy-starter-open]`)
	doc.AssertNone(`[data-policy-script]`, `[data-policy-opened]`, `[data-policy-starter-error]`)
	if strings.Contains(out, "<script") || strings.ContainsRune(out, '—') {
		t.Error("starters carry a script or an em dash")
	}
}

// An invalid policy names the file at fault.
func TestRepoPolicySectionInvalid(t *testing.T) {
	got := renderRepoPolicySection(t, RepoSettingsPolicy{Branch: "main", Invalid: "approvals.min_lgtms is retired", InvalidFile: ".gitstack/policy.toml"})
	if !strings.Contains(got, "data-policy-invalid") || !strings.Contains(got, ".gitstack/policy.toml is invalid: ") {
		t.Errorf("invalid section = %s", got)
	}
}
