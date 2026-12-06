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

// Without a policy.star the section shows the defaults; with one it links
// to the script. Neither renders a control.
func TestRepoPolicySectionReadOnly(t *testing.T) {
	def := renderRepoPolicySection(t, RepoSettingsPolicy{Branch: "main"})
	for _, want := range []string{"so the defaults apply", "data-policy-lgtms", "None needed", "data-policy-checks", "Can land without approval"} {
		if !strings.Contains(def, want) {
			t.Errorf("default section missing %q", want)
		}
	}
	if strings.Contains(def, "data-policy-script") || strings.Contains(def, "data-policy-file-link") {
		t.Error("default section links a policy file")
	}

	script := renderRepoPolicySection(t, RepoSettingsPolicy{Branch: "main", RequireFixes: true,
		ScriptFileURL: "/a/b/blob/main/.gitstack/policy.star", PolicyFileURL: "/a/b/blob/main/.gitstack/policy.toml"})
	doc := htmltest.Parse(t, script)
	doc.Assert(
		`[data-policy-script] a[href="/a/b/blob/main/.gitstack/policy.star"]`,
		`[data-policy-file-link][href="/a/b/blob/main/.gitstack/policy.toml"]`,
	)
	if strings.Contains(script, "data-policy-lgtms") || !strings.Contains(script, "A stack lands only once it names one") {
		t.Error("script section shows the default rows or drops the linked-issue row")
	}
	for _, out := range []string{def, script} {
		if strings.Contains(out, "<form") || strings.Contains(out, "<select") || strings.Contains(out, "<input") {
			t.Error("policy section renders controls")
		}
		if strings.Contains(out, "<script") || strings.ContainsRune(out, '—') {
			t.Error("policy section carries a script or an em dash")
		}
	}
}

// An invalid policy names the file at fault.
func TestRepoPolicySectionInvalid(t *testing.T) {
	got := renderRepoPolicySection(t, RepoSettingsPolicy{Branch: "main", Invalid: "approvals.min_lgtms is retired", InvalidFile: ".gitstack/policy.toml"})
	if !strings.Contains(got, "data-policy-invalid") || !strings.Contains(got, ".gitstack/policy.toml is invalid: ") {
		t.Errorf("invalid section = %s", got)
	}
}
