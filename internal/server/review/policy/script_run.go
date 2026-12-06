package policy

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Running a repo's policy.star for a review, and reading the requirements
// other gates judge (check, signed).

// MaxConcurrentScripts is how many policy.star runs the process makes at
// once. Starlark has a step budget but no memory cap, so a burst of
// reviews to judge (a dashboard of a busy repo, a land batch) must not run
// them all together. A memoized result still takes a slot, briefly.
const MaxConcurrentScripts = 4

// scriptSlots is the semaphore ScriptRequirements takes a slot of.
var scriptSlots = make(chan struct{}, MaxConcurrentScripts)

// ScriptRequirements runs f's policy.star on in (policyscript.Run,
// memoized) once a run slot is free (MaxConcurrentScripts). Waiting for
// the slot honours ctx: a canceled wait is ctx's error, which errors.Is
// tells from a broken script as it does a canceled run. A file with no
// script has no requirements.
func ScriptRequirements(ctx context.Context, f File, in policyscript.Input) (policyscript.Result, error) {
	if f.Script == nil {
		return policyscript.Result{}, nil
	}
	select {
	case scriptSlots <- struct{}{}:
	case <-ctx.Done():
		return policyscript.Result{}, fmt.Errorf("wait to run %s: %w", policyscript.Path, ctx.Err())
	}
	defer func() { <-scriptSlots }()
	return policyscript.Run(ctx, f.Script, in)
}

// ScriptInput is the Input policy.star sees for rev, but for Description:
// the review record does not carry its stack's description, so it is ""
// unless the caller, holding it already, sets it. change is the review's
// change facts from the git side. prAuthors are ReviewAuthors' (the PR
// author's accounts and absorbed reviews' authors, PRAuthors.Lookup).
// resolve maps an account's ULID to its handle (UserResolver; nil, or an
// account it can't find, gives the handle "").
//
// The agent flags follow ReviewAuthors: a patchset that wrote content (not
// a rebase, which replays the review's own change, nor an abandon's
// absorb, which moves another review's commits) pushed with an agent token
// makes r.agent true, and the author.agent of whoever pushed it.
func ScriptInput(rev *store.Review, change policyscript.Change, prAuthors []string, resolve func(entry string) (ulid, handle string, ok bool)) policyscript.Input {
	in := policyscript.Input{Change: change}
	if rev == nil {
		return in
	}
	agents := map[string]bool{}
	for _, ps := range rev.Patchsets {
		if ps.PushedByAgent && ps.Kind != store.PatchsetKindRebase && !strings.HasPrefix(ps.BranchPushID, AbandonAbsorbPushIDPrefix) {
			agents[ps.PushedByULID] = true
			in.Agent = true
		}
	}
	author := func(ulid string) policyscript.Author {
		a := policyscript.Author{Agent: agents[ulid]}
		if resolve != nil && ulid != "" {
			if _, h, ok := resolve(ulid); ok {
				a.Handle = h
			}
		}
		return a
	}
	in.ID = rev.ReviewID
	in.Title = rev.Title
	in.Base = rev.BaseBranch
	in.Branch = rev.BranchName
	in.IsLane = refs.IsLaneKey(rev.BranchName)
	in.Author = author(rev.AuthorULID)
	for _, ulid := range ReviewAuthors(rev, prAuthors) {
		in.Authors = append(in.Authors, author(ulid))
	}
	return in
}

// RequiredChecks lists the check(...) names res asks for, each once, in
// the order the script gave them: the required checks for the checks gate
// in place of [checks] required.
func RequiredChecks(res policyscript.Result) []string {
	var out []string
	for _, r := range res.Requirements {
		if r.Kind == policyscript.KindCheck && !slices.Contains(out, r.Name) {
			out = append(out, r.Name)
		}
	}
	return out
}

// SignedPath is the agreement file signed(path) asks a lane's contributor
// to agree to, for the CLA gate in place of the cla key; "" when res asks
// for none. A lane agrees to one file, so a result naming two different
// paths is refused by EvaluateApprovals (policy_invalid, signedConflict),
// and SignedPath then returns the first, which only a land the approval
// judge already refused could see.
func SignedPath(res policyscript.Result) string {
	for _, r := range res.Requirements {
		if r.Kind == policyscript.KindSigned {
			return r.Name
		}
	}
	return ""
}

// signedConflict is the error for a result whose signed() requirements
// name more than one file, nil when they name one or none.
func signedConflict(res policyscript.Result) error {
	first := ""
	for _, r := range res.Requirements {
		if r.Kind != policyscript.KindSigned {
			continue
		}
		if first == "" {
			first = r.Name
		} else if r.Name != first {
			return fmt.Errorf("%s: review(r) asks for two agreements, signed(%q) and signed(%q); a lane agrees to one file", policyscript.Path, first, r.Name)
		}
	}
	return nil
}
