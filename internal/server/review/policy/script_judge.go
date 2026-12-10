package policy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// The policy.star judge: EvaluateApprovals hands it the requirements the
// script returned, and it counts the review's LGTMs and requested
// reviewers against them (docs/design/2026-12-03-policy-star.md,
// "Verdicts"). The script never sees LGTMs, so a new LGTM only re-judges.

// LGTM client kinds the judge reads (projection.LGTM.ClientKind): an LGTM
// given with an agent's token, and one the server wrote. Anything else is
// a person's.
const (
	clientKindAgent  = "agent"
	clientKindSystem = "system"
)

// UnmetRequirement is one thing a review lacks under its policy.star, or
// the review's own new policy.star failing (the self-check).
type UnmetRequirement struct {
	// Code is policy_blocked, owners_approval_required, no_lgtm or
	// reviewers_pending.
	Code string
	// Requirement is the script's requirement; nil for the hard-coded
	// owner rule (an owner-controlled file changed) and the self-check.
	Requirement *policyscript.Requirement
	// Phrase is how Missing lists it: "needs 1 more LGTM (1 of 2,
	// humans)", "waiting on dev2", a block's message.
	Phrase string
	// lead is the land refusal's lead sentence when it comes first, ""
	// for Phrase; action is its required_action, "" for the code's.
	lead, action string
	// have and need are an lgtms requirement's counts, for
	// ApprovalStatus.LGTMs and Needed; counted says they are set.
	have, need int
	counted    bool
	// named is its Name, Key, Detail and Source as a Need, when the
	// Phrase alone can't say them (a block's path, where a script fails).
	named Need
	// unmeetable: no one but the authors could meet it.
	unmeetable bool
}

// codeRank orders a script verdict's codes: the first unmet requirement in
// this order is ApprovalStatus.Code.
var codeRank = map[string]int{CodePolicyBlocked: 0, CodeOwnersApproval: 1, CodeNoLGTM: 2, CodeReviewersPending: 3}

// isCanceled reports whether err is a canceled or timed-out wait or run,
// which says nothing about the script.
func isCanceled(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

var errNoScriptResult = errors.New(policyscript.Path + " was not run for the review")

// runScript is in.Script's result; a nil func is an error, since the file
// has a script and nothing judged it.
func (in ApprovalInput) runScript() (policyscript.Result, error) {
	if in.Script == nil {
		return policyscript.Result{}, errNoScriptResult
	}
	res, err := in.Script()
	if err == nil {
		err = signedConflict(res)
	}
	return res, err
}

// warnings are res's warn() messages in order, listed, as text and as
// needs.
func warnings(res policyscript.Result) ([]string, []Need) {
	var ns []Need
	for _, r := range res.Requirements {
		if r.Kind == policyscript.KindWarn {
			ns = append(ns, messageNeed(r))
		}
	}
	ns = listed(ns, " warnings")
	if len(ns) == 0 {
		return nil, nil
	}
	texts := make([]string, len(ns))
	for i, n := range ns {
		texts[i] = n.Text
	}
	return texts, ns
}

// messageNeed is a block's or warn's need: its message names it, its
// path is what it is about.
func messageNeed(r policyscript.Requirement) Need {
	n := Need{Text: r.Message, Name: upperFirst(r.Message), Key: r.Path, Detail: r.Detail, Always: r.Always}
	if r.Path != "" {
		n.Text += ": " + r.Path
	}
	return n
}

// asNeed is u as a Need.
func (u UnmetRequirement) asNeed() Need {
	n := u.named
	n.Text, n.Block = u.Phrase, u.Code == CodePolicyBlocked
	n.Always = u.Requirement != nil && u.Requirement.Always
	n.Groups = u.groups()
	return n
}

// groups are the groups u asks LGTMs of: an lgtms requirement's owners
// and named groups, or the owners for the owner rule. A built-in group
// any approver is in (WRITERS, HUMANS, AGENTS) names none.
func (u UnmetRequirement) groups() []string {
	if u.Requirement == nil {
		if u.Code == CodeOwnersApproval {
			return []string{policyscript.GroupOwners}
		}
		return nil
	}
	if u.Requirement.Kind != policyscript.KindLGTMs {
		return nil
	}
	var out []string
	for _, g := range u.Requirement.By {
		switch {
		case g.Builtin == policyscript.GroupOwners:
			out = append(out, policyscript.GroupOwners)
		case g.Builtin == "" && g.Name != "":
			out = append(out, g.Name)
		}
	}
	return out
}

// selfCheck is the unmet requirement of a review whose own policy.star
// fails on itself (decision 10).
func selfCheck(err error) UnmetRequirement {
	n := Need{Name: "Policy script fails"}
	scriptPlace(&n, err, false)
	return UnmetRequirement{
		Code:   CodePolicyBlocked,
		Phrase: "this review's policy.star fails: " + err.Error(),
		action: "fix the review's " + policyscript.Path,
		named:  n,
	}
}

// scriptJudge judges one review's script result.
type scriptJudge struct {
	in      ApprovalInput
	authors []string
	// unknownPusher: no LGTM counts (UnknownPusher).
	unknownPusher bool
	// agentOnly are the authors who pushed content only with an agent
	// token (AgentOnlyAuthors), whose own LGTM given as a person a
	// self = True requirement counts; selfApproved are those whose LGTM
	// some requirement counted so.
	agentOnly    []string
	selfApproved []string
	// members caches custom groups' ULIDs by their handles.
	members map[string][]string
	// groups are the script's named groups, which a review can request.
	groups  []policyscript.Group
	waiting []string
	waited  bool
}

// judgeScript fills st, already counted and past the bypass, from the
// script's result res. soleOwner: the caller's land needs no owner LGTM
// on a change to an owner-controlled file (soleOwnerFix).
func judgeScript(st ApprovalStatus, in ApprovalInput, res policyscript.Result, authors []string, soleOwner bool) (ApprovalStatus, error) {
	st.Script = true
	st.Warnings, st.WarnNeeds = warnings(res)
	if in.TouchesPolicy != nil {
		touches, err := in.TouchesPolicy()
		if err != nil {
			return ApprovalStatus{}, err
		}
		st.PolicyFileChange = touches
	}
	if cla := SignedPath(res); cla != "" && !st.PolicyFileChange {
		// The agreement file is owner-controlled, as the cla key's is.
		// Whether the review changes it is read from the change facts the
		// script ran on, so every surface agrees with the land gate.
		paths, err := []string(nil), errNoChangedFiles
		if in.ScriptPaths != nil {
			paths, err = in.ScriptPaths()
		}
		st.PolicyFileChange = err != nil || slices.Contains(paths, cla)
	}
	st.Lane = in.Review != nil && refs.IsLaneKey(in.Review.BranchName)
	unmet := st.Unmet
	switch {
	case !st.PolicyFileChange || (!st.UnknownPusher && HasActiveOwnerLGTM(in.LGTMs, in.Repo, in.OrgMembers, authors)):
	case soleOwner:
		st.SoleOwnerFix = true
	default:
		st.OwnerLGTMNeeded = true
		lead := "changes to owner-controlled .gitstack policy require an owner LGTM"
		if st.Lane {
			lead = "changes to owner-controlled .gitstack policy, .github or Buildkite pipeline files from a contributor's lane require an owner LGTM"
		}
		unmet = append(unmet, UnmetRequirement{
			Code: CodeOwnersApproval, Phrase: "needs an owner's LGTM", lead: lead,
			unmeetable: st.UnknownPusher || onlyAuthorsOwn(in.Repo, in.OrgMembers, in.OrgMembersUnread, authors),
		})
	}
	j := &scriptJudge{in: in, authors: authors, unknownPusher: st.UnknownPusher, members: map[string][]string{}, groups: res.Groups,
		agentOnly: AgentOnlyAuthors(in.Review, in.PRAuthors)}
	maxN := 0
	for i := range res.Requirements {
		r := &res.Requirements[i]
		if r.Kind == policyscript.KindLGTMs {
			maxN = max(maxN, r.N)
		}
		u, met := j.judge(*r)
		if met {
			continue
		}
		u.Requirement = r
		switch r.Kind {
		case policyscript.KindBlock:
			u.Code = CodePolicyBlocked
		case policyscript.KindLGTMs:
			u.Code = CodeNoLGTM
			if ownersGroup(r.By) {
				u.Code = CodeOwnersApproval
				st.OwnerLGTMNeeded = true
			}
		case policyscript.KindReviewers:
			u.Code = CodeReviewersPending
		default:
			u.Code = CodeNoLGTM
		}
		unmet = append(unmet, u)
	}
	unmet = dropImplied(unmet)
	slices.SortStableFunc(unmet, func(a, b UnmetRequirement) int { return codeRank[a.Code] - codeRank[b.Code] })
	st.Unmet = unmet
	if j.waited {
		st.Waiting = j.waiting
	}
	st.Needed = maxN
	var counts *UnmetRequirement
	for i := range unmet {
		u := &unmet[i]
		st.Unmeetable = st.Unmeetable || u.unmeetable
		if u.counted && (counts == nil || (counts.Code != CodeNoLGTM && u.Code == CodeNoLGTM)) {
			counts = u
		}
	}
	st.SelfApproved = j.selfApproved
	if counts != nil {
		st.LGTMs, st.Needed = counts.have, counts.need
		if counts.Code == CodeNoLGTM && counts.Requirement != nil {
			st.Rule = counts.Requirement.Label()
		}
	} else {
		// The counted LGTMs are the writers' other than the authors',
		// and the authors' own that counted as self-approvals.
		st.LGTMs += len(j.selfApproved)
	}
	if len(unmet) > 0 {
		st.Code = unmet[0].Code
	}
	return st, nil
}

// dropImplied leaves out an unmet lgtms(n) from anyone, without a reason,
// that another unmet LGTM need already covers: one asking for at least n
// LGTMs from narrower groups, or the built-in owner LGTM when n is 1. Any
// LGTM that counts for the narrower need counts for anyone's too, so
// listing both reads as two LGTMs owed when one would do. Of two equal
// needs from anyone, the first stays.
func dropImplied(unmet []UnmetRequirement) []UnmetRequirement {
	implies := func(v, u *UnmetRequirement) bool {
		if v.Requirement == nil {
			return v.Code == CodeOwnersApproval && u.need <= 1
		}
		// An LGTM that meets a self = True need may be its author's,
		// which a need from anyone never counts.
		return v.Requirement.Kind == policyscript.KindLGTMs && !v.Requirement.Self && v.need >= u.need
	}
	out := make([]UnmetRequirement, 0, len(unmet))
	for i := range unmet {
		u := &unmet[i]
		drop := false
		if r := u.Requirement; r != nil && r.Kind == policyscript.KindLGTMs && r.Reason == "" && byAnyone(r.By) {
			for j := range unmet {
				v := &unmet[j]
				if j == i || !implies(v, u) {
					continue
				}
				// Two needs from anyone that cover each other: keep the first.
				if v.Requirement != nil && byAnyone(v.Requirement.By) && v.need == u.need && j > i {
					continue
				}
				drop = true
				break
			}
		}
		if !drop {
			out = append(out, *u)
		}
	}
	return out
}

// byAnyone reports whether by admits every approver: no groups, or only
// WRITERS.
func byAnyone(by []policyscript.Group) bool {
	return !slices.ContainsFunc(by, func(g policyscript.Group) bool { return g.Builtin != policyscript.GroupWriters })
}

// ownersGroup reports whether by includes OWNERS.
func ownersGroup(by []policyscript.Group) bool {
	return slices.ContainsFunc(by, func(g policyscript.Group) bool { return g.Builtin == policyscript.GroupOwners })
}

// judge evaluates one requirement: met, or what is unmet (Code and
// Requirement left for the caller). check and signed are met here; their
// own gates judge them.
func (j *scriptJudge) judge(r policyscript.Requirement) (UnmetRequirement, bool) {
	switch r.Kind {
	case policyscript.KindLGTMs:
		have := j.count(r.By, r.Self)
		if have >= r.N {
			return UnmetRequirement{}, true
		}
		u := UnmetRequirement{have: have, need: r.N, counted: true}
		u.unmeetable = j.unknownPusher || have+j.available(r.By, r.Self) < r.N
		u.Phrase = lgtmsPhrase(r, have)
		return u, false
	case policyscript.KindReviewers:
		if w := j.waitingOn(); len(w) > 0 {
			phrase := "waiting on " + strings.Join(w, ", ") + parens(r.Reason)
			return UnmetRequirement{Phrase: phrase, lead: "waiting on requested reviewers: " + strings.Join(w, ", ") + parens(r.Reason)}, false
		}
		return UnmetRequirement{}, true
	case policyscript.KindAnyOf, policyscript.KindAllOf:
		return j.nested(r)
	case policyscript.KindBlock:
		n := messageNeed(r)
		return UnmetRequirement{Phrase: n.Text, named: n}, false
	case policyscript.KindCheck, policyscript.KindSigned, policyscript.KindWarn:
		return UnmetRequirement{}, true
	}
	// A kind this judge does not know: fail closed.
	return UnmetRequirement{Phrase: "unknown requirement " + r.String()}, false
}

// nested judges any_of and all_of. An unmet any_of lists every child it
// could take ("... or ..."), an unmet all_of the children it lacks
// ("... and ..."); its counts are the any_of child nearest to met, or the
// all_of's first unmet lgtms.
func (j *scriptJudge) nested(r policyscript.Requirement) (UnmetRequirement, bool) {
	anyOf := r.Kind == policyscript.KindAnyOf
	var (
		out     UnmetRequirement
		phrases []string
		unmet   int
	)
	out.unmeetable = anyOf
	for _, c := range r.Children {
		cu, met := j.judge(c)
		if met {
			if anyOf {
				return UnmetRequirement{}, true
			}
			continue
		}
		unmet++
		phrases = append(phrases, cu.Phrase)
		if anyOf {
			out.unmeetable = out.unmeetable && cu.unmeetable
		} else {
			out.unmeetable = out.unmeetable || cu.unmeetable
		}
		if cu.counted && (!out.counted || (anyOf && cu.need-cu.have < out.need-out.have)) {
			out.have, out.need, out.counted = cu.have, cu.need, true
		}
	}
	if unmet == 0 {
		// all_of with every child met, or an empty any_of/all_of: an empty
		// all_of asks for nothing, an empty any_of offers nothing to meet.
		if anyOf && len(r.Children) == 0 {
			return UnmetRequirement{Phrase: "any_of() with nothing to meet", unmeetable: true}, false
		}
		return UnmetRequirement{}, true
	}
	sep := " and "
	if anyOf {
		sep = " or "
	}
	out.Phrase = strings.Join(phrases, sep)
	if r.Reason != "" {
		out.Phrase = r.Reason + ": " + out.Phrase
	}
	return out, false
}

// lgtmsPhrase words an unmet lgtms(n): "needs an LGTM (humans)", "needs 1
// more LGTM (1 of 2, review engine)", "needs an owner's LGTM (review
// engine)". The label is the reason, else the groups but WRITERS (and,
// for an owner's LGTM, OWNERS, which the phrase already names).
func lgtmsPhrase(r policyscript.Requirement, have int) string {
	owners := ownersGroup(r.By)
	label := r.Label()
	if owners && r.Reason == "" {
		var names []string
		for _, g := range r.By {
			if g.Builtin != policyscript.GroupWriters && g.Builtin != policyscript.GroupOwners {
				names = append(names, g.Label())
			}
		}
		label = strings.Join(names, ", ")
	}
	n := r.N - have
	switch {
	case owners && have == 0 && r.N == 1:
		return "needs an owner's LGTM" + parens(label)
	case owners:
		return fmt.Sprintf("needs %d more owner %s (%d of %d%s)", n, plural(n, "LGTM", "LGTMs"), have, r.N, commaLabel(label))
	case have == 0 && r.N == 1:
		return "needs an LGTM" + parens(label)
	}
	return fmt.Sprintf("needs %d more %s (%d of %d%s)", n, plural(n, "LGTM", "LGTMs"), have, r.N, commaLabel(label))
}

// count is how many active LGTMs count for by: from approvers the policy
// counts (ApprovalInput.counts), none of them an author, in every group.
// An agent token's LGTM is its account's, so an agent of the author's own
// account is the author. With self (self = True) an author's own LGTM
// counts when it is a self-approval (selfApproves). With an unknown
// pusher none counts.
func (j *scriptJudge) count(by []policyscript.Group, self bool) int {
	if j.unknownPusher {
		return 0
	}
	n := 0
	for reviewer, l := range j.in.LGTMs {
		if l.Status != "active" || l.ClientKind == clientKindSystem || j.excluded(reviewer, &l, self) || !j.in.counts(reviewer) {
			continue
		}
		if j.inGroups(by, reviewer, &l) {
			n++
			if containsULID(j.authors, reviewer) && !containsULID(j.selfApproved, reviewer) {
				j.selfApproved = append(j.selfApproved, reviewer)
			}
		}
	}
	return n
}

// available counts the approvers other than the authors (but for an
// agent-only author, under self), and other than those count already
// counted, who could still give an LGTM that counts for by: whether it would be a human's or an agent's is unknown, so HUMANS and
// AGENTS admit anyone. An LGTM that doesn't count (an agent's where HUMANS
// is asked) leaves its reviewer available: they can give it again.
func (j *scriptJudge) available(by []policyscript.Group, self bool) int {
	n := 0
	for _, ulid := range Approvers(j.in.Repo, j.in.OrgMembers) {
		if j.excluded(ulid, nil, self) {
			continue
		}
		if l, ok := j.in.LGTMs[ulid]; ok && l.Status == "active" && l.ClientKind != clientKindSystem && j.inGroups(by, ulid, &l) {
			continue
		}
		if j.inGroups(by, ulid, nil) {
			n++
		}
	}
	return n
}

// inGroups reports whether reviewer is in every group of by (WRITERS when
// by is empty). l is their LGTM, nil when asking whether a future one
// could count.
func (j *scriptJudge) inGroups(by []policyscript.Group, reviewer string, l *projection.LGTM) bool {
	for _, g := range by {
		switch g.Builtin {
		case policyscript.GroupWriters:
			// Every counted approver is a writer.
		case policyscript.GroupOwners:
			if !isOwnerULID(j.in.Repo, j.in.OrgMembers, reviewer) {
				return false
			}
		case policyscript.GroupHumans:
			if l != nil && l.ClientKind == clientKindAgent {
				return false
			}
		case policyscript.GroupAgents:
			if l != nil && l.ClientKind != clientKindAgent {
				return false
			}
		case "":
			if !containsULID(j.groupMembers(g), reviewer) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// groupMembers resolves a custom group's handles to ULIDs with
// in.ResolveUser; a handle with no account matches no one.
func (j *scriptJudge) groupMembers(g policyscript.Group) []string {
	key := strings.Join(g.Handles, "\x00")
	if m, ok := j.members[key]; ok {
		return m
	}
	m := []string{}
	for _, h := range g.Handles {
		ulid, ok := h, true
		if j.in.ResolveUser != nil {
			ulid, _, ok = j.in.ResolveUser(h)
		}
		if ok && ulid != "" {
			m = append(m, ulid)
		}
	}
	j.members[key] = m
	return m
}

// waitingOn is waitingReviewers, once: none with an unknown pusher, whom
// no LGTM can count for.
func (j *scriptJudge) waitingOn() []string {
	if !j.waited {
		j.waited = true
		if j.in.Review != nil && !j.unknownPusher {
			j.waiting = waitingReviewers(j.in, j.authors, j.groups)
		}
	}
	return j.waiting
}
