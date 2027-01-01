package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// GitHub branch protection as it bears on the mirror. GitStack lands in its
// own repository and pushes the result to GitHub, so a GitHub rule that
// refuses direct pushes (a required pull request, required status checks,
// signed commits, ...) refuses every land's mirror push, and the push never
// recovers: the commits a land creates are new, so GitHub never has checks
// for them. Reading the rules up front lets GitStack warn before the first
// land instead of after the mirror is already failing.
//
// Rulesets are read with the Metadata permission every GitHub App has, and
// each ruleset reports whether this app may bypass it. Classic branch
// protection needs Administration read and has no per-app bypass for these
// rules, so an installation that can't read it reports ClassicUnreadable
// rather than guessing.

// ProtectionTTL is how long a BranchProtection reading is served from cache.
const ProtectionTTL = 15 * time.Minute

// protectionErrorTTL is how long a failed reading is cached, so a page view
// doesn't retry GitHub on every render while it is unreachable.
const protectionErrorTTL = time.Minute

// ProtectionRule is one GitHub rule on a branch.
type ProtectionRule struct {
	// Kind is the ruleset rule type ("pull_request",
	// "required_status_checks", ...); classic protection uses the same names
	// for its equivalent settings.
	Kind string
	// Source names where the rule lives: `ruleset "Protect main"` or
	// "branch protection".
	Source string
	// Blocks: the rule refuses every direct push GitStack makes.
	Blocks bool
	// Bypassed: GitHub says this app may bypass the rule's ruleset.
	Bypassed bool
	// Checks are the status checks a required_status_checks rule names.
	Checks []string
}

// Summary is the rule in plain words, completing "GitHub's <Source> ...".
func (r ProtectionRule) Summary() string {
	switch r.Kind {
	case "pull_request":
		return "requires a pull request before merging"
	case "required_status_checks":
		if len(r.Checks) > 0 {
			return "requires status checks to pass (" + strings.Join(r.Checks, ", ") + ")"
		}
		return "requires status checks to pass"
	case "required_signatures":
		return "requires signed commits"
	case "update":
		return "only lets certain people or apps push"
	case "lock_branch":
		return "locks the branch"
	case "merge_queue":
		return "requires a merge queue"
	case "required_deployments":
		return "requires deployments to succeed first"
	case "workflows", "code_scanning", "code_quality", "code_coverage":
		return "requires " + strings.ReplaceAll(r.Kind, "_", " ") + " results on every commit"
	case "required_linear_history":
		return "requires linear history, so merge-commit lands are refused"
	case "non_fast_forward":
		return "blocks force pushes, so gs repo resync-github can't rewrite the branch"
	case "commit_message_pattern", "commit_author_email_pattern", "committer_email_pattern":
		return "restricts " + strings.TrimSuffix(strings.ReplaceAll(r.Kind, "_", " "), " pattern") + "s, which GitStack's commits may not match"
	default:
		return strings.ReplaceAll(r.Kind, "_", " ")
	}
}

// blockingKinds refuse every direct push that doesn't bypass them: GitHub
// can't satisfy them for commits GitStack creates when it lands.
var blockingKinds = map[string]bool{
	"pull_request": true, "required_status_checks": true, "required_signatures": true,
	"update": true, "lock_branch": true, "merge_queue": true, "required_deployments": true,
	"workflows": true, "code_scanning": true, "code_quality": true, "code_coverage": true,
}

// cautionKinds refuse only some pushes (merge lands, force resyncs, commits
// whose message or email doesn't match); worth listing, not alarming about.
var cautionKinds = map[string]bool{
	"required_linear_history": true, "non_fast_forward": true,
	"commit_message_pattern": true, "commit_author_email_pattern": true, "committer_email_pattern": true,
}

// BranchProtection is what GitHub enforces on one branch of a linked repo.
type BranchProtection struct {
	Branch string
	Rules  []ProtectionRule
	// ClassicUnreadable: the installation lacks Administration read, so
	// classic branch protection (if any) is unknown. Rulesets were read.
	ClassicUnreadable bool
	// PlanUnavailable: GitHub won't share the branch's rules because the
	// repo is private on a free GitHub plan ("Upgrade to GitHub Pro or make
	// this repository public"). Rules is empty, but that is GitHub
	// declining to say, not a confirmation that there are none.
	PlanUnavailable bool
	CheckedAt       time.Time
}

// Blocking lists the rules that will refuse GitStack's pushes: blocking
// kinds this app can't bypass.
func (b BranchProtection) Blocking() []ProtectionRule {
	var out []ProtectionRule
	for _, r := range b.Rules {
		if r.Blocks && !r.Bypassed {
			out = append(out, r)
		}
	}
	return out
}

// RequiredChecks is every status check name GitHub requires on the branch,
// sorted: what check() in .gitstack/policy.star would require to
// keep the same CI gate
// once GitHub's own requirement is lifted.
func (b BranchProtection) RequiredChecks() []string {
	var out []string
	for _, r := range b.Rules {
		for _, c := range r.Checks {
			if !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	sort.Strings(out)
	return out
}

type protectionEntry struct {
	value BranchProtection
	err   error
	at    time.Time
}

// protectionCache holds the latest reading per (installation, repo, branch).
type protectionCache struct {
	mu      sync.Mutex
	entries map[string]protectionEntry
}

func protectionKey(link registry.GitHubLink, branch string) string {
	return strconv.FormatInt(link.InstallationID, 10) + "\x00" + link.Owner + "/" + link.Repo + "\x00" + branch
}

func (c *protectionCache) get(key string) (protectionEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	return e, ok
}

func (c *protectionCache) put(key string, e protectionEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]protectionEntry{}
	}
	c.entries[key] = e
}

// forget drops every reading under installationID for owner/repo (matched
// case-insensitively, as GitHub names are), or every reading under the
// installation when owner is "".
func (c *protectionCache) forget(installationID int64, owner, repo string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	prefix := strconv.FormatInt(installationID, 10) + "\x00"
	for key := range c.entries {
		rest, ok := strings.CutPrefix(key, prefix)
		if !ok {
			continue
		}
		name, _, _ := strings.Cut(rest, "\x00")
		if owner == "" || strings.EqualFold(name, owner+"/"+repo) {
			delete(c.entries, key)
		}
	}
}

// BranchProtection reads branch's GitHub rules for the linked repo, serving
// a reading younger than ProtectionTTL (or a failure younger than a minute)
// from cache.
func (p *gitHubProvider) BranchProtection(ctx context.Context, link registry.GitHubLink, branch string) (BranchProtection, error) {
	key := protectionKey(link, branch)
	if e, ok := p.protection.get(key); ok {
		ttl := ProtectionTTL
		if e.err != nil {
			ttl = protectionErrorTTL
		}
		if time.Since(e.at) < ttl {
			return e.value, e.err
		}
	}
	bp, err := p.readBranchProtection(ctx, link, branch)
	p.protection.put(key, protectionEntry{value: bp, err: err, at: time.Now()})
	return bp, err
}

// PeekBranchProtection returns the cached reading, however old, without
// calling GitHub; ok is false when there is none (or the last read failed).
// Callers on a hot path (the repo home) show it and refresh in the
// background once CheckedAt is older than ProtectionTTL.
func (p *gitHubProvider) PeekBranchProtection(link registry.GitHubLink, branch string) (BranchProtection, bool) {
	e, ok := p.protection.get(protectionKey(link, branch))
	if !ok || e.err != nil {
		return BranchProtection{}, false
	}
	return e.value, true
}

// ForgetBranchProtection drops the cached readings for owner/repo under
// installationID, or for every repo of the installation when owner is "" (an
// organization ruleset can cover any of them). The next BranchProtection
// call reads GitHub again.
func (p *gitHubProvider) ForgetBranchProtection(installationID int64, owner, repo string) {
	p.protection.forget(installationID, owner, repo)
}

func (p *gitHubProvider) readBranchProtection(ctx context.Context, link registry.GitHubLink, branch string) (BranchProtection, error) {
	token, err := p.issueToken(ctx, link)
	if err != nil {
		return BranchProtection{}, err
	}
	bp := BranchProtection{Branch: branch, CheckedAt: time.Now()}
	rules, err := p.rulesetRules(ctx, link, token, branch)
	switch {
	case errors.Is(err, errPlanHidesRules):
		bp.PlanUnavailable = true
	case err != nil:
		return BranchProtection{}, err
	}
	bp.Rules = rules
	classic, readable, err := p.classicRules(ctx, link, token, branch)
	switch {
	case errors.Is(err, errPlanHidesRules):
		bp.PlanUnavailable = true
		readable = true
	case err != nil:
		return BranchProtection{}, err
	}
	bp.Rules = append(bp.Rules, classic...)
	bp.ClassicUnreadable = !readable
	return bp, nil
}

// rulesetRules reads the active ruleset rules on branch (GitHub leaves out
// rulesets in evaluate or disabled mode) and, per ruleset, whether this app
// may bypass it.
func (p *gitHubProvider) rulesetRules(ctx context.Context, link registry.GitHubLink, token, branch string) ([]ProtectionRule, error) {
	type rawRule struct {
		Type       string `json:"type"`
		RulesetID  int64  `json:"ruleset_id"`
		Parameters struct {
			RequiredStatusChecks []struct {
				Context string `json:"context"`
			} `json:"required_status_checks"`
		} `json:"parameters"`
	}
	var raws []rawRule
	path := fmt.Sprintf("/repos/%s/%s/rules/branches/%s?per_page=100", link.Owner, link.Repo, url.PathEscape(branch))
	if err := p.pagedGet(ctx, link.InstallationID, token, path, 5, func(body []byte) error {
		var page []rawRule
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		raws = append(raws, page...)
		return nil
	}); err != nil {
		// GitHub refuses the read with "Upgrade to GitHub Pro" for a private
		// repo on a free plan: it won't say, which is not a failure.
		var se *statusError
		if errors.As(err, &se) && se.Status == http.StatusForbidden && featureNeedsPaidPlan(se.Body) {
			return nil, errPlanHidesRules
		}
		return nil, fmt.Errorf("read rulesets: %w", err)
	}

	rulesets := map[int64]rulesetInfo{}
	var out []ProtectionRule
	for _, raw := range raws {
		if !blockingKinds[raw.Type] && !cautionKinds[raw.Type] {
			continue
		}
		info, ok := rulesets[raw.RulesetID]
		if !ok {
			info = p.readRulesetInfo(ctx, link, token, raw.RulesetID)
			rulesets[raw.RulesetID] = info
		}
		rule := ProtectionRule{
			Kind: raw.Type, Source: `ruleset "` + info.name + `"`,
			Blocks: blockingKinds[raw.Type], Bypassed: info.bypassed,
		}
		for _, c := range raw.Parameters.RequiredStatusChecks {
			if c.Context != "" {
				rule.Checks = append(rule.Checks, c.Context)
			}
		}
		out = append(out, rule)
	}
	return out, nil
}

// rulesetInfo is a ruleset's name and whether this app may bypass it.
type rulesetInfo struct {
	name     string
	bypassed bool
}

// readRulesetInfo names a ruleset and reports whether GitHub lets this app
// bypass it. A ruleset it can't read is named by id and treated as not
// bypassable, which errs toward warning.
func (p *gitHubProvider) readRulesetInfo(ctx context.Context, link registry.GitHubLink, token string, id int64) rulesetInfo {
	out := rulesetInfo{name: "#" + strconv.FormatInt(id, 10)}
	var raw struct {
		Name                 string `json:"name"`
		CurrentUserCanBypass string `json:"current_user_can_bypass"`
	}
	path := fmt.Sprintf("/repos/%s/%s/rulesets/%d?includes_parents=true", link.Owner, link.Repo, id)
	if status, err := p.getJSON(ctx, link.InstallationID, token, path, &raw); err != nil || status != http.StatusOK {
		return out
	}
	if raw.Name != "" {
		out.name = raw.Name
	}
	// "always" and "exempt" skip the rules on a direct push;
	// "pull_requests_only" bypasses only when merging a pull request.
	out.bypassed = raw.CurrentUserCanBypass == "always" || raw.CurrentUserCanBypass == "exempt"
	return out
}

// classicRules reads classic branch protection. readable is false when the
// installation lacks Administration read (403); a 404 means the branch isn't
// protected.
func (p *gitHubProvider) classicRules(ctx context.Context, link registry.GitHubLink, token, branch string) (rules []ProtectionRule, readable bool, err error) {
	type enabled struct {
		Enabled bool `json:"enabled"`
	}
	type actors struct {
		Apps []struct {
			Slug string `json:"slug"`
		} `json:"apps"`
	}
	var raw struct {
		RequiredStatusChecks *struct {
			Contexts []string `json:"contexts"`
			Checks   []struct {
				Context string `json:"context"`
			} `json:"checks"`
		} `json:"required_status_checks"`
		RequiredPullRequestReviews *struct {
			BypassPullRequestAllowances *actors `json:"bypass_pull_request_allowances"`
		} `json:"required_pull_request_reviews"`
		RequiredSignatures    *enabled `json:"required_signatures"`
		RequiredLinearHistory *enabled `json:"required_linear_history"`
		AllowForcePushes      *enabled `json:"allow_force_pushes"`
		LockBranch            *enabled `json:"lock_branch"`
		Restrictions          *actors  `json:"restrictions"`
	}
	path := fmt.Sprintf("/repos/%s/%s/branches/%s/protection", link.Owner, link.Repo, url.PathEscape(branch))
	status, body, err := p.getJSONBody(ctx, link.InstallationID, token, path, &raw)
	switch {
	case err != nil:
		return nil, false, fmt.Errorf("read branch protection: %w", err)
	case status == http.StatusNotFound:
		return nil, true, nil
	case status == http.StatusForbidden && featureNeedsPaidPlan(body):
		// GitHub won't share branch protection for a private repo on a
		// free plan.
		return nil, true, errPlanHidesRules
	case status == http.StatusForbidden:
		return nil, false, nil
	case status != http.StatusOK:
		return nil, false, fmt.Errorf("read branch protection: status %d", status)
	}
	listsApp := func(a *actors) bool {
		if a == nil {
			return false
		}
		for _, app := range a.Apps {
			if app.Slug == p.cfg.Slug {
				return true
			}
		}
		return false
	}
	add := func(kind string) *ProtectionRule {
		rules = append(rules, ProtectionRule{Kind: kind, Source: "branch protection", Blocks: blockingKinds[kind]})
		return &rules[len(rules)-1]
	}
	if rsc := raw.RequiredStatusChecks; rsc != nil {
		r := add("required_status_checks")
		r.Checks = append(r.Checks, rsc.Contexts...)
		for _, c := range rsc.Checks {
			if c.Context != "" && !slices.Contains(r.Checks, c.Context) {
				r.Checks = append(r.Checks, c.Context)
			}
		}
	}
	if pr := raw.RequiredPullRequestReviews; pr != nil {
		add("pull_request").Bypassed = listsApp(pr.BypassPullRequestAllowances)
	}
	if raw.RequiredSignatures != nil && raw.RequiredSignatures.Enabled {
		add("required_signatures")
	}
	if raw.Restrictions != nil {
		add("update").Bypassed = listsApp(raw.Restrictions)
	}
	if raw.LockBranch != nil && raw.LockBranch.Enabled {
		add("lock_branch")
	}
	if raw.RequiredLinearHistory != nil && raw.RequiredLinearHistory.Enabled {
		add("required_linear_history")
	}
	if raw.AllowForcePushes != nil && !raw.AllowForcePushes.Enabled {
		add("non_fast_forward")
	}
	return rules, true, nil
}

// getJSON GETs path with token and decodes a 200 body into out. Any other
// status is returned for the caller to interpret, with no error.
func (p *gitHubProvider) getJSON(ctx context.Context, installationID int64, token, path string, out any) (int, error) {
	status, _, err := p.getJSONBody(ctx, installationID, token, path, out)
	return status, err
}

// getJSONBody is getJSON that also returns a non-200 body, for callers that
// tell refusals apart by GitHub's message.
func (p *gitHubProvider) getJSONBody(ctx context.Context, installationID int64, token, path string, out any) (int, string, error) {
	req, err := p.tokenRequest(withRateLimitInstallation(ctx, installationID), token, http.MethodGet, path, nil)
	if err != nil {
		return 0, "", err
	}
	resp, err := p.do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, string(body), nil
	}
	return resp.StatusCode, "", json.Unmarshal(body, out)
}

// errPlanHidesRules is a rules read GitHub refused because the repo's plan
// hides them (featureNeedsPaidPlan); readBranchProtection turns it into
// BranchProtection.PlanUnavailable.
var errPlanHidesRules = errors.New("github plan hides branch rules")

// featureNeedsPaidPlan recognizes GitHub's 403 for a feature the repo's plan
// lacks: rulesets and branch protection on a private repo of a free account
// ("Upgrade to GitHub Pro or make this repository public to enable this
// feature."). GitHub declines to share the rules; a 403 for a missing
// permission reads differently and stays an unreadable answer.
func featureNeedsPaidPlan(body string) bool {
	low := strings.ToLower(body)
	return strings.Contains(low, "upgrade to github pro") ||
		strings.Contains(low, "make this repository public to enable this feature")
}

// statusError is a GitHub API call that answered outside 2xx. Its text is
// the one pagedGet has always returned.
type statusError struct {
	Path   string
	Status int
	Body   string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("GET %s: status %d: %s", e.Path, e.Status, e.Body)
}

// BlockingReasons lists, as one clause, the rules that will refuse
// GitStack's pushes: `ruleset "Protect main" requires a pull request before
// merging; branch protection requires ...`. "" when nothing blocks them.
func (b BranchProtection) BlockingReasons() string {
	blocking := b.Blocking()
	reasons := make([]string, 0, len(blocking))
	for _, r := range blocking {
		reasons = append(reasons, r.Source+" "+r.Summary())
	}
	return strings.Join(reasons, "; ")
}

// RefusesRewrite lists, as BlockingReasons does, the rules that will refuse
// a push that replaces the branch's history; "" when none will.
func (b BranchProtection) RefusesRewrite() string {
	var reasons []string
	for _, r := range b.Rules {
		switch {
		case r.Bypassed:
		case r.Kind == "non_fast_forward":
			reasons = append(reasons, r.Source+" blocks force pushes")
		case r.Blocks:
			reasons = append(reasons, r.Source+" "+r.Summary())
		}
	}
	return strings.Join(reasons, "; ")
}

// ProtectionFix is how to keep blocking rules and still land: let GitStack
// past them, and require the same checks in GitStack.
const ProtectionFix = "Let the GitStack app bypass these rules on GitHub, and require the same status checks with check() in .gitstack/policy.star so GitStack enforces them before it lands."

// Warning says, in one paragraph, that GitHub will refuse GitStack's pushes
// to the branch and why; "" when nothing blocks them.
func (b BranchProtection) Warning() string {
	reasons := b.BlockingReasons()
	if reasons == "" {
		return ""
	}
	return "GitHub will refuse GitStack's pushes to " + b.Branch + ": " + reasons + ". " + ProtectionFix
}

// IsProtectedBranchRejection reports whether a mirror push error is GitHub
// refusing the push because of branch protection (GH006) or a ruleset
// (GH013). Retrying or force-resyncing can't clear it: see
// ProtectedBranchHint.
func IsProtectedBranchRejection(errText string) bool {
	low := strings.ToLower(errText)
	for _, marker := range []string{"gh006", "gh013", "protected branch", "repository rule violations"} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

// ProtectedBranchHint explains a protected-branch rejection of branch and
// how to keep the rule and land, for the repo home banner and gs repo mirror-status.
func ProtectedBranchHint(branch string) string {
	return "GitHub's branch protection on " + branch + " refuses GitStack's pushes. " +
		"GitHub never sees a pull request or passing checks for the commits GitStack lands, so retrying won't clear it. " +
		"Let the GitStack app bypass the rule on GitHub, and require the same status checks with check() in .gitstack/policy.star so GitStack enforces them before it lands."
}
