package policy

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
)

// Render's output parses strictly back to the rules it was given.
func TestRenderRoundTrips(t *testing.T) {
	for _, tt := range []struct {
		name      string
		approvals Approvals
		checks    *checkpolicy.Policy
		wantReq   []string
	}{
		{name: "approvals only", approvals: Approvals{MinLGTMs: 0, OwnersBypass: true}},
		{name: "strict", approvals: Approvals{MinLGTMs: 10, RequireRequestedReviewers: true}},
		{name: "checks disabled, empty", approvals: DefaultApprovals(), checks: &checkpolicy.Policy{}},
		{name: "checks normalized", approvals: Approvals{MinLGTMs: 2, OwnersBypass: true},
			checks:  &checkpolicy.Policy{Enabled: true, Required: []string{" lint ", "build", "", "lint", "test (ubuntu)"}},
			wantReq: []string{"build", "lint", "test (ubuntu)"}},
		{name: "names that need escaping", approvals: DefaultApprovals(),
			checks:  &checkpolicy.Policy{Enabled: true, Required: []string{`say "hi"`, `c:\ci`, "tab\there", "caf\u00e9", "bell\u0007"}},
			wantReq: []string{"bell\u0007", `c:\ci`, "caf\u00e9", `say "hi"`, "tab\there"}},
		{name: "checks with dispatch", approvals: DefaultApprovals(),
			checks:  &checkpolicy.Policy{Enabled: true, Required: []string{"build"}, Dispatch: "ci.yml"},
			wantReq: []string{"build"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := Render(tt.approvals, nil, tt.checks, Kept{})
			for _, r := range string(body[:len(renderHeader)]) {
				if r > 0x7f {
					t.Fatalf("header is not ASCII: %q", body)
				}
			}
			cfg, err := parsePolicy(body)
			if err != nil {
				t.Fatalf("parsePolicy(%q): %v", body, err)
			}
			if cfg.Approvals == nil || cfg.Approvals.MinLGTMs == nil || cfg.Approvals.RequireRequestedReviewers == nil || cfg.Approvals.OwnersBypass == nil {
				t.Fatalf("approvals keys not all explicit:\n%s", body)
			}
			if got := cfg.Approvals.resolve(); got != tt.approvals {
				t.Fatalf("approvals = %+v; want %+v", got, tt.approvals)
			}
			if tt.checks == nil {
				if cfg.Checks != nil {
					t.Fatalf("unexpected [checks] table:\n%s", body)
				}
				return
			}
			if cfg.Checks == nil || cfg.Checks.Enabled == nil || *cfg.Checks.Enabled != tt.checks.Enabled {
				t.Fatalf("checks.enabled not explicit or wrong:\n%s", body)
			}
			if got := cfg.Checks.Required; len(got) != len(tt.wantReq) || (len(got) > 0 && !reflect.DeepEqual(got, tt.wantReq)) {
				t.Fatalf("checks.required = %q; want %q\n%s", got, tt.wantReq, body)
			}
			if cfg.Checks.Dispatch != tt.checks.Dispatch {
				t.Fatalf("checks.dispatch = %q; want %q\n%s", cfg.Checks.Dispatch, tt.checks.Dispatch, body)
			}
		})
	}
}

// The [prune] table round-trips, and an empty keep list writes no table.
func TestRenderPruneKeep(t *testing.T) {
	keep := []string{"staging", "release/*", `odd"name`}
	cfg, err := parsePolicy(Render(DefaultApprovals(), nil, nil, Kept{PruneKeep: keep}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Prune == nil || !reflect.DeepEqual(cfg.Prune.Keep, keep) {
		t.Fatalf("prune = %+v; want keep %q", cfg.Prune, keep)
	}
	for _, empty := range [][]string{nil, {}} {
		if body := Render(DefaultApprovals(), nil, nil, Kept{PruneKeep: empty}); strings.Contains(string(body), "[prune]") {
			t.Fatalf("Render with keep %#v wrote a [prune] table:\n%s", empty, body)
		}
	}
}

func TestRenderShape(t *testing.T) {
	got := string(Render(Approvals{MinLGTMs: 1, OwnersBypass: true}, nil, &checkpolicy.Policy{Enabled: true, Required: []string{"lint", "build"}}, Kept{PruneKeep: []string{"staging", "release/*"}}))
	want := renderHeader + `
[checks]
enabled = true
required = ["build", "lint"]

[approvals]
min_lgtms = 1
require_requested_reviewers = false
owners_bypass = true

[prune]
keep = ["staging", "release/*"]
`
	if got != want {
		t.Fatalf("Render =\n%s\nwant\n%s", got, want)
	}
}

// LoadFileAt reads any revision, and reports a checks.toml that policy.toml
// supersedes as existing.
func TestLoadFileAtRevision(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, checkpolicy.ConfigPath, "required = [\"old\"]\n")
	first := revParse(t, bare, "refs/heads/main")
	commitFile(t, bare, PolicyPath, string(Render(Approvals{MinLGTMs: 3}, nil, &checkpolicy.Policy{Enabled: true, Required: []string{"build"}}, Kept{})))

	f, err := LoadFileAt(context.Background(), bare, unlinkedRepo, first)
	if err != nil || f.PolicyExists || f.ChecksSource != checkpolicy.ConfigPath || !f.ChecksTomlExists {
		t.Fatalf("at first commit = %+v, %v", f, err)
	}
	f, err = LoadFile(context.Background(), bare, unlinkedRepo)
	if err != nil || !f.PolicyExists || f.Approvals.MinLGTMs != 3 || !f.ChecksTomlIgnored || !f.ChecksTomlExists || strings.Join(f.Checks.Required, ",") != "build" {
		t.Fatalf("at main = %+v, %v", f, err)
	}
}

// The [mirror] table round-trips (so a settings-form edit keeps it), and an
// empty list writes no table.
func TestRenderGitHubManaged(t *testing.T) {
	managed := []string{"production", "deploy/*"}
	cfg, err := parsePolicy(Render(DefaultApprovals(), nil, nil, Kept{GitHubManaged: managed}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Mirror == nil || !reflect.DeepEqual(cfg.Mirror.GitHubManaged, managed) {
		t.Fatalf("mirror = %+v; want github_managed %q", cfg.Mirror, managed)
	}
	if body := Render(DefaultApprovals(), nil, nil, Kept{}); strings.Contains(string(body), "[mirror]") {
		t.Fatalf("Render with no managed branches wrote a [mirror] table:\n%s", body)
	}
}

// [mirror] pull_requests round-trips alone and beside github_managed, so a
// settings-form edit never turns a repo's PR closing on or off.
func TestRenderPullRequests(t *testing.T) {
	for _, k := range []Kept{
		{PullRequests: PullRequestsClose},
		{PullRequests: PullRequestsImport, GitHubManaged: []string{"production"}},
	} {
		body := Render(DefaultApprovals(), nil, nil, k)
		f, err := FileFromBodies(body, nil, unlinkedRepo)
		if err != nil || f.Invalid != nil {
			t.Fatalf("rendered policy does not parse: %v, %v\n%s", err, f.Invalid, body)
		}
		if !f.HasPullRequests || f.PullRequests != k.PullRequests || !reflect.DeepEqual(f.GitHubManagedGlobs, k.GitHubManaged) {
			t.Fatalf("round trip = %q (set %v), managed %q\n%s", f.PullRequests, f.HasPullRequests, f.GitHubManagedGlobs, body)
		}
	}
}

// The cla key round-trips, so a settings-form edit never drops the CLA a
// repo's lanes must agree to.
func TestRenderCLA(t *testing.T) {
	body := Render(DefaultApprovals(), nil, nil, Kept{CLA: "docs/CLA.md", PruneKeep: []string{"staging"}})
	f, err := FileFromBodies(body, nil, unlinkedRepo)
	if err != nil || f.Invalid != nil || f.CLA != "docs/CLA.md" {
		t.Fatalf("cla = %q, %v, %v\n%s", f.CLA, err, f.Invalid, body)
	}
	if body := Render(DefaultApprovals(), nil, nil, Kept{}); strings.Contains(string(body), "cla =") {
		t.Fatalf("no CLA rendered a cla key:\n%s", body)
	}
}

// Rules render as [[approvals.rules]] tables in order and parse back to
// the same rules.
func TestRenderApprovalRules(t *testing.T) {
	rules := []ApprovalRule{
		{Paths: []string{"docs/**", "CHANGELOG.md"}, MinLGTMs: 0},
		{Paths: []string{"internal/server/review/**"}, MinLGTMs: 2, OwnerLGTM: true},
	}
	body := Render(Approvals{MinLGTMs: 1, OwnersBypass: true}, rules, nil, Kept{PruneKeep: []string{"staging"}})
	f, err := FileFromBodies(body, nil, unlinkedRepo)
	if err != nil || f.Invalid != nil {
		t.Fatalf("rendered policy does not parse: %v, %v\n%s", err, f.Invalid, body)
	}
	if !reflect.DeepEqual(f.ApprovalRules, rules) || f.Approvals.MinLGTMs != 1 || len(f.PruneKeep) != 1 {
		t.Fatalf("round trip = %+v, %+v\n%s", f.Approvals, f.ApprovalRules, body)
	}
	if strings.Count(string(body), "owner_lgtm") != 1 {
		t.Fatalf("owner_lgtm written for a rule without it:\n%s", body)
	}
}

func TestRenderLanding(t *testing.T) {
	if body := Render(DefaultApprovals(), nil, nil, Kept{}); strings.Contains(string(body), "[landing]") {
		t.Fatalf("no on_red rendered a [landing] table:\n%s", body)
	}
	for _, v := range []OnRed{OnRedRevert, OnRedNotify} {
		cfg, err := parsePolicy(Render(DefaultApprovals(), nil, nil, Kept{OnRed: v}))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Landing == nil || cfg.Landing.OnRed == nil || *cfg.Landing.OnRed != string(v) {
			t.Fatalf("on_red %q did not round-trip: %+v", v, cfg.Landing)
		}
	}
}

// Beside a policy.star, Render leaves out what the script replaces, so the
// file it writes stays valid next to the script.
func TestRenderBesideScript(t *testing.T) {
	script := []byte("def review(r):\n    return [lgtms(1)]\n")
	on := true
	rules := []ApprovalRule{{Paths: []string{"docs/**"}, MinLGTMs: 0}}
	checks := &checkpolicy.Policy{Enabled: true, Required: []string{"build"}, Dispatch: "ci.yml"}
	body := Render(Approvals{MinLGTMs: 2, RequireRequestedReviewers: true, OwnersBypass: false}, rules, checks,
		Kept{CLA: "CLA.md", PruneKeep: []string{"staging"}, RequireFixes: true, BesideScript: true, ChecksEnabled: &on})
	for _, bad := range []string{"min_lgtms", "require_requested_reviewers", "approvals.rules", "required =", "cla ="} {
		if strings.Contains(string(body), bad) {
			t.Errorf("rendered %q beside a script:\n%s", bad, body)
		}
	}
	f, err := FileFromConfig(map[string][]byte{PolicyPath: body, ".gitstack/policy.star": script}, unlinkedRepo)
	if err != nil || f.Invalid != nil || !f.HasScript() {
		t.Fatalf("rendered policy beside a script: %v, %v\n%s", err, f.Invalid, body)
	}
	if f.Approvals.OwnersBypass || f.Checks.Dispatch != "ci.yml" || f.ChecksEnabledKey() == nil || !*f.ChecksEnabledKey() ||
		len(f.PruneKeep) != 1 || !f.RequireFixes {
		t.Fatalf("round trip = %+v\n%s", f, body)
	}
	// No enabled key and no dispatch: no [checks] table, so the script's
	// check(...) requirements decide.
	if body := Render(DefaultApprovals(), nil, checks, Kept{BesideScript: true}); strings.Contains(string(body), "enabled =") {
		t.Fatalf("an unset enabled key was written:\n%s", body)
	}
}
