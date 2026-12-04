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

// A policy the viewer can't edit keeps the read-only rows; an editable one
// is a form prefilled from Form, with the rules in force as help text.
func TestRepoPolicySectionReadOnlyVsEditable(t *testing.T) {
	p := RepoSettingsPolicy{Branch: "main", MinLGTMs: 1, OwnersBypass: true, ChecksEnabled: true, Checks: []string{"build"}, ChecksFile: ".gitstack/checks.toml"}
	ro := renderRepoPolicySection(t, p)
	for _, want := range []string{"data-policy-lgtms", "1 from a writer or owner other than the author", "build (from .gitstack/checks.toml)"} {
		if !strings.Contains(ro, want) {
			t.Errorf("read-only section missing %q", want)
		}
	}
	if strings.Contains(ro, "<form") || strings.Contains(ro, "<select") || strings.Contains(ro, "<input") {
		t.Error("read-only section renders controls")
	}

	p.Editable, p.Action = true, "/a/b/settings/policy"
	p.PendingReviewID, p.PendingReviewURL = "R9", "/a/b/reviews/R9"
	p.Form = RepoSettingsPolicyForm{MinLGTMs: 3, RequireRequestedReviewers: true, ChecksEnabled: true, Checks: []string{"build", "lint"}}
	ed := renderRepoPolicySection(t, p)
	form := htmltest.Parse(t, ed).One(`[hx-post="/a/b/settings/policy"]`)
	form.Assert(
		`select option[value="3"][selected]`,
		`input[name="require_requested_reviewers"][value="on"][checked]`,
		`input[value="build, lint"]`,
		// Owners bypass is off in the pending form.
		`input[name="owners_bypass"][value="on"]:not([checked])`,
	)
	for _, want := range []string{
		"In force: 1 from a writer or owner other than the author",
		"In force: Can land without approval",
		"A landing policy change is waiting in",
		"Saving updates R9 on",
	} {
		if !strings.Contains(ed, want) {
			t.Errorf("editable section missing %q", want)
		}
	}
	if strings.Contains(ed, "<script") || strings.ContainsRune(ed, '—') {
		t.Error("policy section carries a script or an em dash")
	}
}

// Path rules are not on the form; the section says they exist and where to
// edit them.
func TestRepoPolicySectionPathRules(t *testing.T) {
	p := RepoSettingsPolicy{Branch: "main", MinLGTMs: 1, OwnersBypass: true, PolicyFileURL: "/a/b/blob/main/.gitstack/policy.toml"}
	if got := renderRepoPolicySection(t, p); strings.Contains(got, "data-policy-path-rules") {
		t.Error("path rules line without rules")
	}
	for n, want := range map[int]string{1: "1 path rule sets the LGTMs for matching files; edit them in policy.toml.", 3: "3 path rules set the LGTMs"} {
		p.PathRules = n
		if got := renderRepoPolicySection(t, p); !strings.Contains(got, "data-policy-path-rules") || !strings.Contains(got, want) {
			t.Errorf("%d rules: section missing %q", n, want)
		}
	}
}
