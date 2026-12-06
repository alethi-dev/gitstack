package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"html"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/proposal"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The Landing policy section's starting policies
// (docs/design/2026-12-05-policy-star-checks.md, Policy settings): with no
// .gitstack/policy.star on the base branch, an owner picks Solo, Team,
// Agents or Open source and opens it as a review on proposal.PolicyBranch.
// Each asks for a check from the repo's first builder, or carries it
// commented out when the repo has none, and writes OWNERS_BYPASS = True.

// policySection is the Landing policy section's anchor and rail key.
const policySection = "policy"

// policyStarter is one starting policy.
type policyStarter struct {
	Key, Label, Sub string
	// head is the script's first comment; body its review(r), given the
	// check line ("check(...)," or its commented placeholder).
	head string
	body func(check string) string
}

// policyStarters are the starting policies, in the order the section
// offers them.
var policyStarters = []policyStarter{
	{Key: "solo", Label: "Solo", Sub: "Checks only",
		head: "# Solo: checks gate every land, no LGTM needed.",
		body: func(check string) string {
			return "def review(r):\n    return [\n        " + check + "\n    ]\n"
		}},
	{Key: "team", Label: "Team", Sub: "One LGTM and checks",
		head: "# Team: one LGTM from a writer, plus checks.",
		body: func(check string) string {
			return "def review(r):\n    return [\n        lgtms(1),\n        " + check + "\n    ]\n"
		}},
	{Key: "agents", Label: "Agents", Sub: "A person's LGTM on agent changes",
		head: "# Agents: a person LGTMs what an agent wrote.",
		body: func(check string) string {
			return "def review(r):\n    reqs = [\n        " + check + "\n    ]\n" +
				"    if r.agent:\n        reqs.append(lgtms(1, by = HUMANS, reason = \"agent change\"))\n    return reqs\n"
		}},
	{Key: "open-source", Label: "Open source", Sub: "Two LGTMs, the CLA in lanes",
		head: "# Open source: two LGTMs, and a contributor's lane signs the CLA.",
		body: func(check string) string {
			return "def review(r):\n    reqs = [\n        lgtms(2),\n        " + check + "\n    ]\n" +
				"    if r.is_lane:\n        reqs.append(signed(\"CLA.md\"))\n    return reqs\n"
		}},
}

// defaultStarter is the starter the section shows first.
const defaultStarter = "team"

// starterCheck is the check line a starter asks for: the first check main's
// policy would ask the repo's first builder for, else "build", by that
// builder; commented out when the repo has no builder.
func starterCheck(builders []views.RepoSettingsBuilder) string {
	if len(builders) == 0 {
		return `# check("build", by = "my-builder"),  # once the repo has a builder`
	}
	b := builders[0]
	name := "build"
	if len(b.UsedBy) > 0 {
		name = b.UsedBy[0]
	}
	return "check(" + strconv.Quote(name) + ", by = " + strconv.Quote(b.Name) + "),"
}

// starterScript is starter's .gitstack/policy.star with check.
func starterScript(st policyStarter, check string) string {
	return st.head + "\n\n" +
		"# Repo owners may land a review before it meets these rules.\nOWNERS_BYPASS = True\n\n" +
		st.body(check)
}

// starterByKey is the starter named key.
func starterByKey(key string) (policyStarter, bool) {
	for _, st := range policyStarters {
		if st.Key == key {
			return st, true
		}
	}
	return policyStarter{}, false
}

// policyCodeLines is src as the section draws it, one HTML line each,
// highlighted as Starlark when the highlighter can, else escaped.
func policyCodeLines(src []byte) []string {
	sum := sha256.Sum256(src)
	if lines, ok := SharedHighlightCache().HighlightLines("policy:"+hex.EncodeToString(sum[:]), policyscript.Path, src); ok {
		return trimLastEmpty(lines)
	}
	plain := strings.Split(string(src), "\n")
	for i, l := range plain {
		plain[i] = html.EscapeString(l)
	}
	return trimLastEmpty(plain)
}

// trimLastEmpty drops the empty line after a final newline.
func trimLastEmpty(lines []string) []string {
	if n := len(lines); n > 0 && lines[n-1] == "" {
		return lines[:n-1]
	}
	return lines
}

// fillPolicyCode adds to p what the section shows of the script: with one
// on the base branch, the script itself; without, the starting policies,
// each with the repo's first builder's check (builders is nil when the
// server runs none), and the outcome of the last Open as review from q.
func fillPolicyCode(p *views.RepoSettingsPolicy, rec *registry.Repo, script []byte, builders *views.RepoSettingsBuilders, q url.Values) {
	if script != nil {
		p.ScriptLines = policyCodeLines(script)
		return
	}
	var list []views.RepoSettingsBuilder
	if builders != nil {
		list = builders.Builders
	}
	check := starterCheck(list)
	p.StarterAction = repoSettingsPath(rec.Namespace, rec.Name) + "/policy/starter"
	p.StarterNoBuilder = len(list) == 0
	p.StarterBuildersURL = "#" + buildersSection
	if builders == nil {
		p.StarterBuildersURL = ""
	}
	pick := q.Get("starter")
	if _, ok := starterByKey(pick); !ok {
		pick = defaultStarter
	}
	for _, st := range policyStarters {
		p.Starters = append(p.Starters, views.RepoPolicyStarter{Key: st.Key, Label: st.Label, Sub: st.Sub,
			Lines: policyCodeLines([]byte(starterScript(st, check))), Picked: st.Key == pick})
	}
	if q.Get("section") != policySection {
		return
	}
	if id := q.Get("opened"); reviewIDRe.MatchString(id) {
		p.Opened, p.OpenedURL = id, repoReviewURL(rec.Namespace, rec.Name, id)
	}
	p.StarterError = policyStarterErrMessage(q.Get("policy_err"), rec.BaseBranch())
}

// policyStarterErrMessage is the words for an Open as review refusal code.
func policyStarterErrMessage(code, branch string) string {
	switch code {
	case "":
		return ""
	case "no_change":
		return "The open policy review already proposes this policy."
	case "exists":
		return branch + " has a .gitstack/policy.star now. Reload to see it."
	case "empty_repo":
		return branch + " has no commits yet, so there is nothing to start a review from."
	case "bad_form":
		return "Pick a starting policy."
	}
	return "Could not open the review. Try again."
}

// handleRepoPolicyStarter serves POST /{ns}/{name}/settings/policy/starter:
// open the picked starting policy as a review on proposal.PolicyBranch.
// The script is made here again from the starter's name, never taken from
// the form.
func (s *Server) handleRepoPolicyStarter(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.repoAccessManager(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.redirectRepoPolicy(w, r, rec, url.Values{"policy_err": {"bad_form"}})
		return
	}
	st, ok := starterByKey(r.PostFormValue("starter"))
	if !ok {
		s.redirectRepoPolicy(w, r, rec, url.Values{"policy_err": {"bad_form"}})
		return
	}
	var list []views.RepoSettingsBuilder
	if b := s.repoSettingsBuilders(r.Context(), rec); b != nil {
		list = b.Builders
	}
	script := starterScript(st, starterCheck(list))
	res, err := s.proposePolicyScript(r.Context(), rec, []byte(script), "Start the landing policy: "+st.Label, viewer)
	q := url.Values{"starter": {st.Key}}
	switch {
	case err == nil:
		s.auditRepoSettings(r, viewer, "repo.policy.propose", rec, map[string]any{"review_id": res.ReviewID, "starter": st.Key})
		q.Set("opened", res.ReviewID)
	case errors.Is(err, proposal.ErrNoChange):
		q.Set("policy_err", "no_change")
	case errors.Is(err, proposal.ErrPolicyExists):
		q.Set("policy_err", "exists")
	case errors.Is(err, proposal.ErrNoBaseCommit):
		q.Set("policy_err", "empty_repo")
	default:
		log.ErrorContext(r.Context(), "ui repo settings policy starter", "repo", rec.QualifiedName(), "err", err)
		q.Set("policy_err", "internal")
	}
	s.redirectRepoPolicy(w, r, rec, q)
}

// proposePolicyScript runs the proposal and mirrors its branch move.
func (s *Server) proposePolicyScript(ctx context.Context, rec *registry.Repo, script []byte, title string, requestedBy *users.User) (proposal.Result, error) {
	if err := gsrepo.Validate(rec.Namespace, rec.Name); err != nil {
		return proposal.Result{}, err
	}
	res, err := proposal.ProposePolicyScript(ctx, s.opts.Settings, rec, script, title, requestedBy)
	if err != nil {
		return res, err
	}
	s.enqueueProposalMirror(ctx, rec, res)
	return res, nil
}

// redirectRepoPolicy sends the caller back to the Landing policy section
// with q (an ?opened= or ?policy_err= outcome) routed to it.
func (s *Server) redirectRepoPolicy(w http.ResponseWriter, r *http.Request, rec *registry.Repo, q url.Values) {
	q.Set("section", policySection)
	s.redirectRepoSettingsTarget(w, r, rec, q.Encode(), policySection)
}
