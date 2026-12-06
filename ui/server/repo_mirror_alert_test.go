package server

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func configuredLink() registry.GitHubLink {
	return registry.GitHubLink{Owner: "acme", Repo: "site", InstallationID: 99, MirrorEnabled: true}
}

func failingMain(errText string) []registry.MirrorRefStatus {
	return []registry.MirrorRefStatus{
		{Ref: "refs/heads/main", SHA: "abc", At: "2026-07-14T02:00:00Z", Error: errText},
	}
}

func TestMirrorAlertNilWhenHealthyOrOff(t *testing.T) {
	t.Parallel()
	// Not configured.
	if a := mirrorAlert(registry.GitHubLink{}, "main", failingMain("boom")); a != nil {
		t.Fatalf("unconfigured link: want nil, got %+v", a)
	}
	// Configured + enabled but every ref healthy.
	healthy := []registry.MirrorRefStatus{
		{Ref: "refs/heads/main", SHA: "abc", At: "2026-07-14T02:00:00Z"},
	}
	if a := mirrorAlert(configuredLink(), "main", healthy); a != nil {
		t.Fatalf("healthy refs: want nil, got %+v", a)
	}
	if a := mirrorAlert(configuredLink(), "main", nil); a != nil {
		t.Fatalf("no refs: want nil, got %+v", a)
	}
	// Errored but mirroring disabled — nothing to act on.
	off := configuredLink()
	off.MirrorEnabled = false
	if a := mirrorAlert(off, "main", failingMain("boom")); a != nil {
		t.Fatalf("disabled mirror: want nil, got %+v", a)
	}
}

func TestMirrorAlertGuidanceByError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		errText string
		want    string // substring expected in Detail
	}{
		{"workflows", "refusing to allow a GitHub App to create or update workflow `.github/workflows/release.yml` without `workflows` permission", "Workflows permission"},
		{"stale", "! [rejected] main -> main (stale info)", "gs repo resync-github"},
		// GH006 can mention permissions; it must still read as branch
		// protection, with the two ways out.
		{"protected", "remote: error: GH006: Protected branch update failed for refs/heads/main. You're not authorized to push to this branch; permission denied", "GitHub's branch protection on main refuses GitStack's pushes"},
		{"ruleset", "remote: error: GH013: Repository rule violations found for refs/heads/main.", "check() in .gitstack/policy.star"},
		{"other", "connection reset by peer", "Last mirror push failed:"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := mirrorAlert(configuredLink(), "main", failingMain(tc.errText))
			if a == nil {
				t.Fatal("want alert, got nil")
			}
			if !strings.Contains(a.Detail, tc.want) {
				t.Fatalf("Detail = %q, want substring %q", a.Detail, tc.want)
			}
		})
	}
}

func TestMirrorAlertRedactsToken(t *testing.T) {
	t.Parallel()
	a := mirrorAlert(configuredLink(), "main",
		failingMain("git fetch https://x-access-token:ghs_SECRET123@github.com/acme/site.git: exit status 128"))
	if a == nil {
		t.Fatal("want alert, got nil")
	}
	if strings.Contains(a.Detail, "ghs_SECRET123") {
		t.Fatalf("Detail leaked token: %q", a.Detail)
	}
}

// The banner must fire on ANY failing ref — a healthy push of another branch
// after main's failure is exactly the masking #151 removed — and it must
// prefer the default branch's failure when several refs fail.
func TestMirrorAlertNotMaskedAndPrefersDefaultBranch(t *testing.T) {
	t.Parallel()
	refs := []registry.MirrorRefStatus{
		// Ordered by ref, as the store returns them: a healthy branch first.
		{Ref: "refs/heads/feature", SHA: "ddd", At: "2026-07-14T02:05:00Z"},
		{Ref: "refs/heads/main", SHA: "abc", At: "2026-07-14T02:00:00Z", Error: "main push rejected"},
		{Ref: "refs/heads/release", SHA: "eee", At: "2026-07-14T02:01:00Z", Error: "release push rejected"},
	}
	a := mirrorAlert(configuredLink(), "main", refs)
	if a == nil {
		t.Fatal("want alert, got nil (failure masked by healthy sibling ref)")
	}
	if !strings.Contains(a.Headline, "main") {
		t.Errorf("Headline = %q; want the default branch named", a.Headline)
	}
	if !strings.Contains(a.Detail, "main push rejected") {
		t.Errorf("Detail = %q; want the default branch's error", a.Detail)
	}
	if !strings.Contains(a.Detail, "2 branches failing") {
		t.Errorf("Detail = %q; want the multi-failure note", a.Detail)
	}
}

// A pull request's branch is never mirrored, so a failure left on record
// for one (from before that rule) can never clear: it raises no banner.
func TestMirrorAlertIgnoresPullRequestBranches(t *testing.T) {
	t.Parallel()
	refs := []registry.MirrorRefStatus{
		{Ref: "refs/heads/gh-pr/7", SHA: "abc", At: "2026-07-14T02:00:00Z", Error: "refusing to mirror pull request branch gh-pr/7"},
		{Ref: "refs/heads/main", SHA: "def", At: "2026-07-14T02:01:00Z"},
	}
	if a := mirrorAlert(configuredLink(), "main", refs); a != nil {
		t.Fatalf("want no alert for a pull request branch, got %+v", a)
	}
}

// peekProvider serves a fixed cached reading and counts background reads.
type peekProvider struct {
	githubapp.Provider
	bp    githubapp.BranchProtection
	ok    bool
	reads chan struct{}
}

func (p *peekProvider) PeekBranchProtection(registry.GitHubLink, string) (githubapp.BranchProtection, bool) {
	return p.bp, p.ok
}

func (p *peekProvider) BranchProtection(context.Context, registry.GitHubLink, string) (githubapp.BranchProtection, error) {
	p.reads <- struct{}{}
	return p.bp, nil
}

// Before any push fails, the repo home warns from the cached reading when
// GitHub's rules will refuse GitStack's pushes, and refreshes a missing or
// stale reading in the background instead of waiting on GitHub.
func TestProtectionAlert(t *testing.T) {
	t.Parallel()
	rec := &registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: configuredLink()}
	blocked := githubapp.BranchProtection{Branch: "main", CheckedAt: time.Now(), Rules: []githubapp.ProtectionRule{
		{Kind: "pull_request", Source: `ruleset "Protect main"`, Blocks: true},
	}}

	p := &peekProvider{bp: blocked, ok: true, reads: make(chan struct{}, 4)}
	s := &Server{opts: Options{GitHubAppProvider: p}}
	a := s.protectionAlert(rec)
	if a == nil || !a.Protected || a.Headline != "GitHub will refuse GitStack's pushes to main" ||
		!strings.HasPrefix(a.Detail, `Ruleset "Protect main" requires a pull request before merging. Let the GitStack app bypass`) {
		t.Fatalf("alert = %+v", a)
	}
	select {
	case <-p.reads:
		t.Error("a fresh reading was refreshed")
	case <-time.After(50 * time.Millisecond):
	}

	// No reading yet: no banner this view, one background read for the next.
	p = &peekProvider{reads: make(chan struct{}, 4)}
	s = &Server{opts: Options{GitHubAppProvider: p}}
	if a := s.protectionAlert(rec); a != nil {
		t.Errorf("alert without a reading = %+v", a)
	}
	select {
	case <-p.reads:
	case <-time.After(2 * time.Second):
		t.Error("a missing reading was not refreshed")
	}

	// Rules the app bypasses, or none at all, warn nothing.
	bypassed := blocked
	bypassed.Rules = []githubapp.ProtectionRule{{Kind: "pull_request", Source: "x", Blocks: true, Bypassed: true}}
	s = &Server{opts: Options{GitHubAppProvider: &peekProvider{bp: bypassed, ok: true, reads: make(chan struct{}, 4)}}}
	if a := s.protectionAlert(rec); a != nil {
		t.Errorf("bypassed rules warned: %+v", a)
	}
}

// recheckProvider records the protection cache calls a manual sync makes.
type recheckProvider struct {
	githubapp.Provider
	calls []string
}

func (p *recheckProvider) ForgetBranchProtection(installationID int64, owner, repo string) {
	p.calls = append(p.calls, fmt.Sprintf("forget %d %s/%s", installationID, owner, repo))
}

func (p *recheckProvider) BranchProtection(_ context.Context, _ registry.GitHubLink, branch string) (githubapp.BranchProtection, error) {
	p.calls = append(p.calls, "read "+branch)
	return githubapp.BranchProtection{Branch: branch}, nil
}

// A manual sync drops the cached reading and reads GitHub again, so a rule
// just changed on GitHub shows on the page the sync redirects to.
func TestRecheckProtection(t *testing.T) {
	t.Parallel()
	p := &recheckProvider{}
	s := &Server{opts: Options{GitHubAppProvider: p}}
	s.recheckProtection(context.Background(), &registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: configuredLink()})
	if want := []string{"forget 99 acme/site", "read main"}; !slices.Equal(p.calls, want) {
		t.Errorf("calls = %v; want %v", p.calls, want)
	}

	// Without a mirror there is nothing GitHub can refuse: no read.
	p = &recheckProvider{}
	s = &Server{opts: Options{GitHubAppProvider: p}}
	unmirrored := configuredLink()
	unmirrored.MirrorEnabled = false
	s.recheckProtection(context.Background(), &registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site", GitHubLink: unmirrored})
	if len(p.calls) != 0 {
		t.Errorf("unmirrored repo calls = %v", p.calls)
	}
}

// A tag conflict reads as one, with the way to settle it, not as a failed
// branch push.
func TestMirrorAlertTagConflict(t *testing.T) {
	t.Parallel()
	refs := []registry.MirrorRefStatus{{
		Ref: "refs/tags/v1.0.0", SHA: "abc", At: "2026-11-22T02:00:00Z",
		Error: githubapp.TagConflictError("v1.0.0", "abc", "def"),
	}}
	a := mirrorAlert(configuredLink(), "main", refs)
	if a == nil {
		t.Fatal("tag conflict: want an alert")
	}
	if a.Headline != "GitHub mirror is failing (tag v1.0.0)" || !strings.Contains(a.Detail, "gs repo pull-github --tags") {
		t.Fatalf("alert = %+v; want the tag named and the settle hint", a)
	}
}
