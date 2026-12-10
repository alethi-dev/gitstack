package policy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The approval evaluator: the one answer to "does this review meet the
// repo's approval policy, for this caller". The land gate, automerge, the
// review page, the dashboard, the stacks page, and gs stack all ask it, so
// they cannot disagree. The writer-lands-only-their-own-reviews rule
// (CanLandReview) is separate and unchanged.

// Approval codes. no_lgtm and owners_approval_required predate the policy
// file and keep their meaning; the other two are new.
const (
	CodeNoLGTM           = "no_lgtm"
	CodeReviewersPending = "reviewers_pending"
	CodeOwnersApproval   = "owners_approval_required"
	CodePolicyInvalid    = "policy_invalid"
	// CodePolicyUnavailable: the policy files could not be read (a git
	// failure), so no one can tell whether the review is approved. Display
	// surfaces only; the land gate fails the land instead.
	CodePolicyUnavailable = "policy_unavailable"
	// CodePolicyBlocked: policy.star returned block(message) for the
	// review, or the review's own new policy.star fails on it.
	CodePolicyBlocked = "policy_blocked"
)

// Approver is who a land is evaluated for. A nil *Approver is automerge (or
// any system actor): no owner bypass applies.
type Approver struct {
	ULID    string
	IsAdmin bool
	// OrgRoles are the approver's org roles by org handle
	// (users.User.OrgMemberships): an owner or admin of the org that owns
	// the repo owns it.
	OrgRoles map[string]string
	// Agent: the caller used an agent's token (gs login --agent), which a
	// policy.star with AGENTS_BYPASS = False holds to the rules.
	Agent bool
}

// ApproverOf is u as an Approver, nil for nil (signed out).
func ApproverOf(u *users.User) *Approver {
	if u == nil {
		return nil
	}
	return &Approver{ULID: u.ULID, IsAdmin: u.IsAdmin, OrgRoles: u.OrgMemberships}
}

// owns reports whether a owns rec (ownsRepo), or is a site admin, who may
// do what an owner may.
func (a *Approver) owns(rec *registry.Repo) bool {
	if a == nil || rec == nil || a.ULID == "" {
		return false
	}
	return a.IsAdmin || ownsRepo(rec, a.ULID, a.OrgRoles[rec.Namespace])
}

// ApprovalInput is one review as the approval policy sees it.
type ApprovalInput struct {
	Repo   *registry.Repo
	Review *store.Review
	// LGTMs is the review's LGTM state keyed by reviewer ULID.
	LGTMs map[string]projection.LGTM
	// ResolveUser maps a requested-reviewer entry to a user. Entries are
	// meant to be ULIDs, but gs review reviewers --add stores what was
	// typed, usually a handle. Nil treats every entry as a ULID.
	ResolveUser func(entry string) (ulid, handle string, ok bool)
	// OrgMembers are the members of the org that owns Repo whose LGTM
	// counts (OrgApprovers), with their roles: an org member can write to
	// the org's repos, so the policy counts them as it does a write
	// collaborator, and an org owner or admin owns them. Nil for a
	// personal repo.
	OrgMembers []registry.OrgMember
	// OrgMembersUnread is set when the org's member list could not be
	// read: OrgMembers may then leave out an owner or admin, so no one is
	// taken to be the repo's only owner (onlyAuthorsOwn).
	OrgMembersUnread bool
	// TouchesPolicy reports whether the review changes an owner-controlled
	// file (ReviewTouchesOwnersFile). It is called at most once, and only
	// when the answer matters. Nil means it does not touch one.
	TouchesPolicy func() (bool, error)
	// PRAuthors are the accounts linked to the GitHub user who wrote the
	// pull request Review mirrors or was ejected from (PRAuthors.Lookup).
	// They count as its author with Review.AuthorULID (ReviewAuthors), so
	// their LGTM never counts on it. Nil for a native review.
	PRAuthors []string
	// Script is the review's policy.star result (ScriptRequirements on
	// ScriptInput), called at most once and only when the File has a
	// script and the caller does not bypass it. The caller runs it, so the
	// evaluator needs no context. A nil Script under a File with a script,
	// or one returning ErrChangeUnavailable, blocks the review with
	// policy_unavailable. ScriptFuncs builds it and NewScript.
	Script func() (policyscript.Result, error)
	// NewScript is the review's own policy.star, as the review changes
	// it, run on the review itself (decision 10). has is false when the
	// review does not change policy.star; err is its compile or run
	// error (ErrChangeUnavailable: policy_unavailable). Called at most
	// once, when the caller does not bypass. Nil means the review does not
	// change it.
	NewScript func() (result policyscript.Result, has bool, err error)
	// ScriptPaths lists the paths the review's change facts (the ones
	// Script ran on) say it changes, both sides of a rename: the judge
	// reads whether the review changes its signed() file from them. Nil,
	// like an error, counts as changing it.
	ScriptPaths func() ([]string, error)
	// ScriptFix: the land the review is judged for changes
	// policyscript.Path (some review of its batch does), so it may be the
	// fix to a policy.star that fails on the review. Only then may a repo
	// owner or site admin land past that failure, under the default
	// rules; never through a contributor's lane or a pull request's
	// review, whose own signed() the failing script would have named.
	ScriptFix bool
}

// ApprovalStatus is the approval policy's verdict on one review for one
// caller.
type ApprovalStatus struct {
	// Code is the first unmet rule, "" when the review is approved:
	// policy_blocked, then owners_approval_required, then (under a
	// policy.star) no_lgtm, then reviewers_pending. policy_invalid and
	// policy_unavailable stand alone.
	Code string
	// Bypassed: the caller is an owner (or site admin) whom the policy
	// lets land without approval.
	Bypassed bool
	// LGTMs counts active LGTMs from writers (org members among them) or
	// owners other than the author. Under a policy.star LGTMs and Needed
	// are the counts of the first unmet lgtms requirement (a no_lgtm one
	// first), else all counted LGTMs and the largest top-level lgtms(n);
	// without one Needed is 0.
	LGTMs, Needed int
	// Rule is the label of the no_lgtm requirement that set Needed.
	Rule string
	// Waiting are the handles of requested reviewers who can approve and
	// have not, when the policy.star asks for reviewers().
	Waiting []string
	// OwnerLGTMNeeded: the review changes an owner-controlled file, or
	// its policy.star asks for an owner's LGTM, and no owner other than
	// the author has approved it.
	OwnerLGTMNeeded bool
	// PolicyFileChange: the owner LGTM is needed because the review
	// changes an owner-controlled file.
	PolicyFileChange bool
	// SoleOwnerFix: the review changes an owner-controlled file and has no
	// owner's LGTM, but the caller is the repo's only owner and wrote it,
	// so their land needs none (soleOwnerFix). The rest of the policy
	// still applies.
	SoleOwnerFix bool
	// Lane: the review is in a contributor's lane, where .github and the
	// Buildkite pipeline files are owner-controlled too
	// (LaneOwnerControlledDirs, LaneOwnerControlledPaths).
	Lane bool
	// Invalid is the policy file's error, for policy_invalid.
	Invalid string
	// InvalidErr is the policy.star failure behind Invalid, when that is
	// what it is, for where it fails.
	InvalidErr error
	// ScriptFailed: the policy_invalid is policy.star failing on this
	// review, or not compiling, which only a repo owner's land that fixes
	// it gets past (ApprovalInput.ScriptFix).
	ScriptFailed bool
	// Unmeetable: no one but the author could give what the review still
	// lacks (no other owner for its owner LGTM, or too few other writers,
	// org members and owners left for its LGTMs), so it can't be approved as the repo
	// stands and automerge would wait forever. Only an owner who may land
	// past the policy can land it.
	Unmeetable bool
	// UnknownPusher: GitStack can't tell who pushed some of the review's
	// pull request content (UnknownPusher), so no LGTM counts on it.
	UnknownPusher bool
	// SelfApproved are the authors whose own LGTM, given as a person on
	// what their agent pushed, a self = True requirement counted, in the
	// order the judge met them (docs/design/2026-12-08-agent-authored-reviews.md).
	SelfApproved []string
	// OwnersBypass: the policy lets a repo owner land past it (no
	// policy.star, or one that leaves OWNERS_BYPASS on); with it off,
	// only a site admin can.
	OwnersBypass bool
	// AgentsBypass: the policy lets an owner's or site admin's agent
	// token bypass as its account does (no policy.star, or one that
	// leaves AGENTS_BYPASS on).
	AgentsBypass bool
	// Script: the verdict judged the File's policy.star.
	Script bool
	// Unmet lists what the review lacks under its policy.star, in Code
	// order. Without a script it holds only the self-check's
	// policy_blocked, when the review's own policy.star fails.
	Unmet []UnmetRequirement
	// Warnings are the script's warn() messages, at most maxListed; they
	// never block. WarnNeeds are the same split as Needs splits a need.
	Warnings  []string
	WarnNeeds []Need
}

// UnknownPusher reports whether rev is or was mirrored from a pull request
// and GitStack can't tell who pushed content to one of its patchsets: no
// webhook named the push (Patchset.PushedByGitHubID is 0), or it came
// from a GitHub account with no GitStack account that is not the PR's
// author. Anyone who can push to the PR's head branch on GitHub may have
// pushed it, every writer and owner among them, so no LGTM can be told
// apart from its pusher's. A rebase the server made is not new content.
func UnknownPusher(rev *store.Review) bool {
	if rev == nil || (rev.Origin != prOrigin && rev.OriginAuthorID == 0 && rev.OriginAuthor == "") {
		return false
	}
	for _, ps := range rev.Patchsets {
		if ps.Kind == store.PatchsetKindRebase || ps.PushedByULID != refs.SystemULID {
			continue
		}
		if ps.PushedByGitHubID == 0 || ps.PushedByGitHubID != rev.OriginAuthorID {
			return true
		}
	}
	return false
}

// prOrigin is store.Review.Origin for a review mirrored from a pull request.
const prOrigin = "github-pr"

// Approved reports whether the review meets the policy for the caller.
func (s ApprovalStatus) Approved() bool { return s.Code == "" }

// MoreLGTMs is how many more LGTMs the review needs.
func (s ApprovalStatus) MoreLGTMs() int {
	if s.LGTMs >= s.Needed {
		return 0
	}
	return s.Needed - s.LGTMs
}

// Missing lists what the review still needs, one short phrase each, in
// code order: "needs 1 more LGTM (1 of 2)", "waiting on dev2", "needs an
// owner's LGTM". At most maxListed lines; empty when approved.
func (s ApprovalStatus) Missing() []string {
	needs := s.Needs()
	if len(needs) == 0 {
		return nil
	}
	out := make([]string, len(needs))
	for i, n := range needs {
		out[i] = n.Text
	}
	return out
}

// maxListed caps the needs and the warnings a review lists, so a script
// that returns a thousand blocks can't fill its page and every response
// about it; the last line counts the rest.
const maxListed = 20

// listed is ns cut to maxListed, the last "and N more<what>", a block if a
// block is among the rest; and each named (named).
func listed(ns []Need, what string) []Need {
	if len(ns) > maxListed {
		rest := ns[maxListed-1:]
		more := Need{
			Text:  fmt.Sprintf("and %d more%s", len(rest), what),
			Name:  fmt.Sprintf("%d more%s", len(rest), what),
			Block: slices.ContainsFunc(rest, func(n Need) bool { return n.Block }),
		}
		ns = append(ns[:maxListed-1:maxListed-1], more)
	}
	for i := range ns {
		named(&ns[i])
	}
	return ns
}

func (s ApprovalStatus) needs() []Need {
	if s.Code == CodePolicyInvalid {
		if s.ScriptFailed && s.Invalid != "" {
			// Where the script fails: the one thing to fix.
			n := Need{Text: "the landing policy fails: " + s.Invalid, Name: "Landing policy broken"}
			scriptPlace(&n, s.InvalidErr, true)
			return []Need{n}
		}
		return []Need{{Text: "the landing policy is invalid", Name: "Landing policy invalid", Key: PolicyPath, Detail: s.Invalid}}
	}
	if s.Code == CodePolicyUnavailable {
		return []Need{{Text: "can't read the landing policy, try again"}}
	}
	if s.Code == "" {
		return nil
	}
	var out []Need
	for _, u := range s.Unmet {
		if u.Code == CodePolicyBlocked {
			out = append(out, u.asNeed())
		}
	}
	if s.UnknownPusher {
		// No LGTM can meet what it lacks, so that is all there is to say.
		if len(out) == 0 || s.lacksApproval() {
			out = append(out, Need{Text: unknownPusherPhrase})
		}
		return out
	}
	if s.Script {
		for _, u := range s.Unmet {
			if u.Code != CodePolicyBlocked {
				out = append(out, u.asNeed())
			}
		}
		return out
	}
	if s.OwnerLGTMNeeded {
		out = append(out, Need{Text: "needs an owner's LGTM", Groups: []string{policyscript.GroupOwners}})
	}
	return out
}

// lacksApproval reports whether the review lacks something an approver
// could give, besides what blocks it.
func (s ApprovalStatus) lacksApproval() bool {
	if s.Script {
		return slices.ContainsFunc(s.Unmet, func(u UnmetRequirement) bool { return u.Code != CodePolicyBlocked })
	}
	return s.OwnerLGTMNeeded
}

// unknownPusherPhrase is what a review with an unknown pull request pusher
// (UnknownPusher) lacks.
const unknownPusherPhrase = "no LGTM counts: GitStack can't tell who pushed to its pull request"

func parens(label string) string {
	if label == "" {
		return ""
	}
	return " (" + label + ")"
}

func commaLabel(label string) string {
	if label == "" {
		return ""
	}
	return ", " + label
}

// Summary is Missing as one phrase.
func (s ApprovalStatus) Summary() string { return strings.Join(s.Missing(), "; ") }

// Need is one thing a review lacks. Text is the whole of it on one line,
// as Missing and gs words it; Name and Key are the same split for a
// surface that lists it short: a few words naming it ("Needs an LGTM",
// "Migration edited") and what it is about, scannable (a path, a place in
// policy.star, a group, "1 of 2"). Detail and Source say more when asked.
// Block: it is a policy.star block, which no LGTM clears. Always: the
// script's always(r) asked for it, a floor no check result can reach.
type Need struct {
	Text   string  `json:"text"`
	Name   string  `json:"name,omitempty"`
	Key    string  `json:"key,omitempty"`
	Detail string  `json:"detail,omitempty"`
	Source *Source `json:"source,omitempty"`
	Block  bool    `json:"block,omitempty"`
	Always bool    `json:"always,omitempty"`
	// Groups names the groups an LGTM need asks LGTMs of ("owners", a
	// policy group's name), so a page can list who could meet it; empty
	// for a need anyone who can approve meets.
	Groups []string `json:"groups,omitempty"`
}

// Source is the line of a policy.star a failure points at.
type Source struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Col  int    `json:"col"`
	Text string `json:"text"`
	// Base: the file on the base branch, the policy reviews are judged
	// by, not the review's own.
	Base bool `json:"base,omitempty"`
}

// Needs is what the review lacks, blocks first, at most maxListed.
func (s ApprovalStatus) Needs() []Need { return listed(s.needs(), "") }

// named fills n's Name and Key from its Text when it has none: "needs an
// LGTM (agent change)" is "Needs an LGTM" about "agent change", "waiting
// on dev2" is "Waiting on reviewers" about "dev2".
func named(n *Need) {
	if n.Name != "" {
		return
	}
	text := n.Text
	if who, ok := strings.CutPrefix(text, "waiting on "); ok {
		n.Name, n.Key = "Waiting on reviewers", who
		return
	}
	if i := strings.LastIndex(text, " ("); i > 0 && strings.HasSuffix(text, ")") {
		text, n.Key = text[:i], text[i+2:len(text)-1]
	}
	n.Name = upperFirst(text)
}

func upperFirst(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if size == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[size:]
}

// scriptPlace fills n's Key, Detail and Source from a policy.star failure
// err (an *policyscript.Error); base says whose file it is.
func scriptPlace(n *Need, err error, base bool) {
	var e *policyscript.Error
	if !errors.As(err, &e) {
		return
	}
	n.Key, n.Detail = policyscript.Path, e.Msg
	if e.Pos != "" {
		n.Key += ":" + e.Pos
	}
	if line, col, ok := e.Place(); ok && e.Line != "" {
		n.Source = &Source{Path: policyscript.Path, Line: line, Col: col, Text: e.Line, Base: base}
	}
}

// Message is the land refusal's message. The lead sentence for no_lgtm and
// owners_approval_required is the one those codes always carried; what else
// is missing follows it.
func (s ApprovalStatus) Message() string {
	var lead string
	rest := s.Missing()
	switch s.Code {
	case "":
		return ""
	case CodePolicyInvalid:
		if s.ScriptFailed {
			return s.Invalid + "; until it is fixed only a repo owner's land that changes " + policyscript.Path + " can land it"
		}
		return s.Invalid + "; only a repo owner can land until it is fixed"
	case CodePolicyUnavailable:
		return "can't read the landing policy, try again"
	case CodePolicyBlocked:
		return s.Summary()
	}
	if s.UnknownPusher {
		if s.OwnersBypass {
			return unknownPusherPhrase + ", so any approver may have pushed it; only a repo owner landing past the approval rules can land it"
		}
		return unknownPusherPhrase + ", so any approver may have pushed it; only a site admin can land it"
	}
	if s.Script && len(s.Unmet) > 0 {
		lead := s.Unmet[0].lead
		if lead == "" {
			lead = rest[0]
		}
		return strings.Join(append([]string{lead}, rest[1:]...), "; ")
	}
	if s.Code == CodeOwnersApproval {
		// Without a policy.star the owner LGTM is the one rule.
		lead = "changes to owner-controlled .gitstack policy require an owner LGTM"
		if s.Lane {
			lead = "changes to owner-controlled .gitstack policy, .github or Buildkite pipeline files from a contributor's lane require an owner LGTM"
		}
		rest = rest[:len(rest)-1]
	}
	return strings.Join(append([]string{lead}, rest...), "; ")
}

// RequiredAction is the land refusal's required_action detail.
func (s ApprovalStatus) RequiredAction() string {
	if s.UnknownPusher && (s.Code == CodeNoLGTM || s.Code == CodeOwnersApproval) {
		if s.OwnersBypass {
			return "ask a repo owner to land it"
		}
		return "ask a site admin to land it"
	}
	switch s.Code {
	case CodeNoLGTM:
		return "ask a writer or owner to lgtm"
	case CodeReviewersPending:
		return "ask " + strings.Join(s.Waiting, ", ") + " to lgtm, or remove them as reviewers"
	case CodeOwnersApproval:
		return "ask a repo owner to lgtm"
	case CodePolicyInvalid:
		if strings.HasPrefix(s.Invalid, policyscript.Path) {
			return "ask a repo owner to land a fix to " + policyscript.Path
		}
		return "ask a repo owner to land a fix to " + PolicyPath
	case CodePolicyUnavailable:
		return "try again"
	case CodePolicyBlocked:
		if len(s.Unmet) > 0 && s.Unmet[0].action != "" {
			return s.Unmet[0].action
		}
		return "change the review so the landing policy no longer blocks it"
	}
	return ""
}

// Details are the structured land-refusal details: have/need counts, who
// is still to approve, and whether an owner LGTM is missing. Callers add
// review_id and required_action.
func (s ApprovalStatus) Details() map[string]any {
	d := map[string]any{
		"lgtms":             s.LGTMs,
		"lgtms_needed":      s.Needed,
		"owner_lgtm_needed": s.OwnerLGTMNeeded,
	}
	if len(s.Waiting) > 0 {
		d["waiting_on"] = s.Waiting
	}
	if s.Invalid != "" {
		d["policy_error"] = s.Invalid
	}
	if s.Rule != "" {
		d["lgtm_rule"] = s.Rule
	}
	for _, u := range s.Unmet {
		if u.Requirement != nil {
			d["requirement"] = policyscript.Text(u.Requirement.String())
			break
		}
	}
	if len(s.Warnings) > 0 {
		d["warnings"] = s.Warnings
	}
	return d
}

// EvaluateApprovals applies f's approval policy to one review for caller
// (nil for automerge). Without a policy.star the defaults apply: no LGTM
// is needed, only the hard-coded owner LGTM on a review that changes an
// owner-controlled file. A File with a policy.star is judged on the
// script's result (in.Script, judgeScript), with the hard-coded owner
// rule on top.
//
// A repo owner or site admin bypasses the policy (Bypasses) unless the
// script sets OWNERS_BYPASS = False; a site admin always does, as the
// operator's way out of a repo that locked itself out. An invalid policy
// file refuses everyone but owners and site admins, who are held to the
// default rules so they can land the fix; a policy.star that does not
// compile (File.ScriptInvalid) is the exception, judged as a script that
// fails on the review (below). A policy that could not be read
// (File.Unavailable) blocks everyone with policy_unavailable.
//
// The script runs under the bypass too: its warnings show, and the land's
// checks and CLA come from its result. A script that fails on the review
// is policy_invalid for everyone, the bypass included, except a repo
// owner or site admin whose land changes policy.star (in.ScriptFix, the
// fix path, never from a lane or a pull request's review), who is held to
// the default rules; a canceled run is policy_unavailable. A review whose
// own new policy.star fails on it (in.NewScript) is policy_blocked, with
// or without a script at the base.
func EvaluateApprovals(f File, in ApprovalInput, caller *Approver) (ApprovalStatus, error) {
	if f.Unavailable != nil {
		return ApprovalStatus{Code: CodePolicyUnavailable}, nil
	}
	callerIsOwner := caller.owns(in.Repo)
	if f.Invalid != nil {
		switch {
		case f.ScriptInvalid() && (!callerIsOwner || !in.ScriptFix || ContributorReview(in.Review)):
			// A policy.star that does not compile fails on every review,
			// so it takes the rule of one that fails on this one.
			return ApprovalStatus{Code: CodePolicyInvalid, Invalid: f.Invalid.Error(), InvalidErr: f.Invalid, ScriptFailed: true}, nil
		case !callerIsOwner:
			return ApprovalStatus{Code: CodePolicyInvalid, Invalid: f.Invalid.Error()}, nil
		}
	}
	script := f.HasScript()
	ownersBypass, agentsBypass := true, true
	var res policyscript.Result
	if script {
		var err error
		switch res, err = in.runScript(); {
		case err == nil:
			ownersBypass, agentsBypass = OwnersBypass(res), AgentsBypass(res)
		case isCanceled(err) || errors.Is(err, errNoScriptResult) || errors.Is(err, ErrChangeUnavailable) || errors.Is(err, policyscript.ErrUnavailable):
			return ApprovalStatus{Code: CodePolicyUnavailable}, nil
		case !callerIsOwner || !in.ScriptFix || ContributorReview(in.Review):
			return ApprovalStatus{Code: CodePolicyInvalid, Invalid: err.Error(), InvalidErr: err, ScriptFailed: true}, nil
		default:
			// The fix path, as under an invalid file: the owner is held
			// to the defaults, which let them land the fix.
			script = false
		}
	}
	bypass := callerIsOwner && (ownersBypass || caller.IsAdmin) && (!caller.Agent || agentsBypass)
	st := ApprovalStatus{OwnersBypass: ownersBypass, AgentsBypass: agentsBypass}
	authors := ReviewAuthors(in.Review, in.PRAuthors)
	// With a pusher GitStack can't name, any approver may be it: no LGTM
	// counts, so no requested reviewer is waited on, and no one is left
	// who could approve.
	st.UnknownPusher = UnknownPusher(in.Review)
	for reviewer, l := range in.LGTMs {
		if !st.UnknownPusher && !containsULID(authors, reviewer) && l.Status == "active" && in.counts(reviewer) {
			st.LGTMs++
		}
	}
	if bypass {
		st.Bypassed = true
		if script {
			// The bypass skips the judgement, not the script's warnings.
			st.Warnings, st.WarnNeeds = warnings(res)
		}
		return st, nil
	}
	if in.NewScript != nil {
		if _, has, err := in.NewScript(); has && err != nil {
			if isCanceled(err) || errors.Is(err, ErrChangeUnavailable) || errors.Is(err, policyscript.ErrUnavailable) {
				return ApprovalStatus{Code: CodePolicyUnavailable}, nil
			}
			st.Unmet = append(st.Unmet, selfCheck(err))
		}
	}
	// The waiver is an owner's, so an agent token loses it with the owner
	// bypass under AGENTS_BYPASS = False.
	soleOwner := soleOwnerFix(in, caller, authors) && (!caller.Agent || agentsBypass)
	if script {
		return judgeScript(st, in, res, authors, soleOwner)
	}
	if in.TouchesPolicy != nil {
		touches, err := in.TouchesPolicy()
		if err != nil {
			return ApprovalStatus{}, err
		}
		st.PolicyFileChange = touches
	}
	st.Lane = in.Review != nil && refs.IsLaneKey(in.Review.BranchName)
	if st.PolicyFileChange && (st.UnknownPusher || !HasActiveOwnerLGTM(in.LGTMs, in.Repo, in.OrgMembers, authors)) {
		if soleOwner {
			st.SoleOwnerFix = true
		} else {
			st.OwnerLGTMNeeded = true
			st.Unmeetable = st.UnknownPusher || onlyAuthorsOwn(in.Repo, in.OrgMembers, in.OrgMembersUnread, authors)
		}
	}
	switch {
	case len(st.Unmet) > 0:
		st.Code = CodePolicyBlocked
	case st.OwnerLGTMNeeded:
		st.Code = CodeOwnersApproval
	}
	return st, nil
}

// OwnersBypass reports whether a policy.star whose run gave res lets a
// repo owner land past it: its OWNERS_BYPASS, on when the script sets
// none. It is a top-level constant, so every review's run gives the same.
func OwnersBypass(res policyscript.Result) bool {
	return res.OwnersBypass == nil || *res.OwnersBypass
}

// ContributorReview reports whether rev is a contributor's change: in a
// lane, or imported from a GitHub pull request (ejected since or not).
// Its land is held to the CLA its policy.star names, so a failing script
// is never landed past on it.
func ContributorReview(rev *store.Review) bool {
	return rev != nil && (refs.IsLaneKey(rev.BranchName) || rev.Origin == prOrigin || rev.OriginAuthorID != 0 || rev.OriginAuthor != "")
}

// Bypasses reports whether f lets caller land past its approval rules: a
// site admin always, a repo owner unless f's policy.star sets
// OWNERS_BYPASS = False (an invalid policy holds owners to the defaults,
// which let them). Never when the policy could not be read, nor for a nil
// caller (automerge). script is a review's policy.star run under f
// (ApprovalInput.Script; any review's run gives the same OWNERS_BYPASS),
// called only for an owner who is not a site admin (or one using an
// agent's token) under a script in force; nil there, or a run that
// fails, is no bypass. An agent's token (caller.Agent) bypasses only
// when the script leaves AGENTS_BYPASS on.
func Bypasses(f File, rec *registry.Repo, caller *Approver, script func() (policyscript.Result, error)) bool {
	if f.Unavailable != nil || !caller.owns(rec) {
		return false
	}
	if !f.HasScript() || (caller.IsAdmin && !caller.Agent) {
		return true
	}
	if script == nil {
		return false
	}
	res, err := script()
	return err == nil && (caller.IsAdmin || OwnersBypass(res)) && (!caller.Agent || AgentsBypass(res))
}

// counts reports whether the policy counts ulid's LGTM on in.Repo: a
// writer or owner of the repo, or a member of the org that owns it.
func (in ApprovalInput) counts(ulid string) bool {
	return isWriterOrOwnerULID(in.Repo, ulid) || orgRoleOf(in.OrgMembers, ulid) != ""
}

var errNoChangedFiles = errors.New("changed files not provided")

// waitingReviewers lists the requested reviewers who can approve (a
// writer, org member, or owner other than the authors) and have no active
// LGTM, then the requested groups no member's LGTM has met, by name. A
// reader, an unknown handle, or an author is skipped: they could never
// approve, so they must not block the land forever. So is a group the
// policy no longer defines, or one with no member who can approve.
// groups are the named groups of the review's policy.star run.
func waitingReviewers(in ApprovalInput, authors []string, groups []policyscript.Group) []string {
	var waiting []string
	seen := map[string]bool{}
	for _, entry := range in.Review.ReviewerULIDs {
		ulid, handle, ok := entry, entry, true
		if in.ResolveUser != nil {
			ulid, handle, ok = in.ResolveUser(entry)
		}
		if !ok || ulid == "" || containsULID(authors, ulid) || seen[ulid] || !in.counts(ulid) {
			continue
		}
		seen[ulid] = true
		if in.LGTMs[ulid].Status == "active" {
			continue
		}
		if handle == "" {
			handle = entry
		}
		waiting = append(waiting, handle)
	}
	gin := GroupsInput{Repo: in.Repo, OrgMembers: in.OrgMembers, Resolve: in.ResolveUser, Groups: groups}
	for _, g := range GroupRequests(gin, in.Review, in.LGTMs, authors) {
		if g.Waits() {
			waiting = append(waiting, g.Name)
		}
	}
	return waiting
}

// onlyAuthorsOwn reports whether every owner of the repo is one of the
// authors, so no one could give the review an owner's LGTM. It never says
// so when the org's member list could not be read (unread), which may
// leave out an owner or admin of the org.
func onlyAuthorsOwn(rec *registry.Repo, orgMembers []registry.OrgMember, unread bool, authors []string) bool {
	return !unread && !hasOtherOwner(rec, orgMembers, authors)
}

// hasOtherOwner reports whether the repo has an owner other than the
// authors, someone who could give the review an owner's LGTM: its recorded
// owner, an owner collaborator, or an owner or admin of its org among
// orgMembers.
func hasOtherOwner(rec *registry.Repo, orgMembers []registry.OrgMember, authors []string) bool {
	if rec == nil {
		return false
	}
	if rec.OwnerULID != "" && !containsULID(authors, rec.OwnerULID) {
		return true
	}
	for _, ulid := range rec.OwnerCollabs {
		if ulid != "" && !containsULID(authors, ulid) {
			return true
		}
	}
	for _, m := range orgMembers {
		if m.UserULID != "" && registry.OrgRoleOwnsRepos(m.Role) && !containsULID(authors, m.UserULID) {
			return true
		}
	}
	return false
}

// soleOwnerFix reports whether caller's land of in.Review may skip the
// owner LGTM its change to an owner-controlled file needs: the caller owns
// the repo, wrote the review, and no one else owns the repo, so no one
// could give that LGTM. Without it a repo with one owner could never land
// a change to its policy under OWNERS_BYPASS = False. It mirrors the fix
// to a failing policy.star (ApprovalInput.ScriptFix): only an owner's own
// land, never automerge (a nil caller), and never a contributor's review
// (ContributorReview). The other owners are read from in.OrgMembers, so
// a caller with a role in the repo's org who is not on that list (it
// could not be read) gets no waiver.
func soleOwnerFix(in ApprovalInput, caller *Approver, authors []string) bool {
	if caller == nil || in.Repo == nil || ContributorReview(in.Review) || !containsULID(authors, caller.ULID) {
		return false
	}
	role := caller.OrgRoles[in.Repo.Namespace]
	if !ownsRepo(in.Repo, caller.ULID, role) || (role != "" && orgRoleOf(in.OrgMembers, caller.ULID) == "") {
		return false
	}
	return onlyAuthorsOwn(in.Repo, in.OrgMembers, in.OrgMembersUnread, authors)
}

// UserResolver resolves requested-reviewer entries against us: a ULID
// first, then a handle (case-insensitively, as handles are stored lower
// case).
func UserResolver(ctx context.Context, us users.Store) func(string) (string, string, bool) {
	return func(entry string) (string, string, bool) {
		if us == nil || entry == "" {
			return "", "", false
		}
		if u, ok := us.ByULID(ctx, entry); ok && u != nil {
			return u.ULID, u.Handle, true
		}
		if u, ok := us.ByHandle(ctx, strings.ToLower(entry)); ok && u != nil {
			return u.ULID, u.Handle, true
		}
		return "", "", false
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
