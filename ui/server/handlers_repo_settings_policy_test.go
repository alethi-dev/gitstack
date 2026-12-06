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

// Without a policy.star the section shows the defaults, read only.
func TestRepoSettingsPolicySectionDefaults(t *testing.T) {
	t.Parallel()
	html := policySettingsPage(t, nil, nil)
	sec := policySection(t, html)
	for _, want := range []string{"None needed", "Can land without approval", "data-policy-checks"} {
		if !strings.Contains(sec, want) {
			t.Errorf("default policy section missing %q", want)
		}
	}
	if text := htmltest.Parse(t, sec).Text(); !strings.Contains(text, "There is no .gitstack/policy.star on main, so the defaults apply.") {
		t.Errorf("default policy section does not say the defaults apply: %q", text)
	}
	if strings.Contains(sec, "data-policy-invalid") || strings.Contains(sec, "<form") || strings.Contains(sec, "<input") {
		t.Error("default policy section shows a warning or a control")
	}
	if !strings.Contains(html, "Defaults") {
		t.Error("rail does not say the defaults apply")
	}
}

func TestRepoSettingsPolicySectionInvalid(t *testing.T) {
	t.Parallel()
	html := policySettingsPage(t, map[string]string{".gitstack/policy.toml": "[approvals]\nmin_lgtms = 2\n"}, nil)
	for _, want := range []string{"data-policy-invalid", "approvals.min_lgtms is retired; write lgtms(n) in .gitstack/policy.star", "only repo owners can land", "policy.toml is invalid"} {
		if !strings.Contains(html, want) {
			t.Errorf("invalid policy section missing %q", want)
		}
	}
}

// A checks.toml makes the policy invalid, named as the file at fault.
func TestRepoSettingsPolicySectionChecksToml(t *testing.T) {
	t.Parallel()
	html := policySettingsPage(t, map[string]string{".gitstack/checks.toml": "required = [\"build\"]\n"}, nil)
	sec := policySection(t, html)
	if !strings.Contains(sec, "data-policy-invalid") || !strings.Contains(sec, ".gitstack/checks.toml is invalid: ") || !strings.Contains(sec, "move its checks into check()") {
		t.Errorf("checks.toml not named:\n%s", sec)
	}
}

// Without a policy.star, the GitHub section offers one requiring the
// checks GitHub does.
func TestRepoSettingsGitHubSnippetIsPolicyStar(t *testing.T) {
	t.Parallel()
	bp := githubapp.BranchProtection{Branch: "main", Rules: []githubapp.ProtectionRule{
		{Kind: "required_status_checks", Source: "branch protection", Blocks: true, Checks: []string{"build"}},
	}}
	html := policySettingsPage(t, map[string]string{".gitstack/policy.toml": "[prune]\nkeep = [\"staging\"]\n"}, &bp)
	for _, want := range []string{"data-github-checks-script-snippet", "def review(r):", "check(&#34;build&#34;)"} {
		if !strings.Contains(html, want) {
			t.Errorf("GitHub snippet missing %q", want)
		}
	}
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

// With a policy.star on main, the section links to it in place of the
// default rows, and the rail says the rules come from it.
func TestRepoSettingsPolicySectionScript(t *testing.T) {
	t.Parallel()
	html := policySettingsPage(t, map[string]string{
		".gitstack/policy.star": "def review(r):\n    return [lgtms(1)]\n",
		".gitstack/policy.toml": "[issues]\nrequire_fixes = true\n",
	}, nil)
	sec := policySection(t, html)
	for _, want := range []string{"data-policy-script", `href="/rowan/widgets/blob/main/.gitstack/policy.star"`, "data-policy-file-link", "A stack lands only once it names one"} {
		if !strings.Contains(sec, want) {
			t.Errorf("policy section missing %q", want)
		}
	}
	if strings.Contains(sec, "data-policy-lgtms") || strings.Contains(sec, "<form") {
		t.Error("policy section beside a script shows the default rows or a form")
	}
	if !strings.Contains(html, "Rules in policy.star") {
		t.Error("rail does not name policy.star")
	}
	if strings.ContainsRune(html, '—') {
		t.Error("em dash on the settings page")
	}
}

// The retired form is gone: a POST to it finds no route.
func TestRepoSettingsPolicyFormRetired(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)
	if code, _ := f.postHTML(t, "rowan", "/rowan/widgets/settings/policy", url.Values{"min_lgtms": {"2"}}); code == http.StatusNoContent || f.gitAt("refs/heads/settings/policy", ".gitstack/policy.toml") != "" {
		t.Fatalf("POST to the retired form = %d; want no proposal", code)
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
