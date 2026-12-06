package server_test

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// fixedProtection answers BranchProtection with bp; every other Provider
// method is the embedded (nil) one and must not be called.
type fixedProtection struct {
	githubapp.Provider
	bp githubapp.BranchProtection
}

func (p fixedProtection) BranchProtection(context.Context, registry.GitHubLink, string) (githubapp.BranchProtection, error) {
	return p.bp, nil
}

func settingsPage(t *testing.T, bp *githubapp.BranchProtection, link bool, mirrorErr string) string {
	t.Helper()
	f := newRepoSettingsFixtureWithOptions(t, func(opts *uiserver.Options) {
		if bp != nil {
			opts.GitHubAppProvider = fixedProtection{bp: *bp}
		}
	})
	if link {
		if err := f.opts.Repos.SetGitHubLink(context.Background(), "rowan", "widgets", registry.GitHubLink{
			Owner: "rowan", Repo: "widgets-gh", InstallationID: 1, MirrorEnabled: true,
		}); err != nil {
			t.Fatalf("SetGitHubLink: %v", err)
		}
	}
	if mirrorErr != "" {
		if err := f.opts.Repos.SetGitHubMirrorRefStatus(context.Background(), "rowan", "widgets", "refs/heads/main", "abc", "2026-09-26T00:00:00Z", mirrorErr); err != nil {
			t.Fatal(err)
		}
	}
	resp := f.get(t, "rowan", "/rowan/widgets/settings")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return string(body)
}

// A repo whose base branch GitHub protects gets a GitHub section naming the
// rules that refuse GitStack's pushes, the two fixes, and a policy.toml
// [checks] table carrying GitHub's required checks.
func TestRepoSettingsGitHubSectionWarnsOnBlockingRules(t *testing.T) {
	t.Parallel()
	bp := githubapp.BranchProtection{Branch: "main", Rules: []githubapp.ProtectionRule{
		{Kind: "required_status_checks", Source: "branch protection", Blocks: true, Checks: []string{"lint", "build"}},
		{Kind: "pull_request", Source: `ruleset "Protect main"`, Blocks: true, Bypassed: true},
		{Kind: "required_linear_history", Source: "branch protection"},
	}}
	html := settingsPage(t, &bp, true, "remote: error: GH006: Protected branch update failed for refs/heads/main.")
	for _, want := range []string{
		`id="github"`,
		`href="https://github.com/rowan/widgets-gh"`,
		`data-github-mirror-error`,
		"GitHub refused the last push of main because of the rules below.",
		`data-github-rule="blocks"`,
		"requires status checks to pass (lint, build)",
		`data-github-rule="bypassed"`,
		`data-github-rule="some"`,
		`data-github-fix`,
		`data-github-checks-toml`,
		"  &#34;build&#34;,\n  &#34;lint&#34;,",
		"[checks]\nenabled = true",
		"Pushes to GitHub failing",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("settings page missing %q", want)
		}
	}
	if text := htmltest.Parse(t, html).Text(); !strings.Contains(text, "commit this as .gitstack/policy.toml") {
		t.Errorf("settings page does not say where to commit the policy: %q", text)
	}
}

// Rules the app bypasses warn nothing; an unlinked repo has no section.
func TestRepoSettingsGitHubSectionQuietCases(t *testing.T) {
	t.Parallel()
	bypassed := githubapp.BranchProtection{Branch: "main", Rules: []githubapp.ProtectionRule{
		{Kind: "pull_request", Source: `ruleset "Protect main"`, Blocks: true, Bypassed: true},
	}}
	html := settingsPage(t, &bypassed, true, "")
	if !strings.Contains(html, `id="github"`) || strings.Contains(html, `data-github-fix`) {
		t.Errorf("bypassed rules: want the section without the fix callout")
	}
	if !strings.Contains(html, "Mirroring to rowan/widgets-gh") {
		t.Errorf("bypassed rules: rail should read healthy")
	}
	if html := settingsPage(t, nil, false, ""); strings.Contains(html, `id="github"`) {
		t.Errorf("unlinked repo rendered a GitHub section")
	}
}

// A private repo on a free GitHub plan: GitHub won't share its rules, so the
// section says so instead of claiming there are none.
func TestRepoSettingsGitHubSectionPlanHidesRules(t *testing.T) {
	t.Parallel()
	hidden := githubapp.BranchProtection{Branch: "main", PlanUnavailable: true}
	html := settingsPage(t, &hidden, true, "")
	if !strings.Contains(html, `data-github-plan-hidden`) || !strings.Contains(html, "GitHub blocked") {
		t.Errorf("plan-hidden rules not explained")
	}
	if strings.Contains(html, `data-github-no-rules`) || strings.Contains(html, `data-github-fix`) {
		t.Errorf("plan-hidden rules read as none, or as blocking")
	}
}

// Under a policy.star GitHub's required checks go in the script as
// check(...): the section links to it instead of offering a [checks] table,
// which would make the policy invalid.
func TestRepoSettingsGitHubSectionBesideScript(t *testing.T) {
	t.Parallel()
	bp := githubapp.BranchProtection{Branch: "main", Rules: []githubapp.ProtectionRule{
		{Kind: "required_status_checks", Source: "branch protection", Blocks: true, Checks: []string{"lint"}},
	}}
	f := newRepoSettingsFixtureWithOptions(t, func(opts *uiserver.Options) { opts.GitHubAppProvider = fixedProtection{bp: bp} })
	if err := f.opts.Repos.SetGitHubLink(context.Background(), "rowan", "widgets", registry.GitHubLink{
		Owner: "rowan", Repo: "widgets-gh", InstallationID: 1, MirrorEnabled: true,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	commitOnMain(t, f.bare, map[string]string{
		".gitstack/policy.star": "def review(r):\n    return [check(\"lint\")]\n",
	})
	resp := f.get(t, "rowan", "/rowan/widgets/settings")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	html := string(body)
	for _, want := range []string{`data-github-fix`, `data-github-checks-script`, `href="/rowan/widgets/blob/main/.gitstack/policy.star"`} {
		if !strings.Contains(html, want) {
			t.Errorf("settings page missing %q", want)
		}
	}
	for _, gone := range []string{`data-github-checks-toml`, `data-github-checks-covered`, "[checks]\nenabled = true"} {
		if strings.Contains(html, gone) {
			t.Errorf("settings page beside a script shows %q", gone)
		}
	}
	if text := htmltest.Parse(t, html).Text(); strings.Contains(text, "table of .gitstack/policy.toml") {
		t.Errorf("fix callout still points at policy.toml: %q", text)
	}
}
