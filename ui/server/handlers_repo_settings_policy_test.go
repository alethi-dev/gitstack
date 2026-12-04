package server_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// commitOnMain commits files (path to body) on top of the bare repo's main.
func commitOnMain(t *testing.T, bare string, files map[string]string) {
	t.Helper()
	work := filepath.Join(t.TempDir(), "work")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("", "clone", "-q", bare, work)
	run(work, "config", "user.name", "Test")
	run(work, "config", "user.email", "test@example.com")
	for path, body := range files {
		p := filepath.Join(work, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		run(work, "add", "-f", path)
	}
	run(work, "commit", "-q", "-m", "policy")
	run(work, "push", "-q", "origin", "HEAD:main")
}

func policySettingsPage(t *testing.T, files map[string]string, bp *githubapp.BranchProtection) string {
	t.Helper()
	f := newRepoSettingsFixtureWithOptions(t, func(opts *uiserver.Options) {
		if bp != nil {
			opts.GitHubAppProvider = fixedProtection{bp: *bp}
		}
	})
	if bp != nil {
		if err := f.opts.Repos.SetGitHubLink(context.Background(), "rowan", "widgets", registry.GitHubLink{
			Owner: "rowan", Repo: "widgets-gh", InstallationID: 1, MirrorEnabled: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if len(files) > 0 {
		commitOnMain(t, f.bare, files)
	}
	resp := f.get(t, "rowan", "/rowan/widgets/settings")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return string(body)
}

func TestRepoSettingsPolicySectionDefaults(t *testing.T) {
	t.Parallel()
	html := policySettingsPage(t, nil, nil)
	for _, want := range []string{
		`id="policy"`,
		"None needed: a writer can land their own review",
		"Not required to approve",
		"Can land without approval",
		"0 LGTMs, no checks",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("default policy section missing %q", want)
		}
	}
	if text := htmltest.Parse(t, html).Text(); !strings.Contains(text, "No .gitstack/policy.toml yet") {
		t.Errorf("default policy section does not say the file is missing: %q", text)
	}
	if strings.Contains(html, "data-policy-invalid") || strings.Contains(html, "data-policy-checks-toml-ignored") {
		t.Error("default policy section shows a warning")
	}
}

func TestRepoSettingsPolicySectionReadsPolicyToml(t *testing.T) {
	t.Parallel()
	html := policySettingsPage(t, map[string]string{
		".gitstack/policy.toml": "[checks]\nenabled = true\nrequired = [\"lint\", \"build-and-test\"]\n\n[approvals]\nmin_lgtms = 2\nrequire_requested_reviewers = true\nowners_bypass = false\n",
		".gitstack/checks.toml": "enabled = true\nrequired = [\"old\"]\n",
	}, nil)
	for _, want := range []string{
		"2 from writers or owners other than the author",
		"Every requested writer or owner must approve",
		"Need the same approvals as everyone",
		"build-and-test, lint (from .gitstack/policy.toml)",
		"data-policy-checks-toml-ignored",
		"is ignored: the",
		"Site admins can always land",
		"data-policy-file-link",
		"2 LGTMs, 2 checks",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("policy section missing %q", want)
		}
	}
	if strings.ContainsRune(html, '—') {
		t.Error("em dash on the settings page")
	}
}

func TestRepoSettingsPolicySectionInvalid(t *testing.T) {
	t.Parallel()
	html := policySettingsPage(t, map[string]string{".gitstack/policy.toml": "[approvals]\nmin_lgtm = 2\n"}, nil)
	for _, want := range []string{"data-policy-invalid", "unknown key approvals.min_lgtm", "only repo owners can land", "policy.toml is invalid"} {
		if !strings.Contains(html, want) {
			t.Errorf("invalid policy section missing %q", want)
		}
	}
}

// With a policy.toml already on main, the GitHub section offers a [checks]
// table to add to it rather than a new file.
func TestRepoSettingsGitHubSnippetIsPolicyChecksTable(t *testing.T) {
	t.Parallel()
	bp := githubapp.BranchProtection{Branch: "main", Rules: []githubapp.ProtectionRule{
		{Kind: "required_status_checks", Source: "branch protection", Blocks: true, Checks: []string{"build"}},
	}}
	html := policySettingsPage(t, map[string]string{".gitstack/policy.toml": "[approvals]\nmin_lgtms = 1\n"}, &bp)
	for _, want := range []string{"data-github-checks-toml", "put this", "[checks]\nenabled = true\nrequired = [\n  &#34;build&#34;,\n]"} {
		if !strings.Contains(html, want) {
			t.Errorf("GitHub snippet missing %q", want)
		}
	}
}

// settingsHTML is the settings page as handle sees it at path.
func (f *repoSettingsFixture) settingsHTML(t *testing.T, handle, path string) string {
	t.Helper()
	resp := f.get(t, handle, path)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d", path, resp.StatusCode)
	}
	return string(body)
}

// gitAt reads rev:path from the fixture repo, "" when it does not exist.
func (f *repoSettingsFixture) gitAt(rev, path string) string {
	out, err := exec.Command("git", "--git-dir", f.bare, "cat-file", "-p", rev+":"+path).Output()
	if err != nil {
		return ""
	}
	return string(out)
}

// policySection cuts the Landing policy section out of a settings page.
func policySection(t *testing.T, html string) string {
	t.Helper()
	start := strings.Index(html, `<section id="policy"`)
	if start < 0 {
		t.Fatal("no Landing policy section")
	}
	end := strings.Index(html[start:], "</section>")
	return html[start : start+end]
}

func TestRepoSettingsPolicyFormForManagers(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)
	for _, handle := range []string{"rowan", "casey", "root"} {
		sec := policySection(t, f.settingsHTML(t, handle, "/rowan/widgets/settings"))
		for _, want := range []string{
			`data-policy-form`,
			`hx-post="/rowan/widgets/settings/policy"`,
			`<option value="0" selected>0</option>`,
			`<option value="10">10</option>`,
			`name="require_requested_reviewers"`,
			`name="owners_bypass" value="on" checked`,
			`name="checks_enabled"`,
			`name="checks_required"`,
			"None needed: a writer can land their own review",
			"Saving opens a review on",
			"Propose change",
		} {
			if !strings.Contains(sec, want) {
				t.Errorf("%s: policy form missing %q", handle, want)
			}
		}
		if strings.Contains(sec, "<script") || strings.ContainsRune(sec, '—') || strings.Contains(sec, "data-pending-policy-review") {
			t.Errorf("%s: policy section has a script, an em dash, or a pending banner", handle)
		}
	}
	// Anyone else never sees the page, so never the form.
	for _, handle := range []string{"remy", "drew"} {
		resp := f.get(t, handle, "/rowan/widgets/settings")
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s GET settings = %d; want 404", handle, resp.StatusCode)
		}
	}
}

// A save opens a review on settings/policy and never touches main; the
// page then shows the proposal, and a second save updates the same review.
func TestRepoSettingsPolicyProposes(t *testing.T) {
	t.Parallel()
	var audited []string
	f := newRepoSettingsFixtureWithOptions(t, func(o *uiserver.Options) {
		o.Audit = func(_ context.Context, _, action, _, _ string, args map[string]any) {
			audited = append(audited, action+" "+args["review_id"].(string))
		}
	})
	mainBefore := f.gitAt("refs/heads/main", ".gitstack/owners.toml")

	target := f.post(t, "rowan", "/rowan/widgets/settings/policy", url.Values{
		"min_lgtms": {"2"}, "owners_bypass": {"on"}, "checks_required": {""},
	})
	if target != "/rowan/widgets/settings?proposed=R1&section=policy#policy" {
		t.Fatalf("redirect = %q", target)
	}
	body := f.gitAt("refs/heads/settings/policy", ".gitstack/policy.toml")
	if !strings.Contains(body, "min_lgtms = 2") || strings.Contains(body, "[checks]") {
		t.Fatalf("proposed policy.toml:\n%s", body)
	}
	if f.gitAt("refs/heads/main", ".gitstack/policy.toml") != "" || f.gitAt("refs/heads/main", ".gitstack/owners.toml") != mainBefore {
		t.Fatal("the save wrote main")
	}
	if len(audited) != 1 || audited[0] != "repo.policy.propose R1" {
		t.Fatalf("audit = %v", audited)
	}

	// Right after the save: the notice, no pending banner, and the Access
	// section keeps quiet.
	html := f.settingsHTML(t, "rowan", "/rowan/widgets/settings?proposed=R1&section=policy")
	sec := policySection(t, html)
	if !strings.Contains(sec, "data-policy-notice") || !strings.Contains(sec, "Landing policy change proposed as") || strings.Contains(sec, "data-pending-policy-review") {
		t.Errorf("policy section after save:\n%s", sec)
	}
	if strings.Contains(html, "data-repo-settings-notice") {
		t.Error("the Access section claims the policy proposal")
	}

	// Later: the banner links the review, the form is prefilled from it,
	// and the rules in force stay visible.
	sec = policySection(t, f.settingsHTML(t, "rowan", "/rowan/widgets/settings"))
	for _, want := range []string{
		"data-pending-policy-review",
		"A landing policy change is waiting in",
		`href="/rowan/widgets/reviews/R1"`,
		`<option value="2" selected>2</option>`,
		"In force: None needed: a writer can land their own review",
		"Saving updates R1 on",
	} {
		if !strings.Contains(sec, want) {
			t.Errorf("pending policy section missing %q", want)
		}
	}
	if html := f.settingsHTML(t, "rowan", "/rowan/widgets/settings"); !strings.Contains(html, "0 LGTMs, no checks, 1 change pending") {
		t.Error("rail does not say a policy change is pending")
	}

	// A second save updates R1.
	target = f.post(t, "rowan", "/rowan/widgets/settings/policy", url.Values{
		"min_lgtms": {"2"}, "owners_bypass": {"on"}, "checks_enabled": {"on"}, "checks_required": {"lint, build"},
	})
	if target != "/rowan/widgets/settings?proposed=R1&section=policy#policy" {
		t.Fatalf("second redirect = %q", target)
	}
	body = f.gitAt("refs/heads/settings/policy", ".gitstack/policy.toml")
	if !strings.Contains(body, "min_lgtms = 2") || !strings.Contains(body, `required = ["build", "lint"]`) {
		t.Fatalf("updated policy.toml:\n%s", body)
	}
	sec = policySection(t, f.settingsHTML(t, "rowan", "/rowan/widgets/settings"))
	if !strings.Contains(sec, `value="build, lint"`) || !strings.Contains(sec, `name="checks_enabled" value="on" checked`) {
		t.Errorf("form not prefilled from the updated proposal:\n%s", sec)
	}
}

func TestRepoSettingsPolicyRefusals(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)
	// The defaults again: nothing to propose.
	target := f.post(t, "rowan", "/rowan/widgets/settings/policy", url.Values{"min_lgtms": {"0"}, "owners_bypass": {"on"}})
	if target != "/rowan/widgets/settings?err=no_change&section=policy#policy" {
		t.Fatalf("no-op redirect = %q", target)
	}
	if f.gitAt("refs/heads/settings/policy", ".gitstack/policy.toml") != "" {
		t.Fatal("a no-op created the proposal branch")
	}
	html := f.settingsHTML(t, "rowan", "/rowan/widgets/settings?err=no_change&section=policy")
	if sec := policySection(t, html); !strings.Contains(sec, "data-policy-error") || !strings.Contains(sec, "Nothing changed") {
		t.Errorf("no-op error missing from the policy section:\n%s", sec)
	}
	if strings.Contains(html, "data-repo-add-error") {
		t.Error("the policy error shows up in the Access section")
	}

	for _, n := range []string{"11", "-1", "two", ""} {
		if target := f.post(t, "rowan", "/rowan/widgets/settings/policy", url.Values{"min_lgtms": {n}}); target != "/rowan/widgets/settings?err=bad_form&section=policy#policy" {
			t.Errorf("min_lgtms %q redirect = %q", n, target)
		}
	}

	// Non-managers get the page's 404 and nothing is proposed.
	for _, handle := range []string{"remy", "drew"} {
		req, _ := http.NewRequest(http.MethodPost, f.base+"/rowan/widgets/settings/policy",
			strings.NewReader(url.Values{"min_lgtms": {"3"}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: f.sids[handle]})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s POST policy = %d; want 404", handle, resp.StatusCode)
		}
	}
	if f.gitAt("refs/heads/settings/policy", ".gitstack/policy.toml") != "" {
		t.Fatal("a refused save created the proposal branch")
	}
}

// Saving from a broken policy.toml replaces it with the form's rules.
func TestRepoSettingsPolicyFixesInvalidFile(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)
	commitOnMain(t, f.bare, map[string]string{".gitstack/policy.toml": "[approvals]\nmin_lgtm = 2\n"})
	sec := policySection(t, f.settingsHTML(t, "rowan", "/rowan/widgets/settings"))
	if !strings.Contains(sec, "data-policy-invalid") || !strings.Contains(sec, "data-policy-form") {
		t.Fatalf("invalid file section:\n%s", sec)
	}
	f.post(t, "rowan", "/rowan/widgets/settings/policy", url.Values{"min_lgtms": {"0"}, "owners_bypass": {"on"}})
	if body := f.gitAt("refs/heads/settings/policy", ".gitstack/policy.toml"); !strings.Contains(body, "min_lgtms = 0") || strings.Contains(body, "min_lgtm =") {
		t.Fatalf("fixed policy.toml:\n%s", body)
	}
}

// With a policy.star on main, the section says approvals and required
// checks come from it, the form shows only the rules policy.toml keeps,
// and a save writes none of the rules the script decides.
func TestRepoSettingsPolicyBesideScript(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)
	commitOnMain(t, f.bare, map[string]string{
		".gitstack/policy.star": "def review(r):\n    return [lgtms(1), check(\"build\")]\n",
		".gitstack/policy.toml": "[approvals]\nowners_bypass = false\n",
	})
	html := f.settingsHTML(t, "rowan", "/rowan/widgets/settings")
	sec := policySection(t, html)
	for _, want := range []string{
		"data-policy-script",
		`href="/rowan/widgets/blob/main/.gitstack/policy.star"`,
		"Approvals and required checks come from",
		`name="owners_bypass"`,
		`name="require_fixes"`,
	} {
		if !strings.Contains(sec, want) {
			t.Errorf("policy section beside a script missing %q", want)
		}
	}
	for _, field := range []string{`name="min_lgtms"`, `name="require_requested_reviewers"`, `name="checks_enabled"`, `name="checks_required"`, "data-policy-lgtms", "data-policy-checks"} {
		if strings.Contains(sec, field) {
			t.Errorf("policy section beside a script shows %q", field)
		}
	}
	if !strings.Contains(html, "Rules in policy.star") {
		t.Error("rail does not say the rules are in policy.star")
	}

	// A rule the script decides is refused by the server, form or not.
	target := f.post(t, "rowan", "/rowan/widgets/settings/policy", url.Values{"min_lgtms": {"2"}, "owners_bypass": {"on"}})
	if target != "/rowan/widgets/settings?err=script_rules&section=policy#policy" {
		t.Fatalf("min_lgtms beside a script redirect = %q", target)
	}
	if f.gitAt("refs/heads/settings/policy", ".gitstack/policy.toml") != "" {
		t.Fatal("a refused save created the proposal branch")
	}
	if sec := policySection(t, f.settingsHTML(t, "rowan", "/rowan/widgets/settings?err=script_rules&section=policy")); !strings.Contains(sec, "come from .gitstack/policy.star") {
		t.Errorf("refusal message missing:\n%s", sec)
	}

	// What the form sends: owners_bypass and require_fixes.
	target = f.post(t, "rowan", "/rowan/widgets/settings/policy", url.Values{"owners_bypass": {"on"}, "require_fixes": {"on"}})
	if target != "/rowan/widgets/settings?proposed=R1&section=policy#policy" {
		t.Fatalf("redirect = %q", target)
	}
	body := f.gitAt("refs/heads/settings/policy", ".gitstack/policy.toml")
	if strings.Contains(body, "min_lgtms") || strings.Contains(body, "required =") ||
		!strings.Contains(body, "owners_bypass = true") || !strings.Contains(body, "require_fixes = true") {
		t.Fatalf("proposed policy.toml beside a script:\n%s", body)
	}
}

// A policy.star that does not compile is named as the file at fault.
func TestRepoSettingsPolicyBrokenScript(t *testing.T) {
	t.Parallel()
	html := policySettingsPage(t, map[string]string{".gitstack/policy.star": "def review(r):\n    return [lgtms(\n"}, nil)
	sec := policySection(t, html)
	if !strings.Contains(sec, "data-policy-invalid") || !strings.Contains(sec, ".gitstack/policy.star is invalid: </span>line 3") {
		t.Errorf("broken script not named:\n%s", sec)
	}
	if !strings.Contains(html, "policy.star is invalid") {
		t.Error("rail does not say policy.star is invalid")
	}
}
