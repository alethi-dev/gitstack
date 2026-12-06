package policy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/alethi-dev/gitstack/internal/pathglob"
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
	// counts (OrgApprovers): an org member can write to the org's repos,
	// so the policy counts them as it does a write collaborator. Nil for a
	// personal repo.
	OrgMembers []string
	// TouchesPolicy reports whether the review changes an owner-controlled
	// file (ReviewTouchesOwnersFile). It is called at most once, and only
	// when the answer matters. Nil means it does not touch one.
	TouchesPolicy func() (bool, error)
	// ChangedFiles lists the files the review's own slice changes
	// (ReviewChangedFiles). It is called at most once, and only when the
	// policy has path rules. Nil, like an error, applies the strictest
	// rule: the files are unknown, so the review is held to the most any
	// rule asks.
	ChangedFiles func() ([]string, error)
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
	// reads whether the review changes its signed() file from them, never
	// from ChangedFiles, which a surface lists only for policy.toml's path
	// rules. Nil, like an error, counts as changing it.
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
	// policy_blocked (the self-check), then no_lgtm, then
	// reviewers_pending, then owners_approval_required. Under a
	// policy.star (Script) the order is policy_blocked,
	// owners_approval_required, no_lgtm, reviewers_pending.
	// policy_invalid and policy_unavailable stand alone.
	Code string
	// Bypassed: the caller is an owner (or site admin) whom the policy
	// lets land without approval.
	Bypassed bool
	// LGTMs counts active LGTMs from writers (org members among them) or
	// owners other than the author; Needed is the policy's min_lgtms for this review: the most
	// any of its changed files asks for under the path rules. Under a
	// policy.star they are the counts of the first unmet lgtms
	// requirement (a no_lgtm one first), else all counted LGTMs and the
	// largest top-level lgtms(n).
	LGTMs, Needed int
	// Rule names the path rule that set Needed by its first glob; "" when
	// the top-level min_lgtms did. Under a policy.star it is the label of
	// the no_lgtm requirement that set Needed.
	Rule string
	// FilesUnknown: the policy has path rules but the review's changed
	// files could not be listed, so the strictest rule applies.
	FilesUnknown bool
	// Waiting are the handles of requested reviewers who can approve and
	// have not, when the policy requires them.
	Waiting []string
	// OwnerLGTMNeeded: the review changes an owner-controlled file, or a
	// file whose path rule sets owner_lgtm, and no owner other than the
	// author has approved it.
	OwnerLGTMNeeded bool
	// PolicyFileChange: the owner LGTM is needed because the review
	// changes an owner-controlled file.
	PolicyFileChange bool
	// Lane: the review is in a contributor's lane, where .github is
	// owner-controlled too (LaneOwnerControlledDir).
	Lane bool
	// OwnerRule names the path rule (owner_lgtm = true) that needs the
	// owner LGTM by its first glob, when it is needed for that rule alone.
	OwnerRule string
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
	// OwnersBypass: the policy lets a repo owner land past it
	// (owners_bypass); with it off, only a site admin can.
	OwnersBypass bool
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
	if n := s.MoreLGTMs(); n > 0 {
		label := s.ruleLabel(s.Rule)
		if s.LGTMs == 0 && s.Needed == 1 {
			out = append(out, Need{Text: "needs an LGTM" + parens(label)})
		} else {
			out = append(out, Need{Text: fmt.Sprintf("needs %d more %s (%d of %d%s)", n, plural(n, "LGTM", "LGTMs"), s.LGTMs, s.Needed, commaLabel(label))})
		}
	}
	if len(s.Waiting) > 0 {
		out = append(out, Need{Text: "waiting on " + strings.Join(s.Waiting, ", ")})
	}
	if s.OwnerLGTMNeeded {
		out = append(out, Need{Text: "needs an owner's LGTM" + parens(s.ownerLabel())})
	}
	return out
}

// lacksApproval reports whether the review lacks something an approver
// could give, besides what blocks it.
func (s ApprovalStatus) lacksApproval() bool {
	if s.Script {
		return slices.ContainsFunc(s.Unmet, func(u UnmetRequirement) bool { return u.Code != CodePolicyBlocked })
	}
	return s.MoreLGTMs() > 0 || len(s.Waiting) > 0 || s.OwnerLGTMNeeded
}

// unknownPusherPhrase is what a review with an unknown pull request pusher
// (UnknownPusher) lacks.
const unknownPusherPhrase = "no LGTM counts: GitStack can't tell who pushed to its pull request"

// ruleLabel is what a requirement is put down to: the deciding rule's
// glob, else "changed files unknown" when the strictest rule applied.
func (s ApprovalStatus) ruleLabel(rule string) string {
	if rule != "" {
		return rule
	}
	if s.FilesUnknown {
		return "changed files unknown"
	}
	return ""
}

// ownerLabel is ruleLabel for the owner LGTM; "" when an owner-controlled
// file is what needs it.
func (s ApprovalStatus) ownerLabel() string {
	if s.PolicyFileChange {
		return ""
	}
	return s.ruleLabel(s.OwnerRule)
}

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
// Block: it is a policy.star block, which no LGTM clears.
type Need struct {
	Text   string  `json:"text"`
	Name   string  `json:"name,omitempty"`
	Key    string  `json:"key,omitempty"`
	Detail string  `json:"detail,omitempty"`
	Source *Source `json:"source,omitempty"`
	Block  bool    `json:"block,omitempty"`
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
	switch s.Code {
	case CodeNoLGTM:
		label := s.ruleLabel(s.Rule)
		lead = "no active LGTM from a writer or owner" + parens(label)
		if !(s.LGTMs == 0 && s.Needed == 1) {
			n := s.MoreLGTMs()
			lead = fmt.Sprintf("needs %d more %s from a writer or owner (has %d of %d%s)", n, plural(n, "LGTM", "LGTMs"), s.LGTMs, s.Needed, commaLabel(label))
		}
		rest = rest[1:]
	case CodeReviewersPending:
		lead = "waiting on requested reviewers: " + strings.Join(s.Waiting, ", ")
		rest = rest[1:]
	case CodeOwnersApproval:
		switch {
		case s.OwnerRule != "":
			lead = "changes to " + s.OwnerRule + " require an owner LGTM"
		case s.FilesUnknown && !s.PolicyFileChange:
			lead = "can't list the review's changed files, so the strictest path rule applies and it requires an owner LGTM"
		case s.Lane:
			lead = "changes to owner-controlled .gitstack policy or .github from a contributor's lane require an owner LGTM"
		default:
			lead = "changes to owner-controlled .gitstack policy require an owner LGTM"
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
	if s.OwnerRule != "" {
		d["owner_lgtm_rule"] = s.OwnerRule
	}
	if s.FilesUnknown {
		d["changed_files_unknown"] = true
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
// (nil for automerge). A repo owner or site admin bypasses the policy when
// owners_bypass is on (the default); a site admin always does, as the
// operator's way out of a repo that locked itself out. An invalid policy
// file refuses everyone but owners and site admins, who are held to the
// default rules so they can land the fix; a policy.star that does not
// compile (File.ScriptInvalid) is the exception, judged as a script that
// fails on the review (below). A policy that could not be read
// (File.Unavailable) blocks everyone with policy_unavailable.
//
// A File with a policy.star is judged on the script's result (in.Script)
// instead of the policy.toml knobs (judgeScript), with the hard-coded
// owner rule on top and the same bypasses. The script runs under the
// bypass too: its warnings show, and the land's checks and CLA come from
// its result. A script that fails on the review is policy_invalid for
// everyone, the bypass included, except a repo owner or site admin whose
// land changes policy.star (in.ScriptFix, the fix path, never from a
// lane or a pull request's review), who is held to the default rules; a
// canceled run is policy_unavailable. A review whose own new policy.star
// fails on it (in.NewScript) is policy_blocked, with or without a script
// at the base.
func EvaluateApprovals(f File, in ApprovalInput, caller *Approver) (ApprovalStatus, error) {
	if f.Unavailable != nil {
		return ApprovalStatus{Code: CodePolicyUnavailable}, nil
	}
	p, rules := f.Approvals, f.ApprovalRules
	callerIsOwner := caller != nil && IsRepoOwner(in.Repo, caller.ULID, caller.IsAdmin)
	bypass := Bypasses(f, in.Repo, caller)
	if f.Invalid != nil {
		switch {
		case f.ScriptInvalid() && (!callerIsOwner || !in.ScriptFix || ContributorReview(in.Review)):
			// A policy.star that does not compile fails on every review,
			// so it takes the rule of one that fails on this one.
			return ApprovalStatus{Code: CodePolicyInvalid, Invalid: f.Invalid.Error(), InvalidErr: f.Invalid, ScriptFailed: true}, nil
		case !callerIsOwner:
			return ApprovalStatus{Code: CodePolicyInvalid, Invalid: f.Invalid.Error()}, nil
		}
		p, rules = DefaultApprovals(), nil
	}
	script := f.Script != nil && f.Invalid == nil
	var res policyscript.Result
	if script {
		var err error
		switch res, err = in.runScript(); {
		case err == nil:
		case isCanceled(err) || errors.Is(err, errNoScriptResult) || errors.Is(err, ErrChangeUnavailable) || errors.Is(err, policyscript.ErrUnavailable):
			return ApprovalStatus{Code: CodePolicyUnavailable}, nil
		case !callerIsOwner || !in.ScriptFix || ContributorReview(in.Review):
			return ApprovalStatus{Code: CodePolicyInvalid, Invalid: err.Error(), InvalidErr: err, ScriptFailed: true}, nil
		default:
			// The fix path, as under an invalid file: the owner is held
			// to the defaults, which let them land the fix.
			script, p = false, DefaultApprovals()
			bypass = true
		}
	}
	if script {
		rules = nil
	}
	req := pathRequirement(p, rules, in.ChangedFiles)
	st := ApprovalStatus{Needed: req.needed, Rule: req.rule, FilesUnknown: req.unknown, OwnersBypass: p.OwnersBypass}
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
	if script {
		return judgeScript(st, in, res, authors)
	}
	if p.RequireRequestedReviewers && in.Review != nil && !st.UnknownPusher {
		st.Waiting = waitingReviewers(in, authors)
	}
	if in.TouchesPolicy != nil {
		touches, err := in.TouchesPolicy()
		if err != nil {
			return ApprovalStatus{}, err
		}
		st.PolicyFileChange = touches
	}
	if f.CLA != "" && !st.PolicyFileChange {
		// The CLA file is owner-controlled too, so a writer's LGTM cannot
		// let a lane rewrite what its contributor agrees to. Files that
		// could not be listed count as a change.
		files, err := []string(nil), errNoChangedFiles
		if in.ChangedFiles != nil {
			files, err = in.ChangedFiles()
		}
		st.PolicyFileChange = err != nil || slices.Contains(files, f.CLA)
	}
	st.Lane = in.Review != nil && refs.IsLaneKey(in.Review.BranchName)
	if (st.PolicyFileChange || req.owner) && (st.UnknownPusher || !HasActiveOwnerLGTM(in.LGTMs, in.Repo, authors)) {
		st.OwnerLGTMNeeded = true
		if !st.PolicyFileChange {
			st.OwnerRule = req.ownerRule
		}
	}
	if st.UnknownPusher {
		st.Unmeetable = st.LGTMs < st.Needed || st.OwnerLGTMNeeded
	} else {
		st.Unmeetable = (st.LGTMs < st.Needed && st.LGTMs+availableApprovers(in, authors) < st.Needed) ||
			(st.OwnerLGTMNeeded && !hasOtherOwner(in.Repo, authors))
	}
	switch {
	case len(st.Unmet) > 0:
		st.Code = CodePolicyBlocked
	case st.LGTMs < st.Needed:
		st.Code = CodeNoLGTM
	case len(st.Waiting) > 0:
		st.Code = CodeReviewersPending
	case st.OwnerLGTMNeeded:
		st.Code = CodeOwnersApproval
	}
	return st, nil
}

// ContributorReview reports whether rev is a contributor's change: in a
// lane, or imported from a GitHub pull request (ejected since or not).
// Its land is held to the CLA its policy.star names, so a failing script
// is never landed past on it.
func ContributorReview(rev *store.Review) bool {
	return rev != nil && (refs.IsLaneKey(rev.BranchName) || rev.Origin == prOrigin || rev.OriginAuthorID != 0 || rev.OriginAuthor != "")
}

// Bypasses reports whether f lets caller land past its approval rules: a
// repo owner when owners_bypass is on (as it is under an invalid policy,
// which holds owners to the defaults), a site admin always. Never when the
// policy could not be read, nor for a nil caller (automerge).
func Bypasses(f File, rec *registry.Repo, caller *Approver) bool {
	if f.Unavailable != nil || caller == nil || !IsRepoOwner(rec, caller.ULID, caller.IsAdmin) {
		return false
	}
	p := f.Approvals
	if f.Invalid != nil {
		p = DefaultApprovals()
	}
	return p.OwnersBypass || caller.IsAdmin
}

// requirement is what the approval policy asks of one review once its
// path rules are applied to the review's changed files.
type requirement struct {
	// needed is the LGTMs needed; rule names the rule that set it ("" for
	// the top-level min_lgtms).
	needed int
	rule   string
	// owner: a matched rule (or, with unknown files, any rule) needs an
	// owner's LGTM; ownerRule names the first such rule matched.
	owner     bool
	ownerRule string
	// unknown: the changed files could not be listed, so the strictest
	// rule applied.
	unknown bool
}

// pathRequirement applies rules to the review's changed files. Each file
// takes the last rule with a glob matching it, or the top-level min_lgtms
// when none does; the review needs the most any file needs, and an owner's
// LGTM when any file's rule asks for one. A review with no changed files
// takes the top level. When the files can't be listed, the review is held
// to the strictest rule: the largest min_lgtms anywhere in the policy, and
// an owner's LGTM if any rule asks for one.
func pathRequirement(p Approvals, rules []ApprovalRule, changedFiles func() ([]string, error)) requirement {
	req := requirement{needed: p.MinLGTMs}
	if len(rules) == 0 {
		return req
	}
	var files []string
	err := errNoChangedFiles
	if changedFiles != nil {
		files, err = changedFiles()
	}
	if err != nil {
		req.unknown = true
		for _, r := range rules {
			req.needed = max(req.needed, r.MinLGTMs)
			req.owner = req.owner || r.OwnerLGTM
		}
		return req
	}
	if len(files) == 0 {
		return req
	}
	globs := compileRules(rules)
	req.needed = -1
	for _, file := range files {
		i := lastMatch(globs, file)
		n, rule := p.MinLGTMs, ""
		if i >= 0 {
			n, rule = rules[i].MinLGTMs, rules[i].Paths[0]
			if rules[i].OwnerLGTM && !req.owner {
				req.owner, req.ownerRule = true, rule
			}
		}
		// A tie goes to a rule over the top level, so the verdict can name
		// it; among rules, to the first file's.
		if n > req.needed || (n == req.needed && req.rule == "" && rule != "") {
			req.needed, req.rule = n, rule
		}
	}
	return req
}

var errNoChangedFiles = errors.New("changed files not provided")

// compileRules compiles each rule's globs. They were validated when the
// file was parsed; one that does not compile matches nothing.
func compileRules(rules []ApprovalRule) [][]pathglob.Glob {
	out := make([][]pathglob.Glob, len(rules))
	for i, r := range rules {
		for _, p := range r.Paths {
			if g, err := pathglob.Compile(p); err == nil {
				out[i] = append(out[i], g)
			}
		}
	}
	return out
}

// lastMatch is the index of the last rule with a glob matching file, -1
// when none does.
func lastMatch(globs [][]pathglob.Glob, file string) int {
	for i := len(globs) - 1; i >= 0; i-- {
		for _, g := range globs[i] {
			if g.Match(file) {
				return i
			}
		}
	}
	return -1
}

// counts reports whether the policy counts ulid's LGTM on in.Repo: a
// writer or owner of the repo, or a member of the org that owns it.
func (in ApprovalInput) counts(ulid string) bool {
	return isWriterOrOwnerULID(in.Repo, ulid) || (ulid != "" && containsULID(in.OrgMembers, ulid))
}

// waitingReviewers lists the requested reviewers who can approve (a
// writer, org member, or owner other than the authors) and have no active
// LGTM. A reader, an unknown handle, or an author is skipped: they could
// never approve, so they must not block the land forever.
func waitingReviewers(in ApprovalInput, authors []string) []string {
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
	return waiting
}

// availableApprovers counts the writers, org members and owners other than
// the authors who have not given the review an active LGTM: who could still
// add one.
func availableApprovers(in ApprovalInput, authors []string) int {
	n := 0
	for _, ulid := range Approvers(in.Repo, in.OrgMembers) {
		if !containsULID(authors, ulid) && in.LGTMs[ulid].Status != "active" {
			n++
		}
	}
	return n
}

// hasOtherOwner reports whether the repo has an owner other than the
// authors, someone who could give the review an owner's LGTM.
func hasOtherOwner(rec *registry.Repo, authors []string) bool {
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
	return false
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
