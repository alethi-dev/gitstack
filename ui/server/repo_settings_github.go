package server

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/redact"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/ui/views"
)

// settingsProtectionTimeout bounds the GitHub read the settings page waits
// for; past it the section says GitHub couldn't be reached.
const settingsProtectionTimeout = 4 * time.Second

// repoSettingsGitHub builds the settings page's GitHub section for a repo
// that mirrors to GitHub (#297): the base branch's mirror health and what
// GitHub's rules on it will do to GitStack's pushes. nil when the repo
// doesn't mirror. policy is the landing policy on the base branch; nil when it could not
// be read.
func (s *Server) repoSettingsGitHub(ctx context.Context, rec *registry.Repo, policy *reviewpolicy.File) *views.RepoSettingsGitHub {
	link := rec.GitHubLink
	if !link.Configured() || !link.MirrorEnabled {
		return nil
	}
	branch := rec.BaseBranch()
	g := &views.RepoSettingsGitHub{Repo: link.Owner + "/" + link.Repo, URL: githubRepoWebURL(link), Branch: branch}

	protectedFailure := false
	if refs, err := s.opts.Repos.ListGitHubMirrorRefStatus(ctx, rec.Namespace, rec.Name); err == nil {
		for _, st := range refs {
			if st.Ref != "refs/heads/"+branch || strings.TrimSpace(st.Error) == "" {
				continue
			}
			g.MirrorError = mirrorAlertDetail(redact.URLCreds(st.Error), branch)
			protectedFailure = githubapp.IsProtectedBranchRejection(st.Error)
			if ts, err := time.Parse(time.RFC3339, st.At); err == nil {
				g.MirrorAt = agoLabel(ts, time.Now())
			}
		}
	} else {
		log.WarnContext(ctx, "repo settings mirror status", "repo", rec.QualifiedName(), "err", err)
	}

	if s.opts.GitHubAppProvider == nil {
		g.Unknown = true
		return g
	}
	pctx, cancel := context.WithTimeout(ctx, settingsProtectionTimeout)
	defer cancel()
	bp, err := s.opts.GitHubAppProvider.BranchProtection(pctx, link, branch)
	if err != nil {
		log.WarnContext(ctx, "repo settings branch protection", "repo", rec.QualifiedName(), "err", err)
		g.Unknown = true
		return g
	}
	g.ClassicUnreadable = bp.ClassicUnreadable
	g.PlanUnavailable = bp.PlanUnavailable
	g.Blocking = len(bp.Blocking()) > 0
	if g.Blocking && protectedFailure {
		// The fix callout below explains the rules; the failure line only
		// needs to point at them.
		g.MirrorError = "GitHub refused the last push of " + branch + " because of the rules below."
	}
	for _, r := range bp.Rules {
		effect := views.RuleSome
		switch {
		case r.Bypassed:
			effect = views.RuleBypassed
		case r.Blocks:
			effect = views.RuleBlocks
		}
		g.Rules = append(g.Rules, views.RepoSettingsGitHubRule{Source: r.Source, Summary: r.Summary(), Effect: effect})
	}
	if policy != nil && policy.Script != nil {
		// The script's check(...) names depend on the review, so the
		// section points at it rather than compare or offer a [checks]
		// table, which would be invalid beside it.
		g.ScriptFileURL = repoBlobURL(rec.Namespace, rec.Name, rec.BaseBranch(), policyscript.Path)
		g.ChecksFromScript = len(bp.RequiredChecks()) > 0
	} else if checks := bp.RequiredChecks(); len(checks) > 0 && policy != nil {
		g.ChecksScript = checksScript(checks)
	}
	return g
}

// checksScript is a .gitstack/policy.star requiring checks, sorted.
func checksScript(checks []string) string {
	checks = slices.Sorted(slices.Values(checks))
	var b strings.Builder
	b.WriteString("# What a review needs before GitStack lands it. Each check names\n")
	b.WriteString("# a CI check run GitHub reports.\n")
	b.WriteString("def review(r):\n    return [\n")
	for _, c := range checks {
		b.WriteString("        check(" + strconv.Quote(c) + "),\n")
	}
	b.WriteString("    ]\n")
	return b.String()
}

// githubRailItem is the GitHub section's rail entry.
func githubRailItem(g *views.RepoSettingsGitHub) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: "github", Label: "GitHub", Status: "Mirroring to " + g.Repo, Tone: views.ToneGreen}
	switch {
	case g.MirrorError != "":
		it.Status, it.Tone = "Pushes to GitHub failing", views.ToneRed
	case g.Blocking:
		it.Status, it.Tone = "GitHub will refuse pushes", views.ToneRed
	case g.Unknown:
		it.Tone = views.ToneGray
	}
	return it
}
