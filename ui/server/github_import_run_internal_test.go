package server

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/importbatch"
)

func planListing() GitHubImportListing {
	free := GitHubImportPlan{Tier: "free", Enforced: true, MaxRepos: 3, Repos: 1, PoolBytes: 1 << 30, UsedBytes: 900 << 20, RepoCapBytes: 500 << 20}
	return GitHubImportListing{Accounts: []GitHubImportAccount{
		{Login: "alice", State: ImportAccountReady, Namespace: "alice", Plan: free, InstallationID: 1, Repos: []GitHubImportRepo{
			{Owner: "alice", Name: "a", SizeBytes: 10 << 20},
			{Owner: "alice", Name: "big", SizeBytes: 200 << 20},
			{Owner: "alice", Name: "b", SizeBytes: 20 << 20},
			{Owner: "alice", Name: "c", SizeBytes: 5 << 20},
			{Owner: "alice", Name: "taken", Blocked: ImportRepoNameTaken},
		}},
		{Login: "northwind", Org: true, NewOrg: true, State: ImportAccountReady, Namespace: "northwind", InstallationID: 3,
			Plan:  GitHubImportPlan{Tier: "free", Enforced: true, MaxRepos: 3, PoolBytes: 1 << 30},
			Repos: []GitHubImportRepo{{Owner: "northwind", Name: "web", SizeBytes: 1 << 20}}},
		{Login: "litware", Org: true, State: ImportAccountOutsideCollaborator},
	}}
}

func selectionOf(names ...string) map[string]bool {
	out := map[string]bool{}
	for _, n := range names {
		out[n] = true
	}
	return out
}

// The plan takes repositories in order while the destination has room for
// another repository and for its size in the pool, and leaves out the
// blocked ones, the ones past a limit, and the ones no account offers.
func TestPlanImport(t *testing.T) {
	t.Parallel()
	p := planImport(planListing(), selectionOf("alice/a", "alice/big", "alice/b", "alice/c", "alice/taken", "northwind/web", "litware/x"))
	got := map[string]string{}
	for _, g := range p.groups {
		for _, it := range g.items {
			got[it.repo.FullName()] = it.left
		}
	}
	want := map[string]string{
		"alice/a":       "",
		"alice/big":     importOverPool, // 900 + 10 + 200 MB > 1 GiB
		"alice/b":       "",
		"alice/c":       importOverRepos, // 1 existing + a + b = 3
		"alice/taken":   string(ImportRepoNameTaken),
		"northwind/web": "",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s left out as %q; want %q", k, got[k], v)
		}
	}
	if len(p.missing) != 1 || p.missing[0] != "litware/x" {
		t.Errorf("missing = %v; want litware/x", p.missing)
	}
	items := importBatchItems(p)
	if len(items) != 4 || items[0].Kind != importbatch.KindOrg || items[0].Namespace != "northwind" || items[0].InstallationID != 3 {
		t.Fatalf("batch items = %+v; want the org first, then a, b, web", items)
	}
	for _, it := range items[1:] {
		if it.Kind != importbatch.KindRepo {
			t.Fatalf("item %+v; want repos after the org", it)
		}
	}
}

func TestImportLandingFor(t *testing.T) {
	t.Parallel()
	blocking := githubapp.BranchProtection{Branch: "main", Rules: []githubapp.ProtectionRule{{Kind: "pull_request", Source: "branch protection", Blocks: true}}}
	bypassed := githubapp.BranchProtection{Branch: "main", Rules: []githubapp.ProtectionRule{{Kind: "pull_request", Source: `ruleset "Protect main"`, Blocks: true, Bypassed: true}}}
	for _, tc := range []struct {
		name  string
		bp    githubapp.BranchProtection
		err   error
		label string
		state string
		warn  bool
	}{
		{"no rules", githubapp.BranchProtection{Branch: "main"}, nil, "No rules", "ok", false},
		{"bypassed", bypassed, nil, "Allowed", "ok", false},
		{"blocking", blocking, nil, "Blocked", "warn", true},
		{"classic unreadable", githubapp.BranchProtection{Branch: "main", ClassicUnreadable: true}, nil, "Can't check", "unknown", false},
		{"read failed", githubapp.BranchProtection{}, errors.New("boom"), "Can't check", "unknown", false},
		{"plan hides rules", githubapp.BranchProtection{Branch: "main", PlanUnavailable: true}, nil, "GitHub blocked", "info", false},
	} {
		l := importLandingFor("alice", "site", "main", tc.bp, tc.err)
		if l.check.Label != tc.label || l.check.State != tc.state || l.warn != tc.warn {
			t.Errorf("%s: %+v; want %s/%s warn=%v", tc.name, l, tc.label, tc.state, tc.warn)
		}
	}
	if l := importLandingFor("alice", "site", "main", bypassed, nil); !strings.Contains(l.detail, `ruleset "Protect main"`) {
		t.Errorf("bypass detail = %q", l.detail)
	}
	if l := importLandingFor("alice", "site", "main", blocking, nil); l.blocking == nil || len(l.blocking.Fix) == 0 {
		t.Error("a blocking rule offers no fix")
	}
	// Rulesets and classic protection each get a line and their own step,
	// with the ruleset named and a link to the repo's settings.
	mixed := githubapp.BranchProtection{Branch: "main", Rules: []githubapp.ProtectionRule{
		{Kind: "pull_request", Source: `ruleset "main-protection"`, Blocks: true},
		{Kind: "required_status_checks", Source: `ruleset "main-protection"`, Blocks: true, Checks: []string{"build", "lint"}},
		{Kind: "required_signatures", Source: "branch protection", Blocks: true},
	}}
	b := importLandingFor("alice", "site", "main", mixed, nil).blocking
	if b == nil || len(b.Rules) != 3 || b.Rules[0].Kind != "Ruleset" || b.Rules[0].Name != "main-protection" ||
		b.Rules[0].Rule != "requires a pull request before merging" || b.Rules[2].Kind != "Branch protection" || b.Rules[2].Name != "" {
		t.Fatalf("rule lines = %+v", b)
	}
	if len(b.Fix) != 3 || b.Fix[0].Mono != "main-protection" || b.Fix[0].Href != "https://github.com/alice/site/settings/rules" ||
		b.Fix[1].Href != "https://github.com/alice/site/settings/branches" || b.Fix[2].Mono != ".gitstack/policy.star" ||
		strings.HasPrefix(b.Fix[2].Before, "Or") {
		t.Fatalf("fix steps = %+v", b.Fix)
	}
	if !strings.Contains(b.ChecksScript, `check("build"),`) || !strings.Contains(b.ChecksScript, `check("lint"),`) || !strings.Contains(b.ChecksScript, "def review(r):") {
		t.Fatalf("checks snippet = %q", b.ChecksScript)
	}
}

func TestImportProgressRow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	base := "/-/import/github/batches/B"
	waiting := importProgressRow(base, importbatch.Item{ID: "1", Kind: importbatch.KindRepo, Namespace: "alice", GitHubRepo: "x", Status: importbatch.StatusQueued, ErrorCode: "create_import_overloaded"}, now)
	if waiting.Chip.Label != "Waiting" || waiting.PostAs != "Remove" {
		t.Errorf("overloaded queued item: %+v", waiting)
	}
	failed := importProgressRow(base, importbatch.Item{ID: "2", Kind: importbatch.KindRepo, Namespace: "alice", GitHubRepo: "y", Status: importbatch.StatusFailed,
		ErrorCode: "plan_required", ErrorMessage: "You've reached the repo limit for this plan."}, now)
	if failed.Reason == "" || failed.Post != base+"/items/2/retry" {
		t.Errorf("failed item: %+v", failed)
	}
	done := importProgressRow(base, importbatch.Item{ID: "3", Kind: importbatch.KindRepo, Namespace: "alice", GitHubRepo: "z", Status: importbatch.StatusDone,
		ResultNamespace: "alice", ResultName: "z", Backfill: importbatch.BackfillQueued,
		StartedAt: now.Add(-9 * time.Second), FinishedAt: now}, now)
	if done.Open != "/alice/z" || done.Note != "Syncing issues and pull requests" || done.Elapsed != "0:09" {
		t.Errorf("done item: %+v", done)
	}
	org := importProgressRow(base, importbatch.Item{ID: "4", Kind: importbatch.KindOrg, Namespace: "northwind", Status: importbatch.StatusDone}, now)
	if !org.Org || org.OrgHref != "/northwind" || org.OrgBefore != "Created the " {
		t.Errorf("org item: %+v", org)
	}
	if importFailureText("github_import", "exit status 128") == "" || strings.Contains(importFailureText("internal", "internal error"), "internal error") {
		t.Error("failure text leaks raw errors")
	}
}

// A finished batch's header holds its final duration however much later
// the page is loaded, and the completion card links the one imported repo
// in a new tab.
func TestBuildImportProgress_FinishedHoldsDuration(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	b := importbatch.Batch{ID: "B", CreatedAt: start, Items: []importbatch.Item{
		{ID: "1", Kind: importbatch.KindRepo, Namespace: "alice", GitHubRepo: "a", Status: importbatch.StatusDone,
			ResultNamespace: "alice", ResultName: "a", StartedAt: start, FinishedAt: start.Add(22 * time.Second)},
		{ID: "2", Kind: importbatch.KindRepo, Namespace: "alice", GitHubRepo: "b", Status: importbatch.StatusFailed,
			ErrorCode: "github_import", StartedAt: start, FinishedAt: start.Add(80 * time.Second)},
	}}
	s := &Server{}
	viewer := &users.User{Handle: "alice"}
	early := s.buildImportProgress(context.Background(), viewer, b, start.Add(2*time.Minute))
	late := s.buildImportProgress(context.Background(), viewer, b, start.Add(3*time.Hour))
	if early.Region.Started != "Finished in 1m 20s" || late.Region.Started != early.Region.Started {
		t.Fatalf("header = %q then %q; want a fixed Finished in 1m 20s", early.Region.Started, late.Region.Started)
	}
	c := late.Region.Complete
	if c == nil || c.Imported != 1 || c.Failed != 1 || c.RetryURL == "" || c.OpenURL != "/alice/a" || !late.Footer.Done {
		t.Fatalf("completion = %+v, footer %+v", c, late.Footer)
	}
	if late.Region.Rows[0].Elapsed != "0:22" || late.Region.Rows[1].Elapsed != "1:20" {
		t.Fatalf("row elapsed = %q, %q", late.Region.Rows[0].Elapsed, late.Region.Rows[1].Elapsed)
	}
}
