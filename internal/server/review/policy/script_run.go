package policy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Running a repo's policy.star for a review, and reading the requirements
// other gates judge (check, signed).

// ScriptRequirements runs f's policy.star on in (policyscript.Run:
// memoized, and on a miss bounded to policyscript.MaxConcurrent at once,
// in a capped child process on a server). A canceled wait or run is ctx's
// error, which errors.Is tells from a broken script. A file with no script
// has no requirements.
func ScriptRequirements(ctx context.Context, f File, in policyscript.Input) (policyscript.Result, error) {
	if f.Script == nil {
		return policyscript.Result{}, nil
	}
	return RunScript(ctx, f.Script, in)
}

// RunScript is ScriptRequirements for a policy.star body: the review's own
// new version (ReviewChange.NewScript) for the self-check.
func RunScript(ctx context.Context, src []byte, in policyscript.Input) (policyscript.Result, error) {
	return policyscript.Run(ctx, src, in)
}

// HasScript reports whether f's policy.star decides its approval rules: it
// has one and the policy is valid (a script that does not compile makes
// the File Invalid, which holds everyone to the invalid-policy rules).
func (f File) HasScript() bool { return f.Script != nil && f.Invalid == nil }

// ScriptInvalid reports whether f is Invalid because its policy.star does
// not compile (a *policyscript.Error, which a child process that ran out
// of memory or time while compiling also gives).
func (f File) ScriptInvalid() bool {
	var e *policyscript.Error
	return f.Invalid != nil && errors.As(f.Invalid, &e)
}

// ErrChangeUnavailable is what a script func returns when what the review
// changes could not be read: EvaluateApprovals reads it as
// policy_unavailable (try again), never as a broken script.
var ErrChangeUnavailable = errors.New("can't read what the review changes")

// ScriptFns are one review's policy.star funcs for its ApprovalInput
// (ScriptFuncs). The zero value runs nothing.
type ScriptFns struct {
	Script func() (policyscript.Result, error)
	// input is the Script's input, whole, for PrimeScripts; ok is false
	// when its result is memoized already or the change can't be read
	// (Script then says so).
	input     func() (in policyscript.Input, ok bool)
	NewScript func() (policyscript.Result, bool, error)
	// Paths lists the paths the review's change facts say its slice
	// changes, both sides of a rename: what the script judged, for the
	// owner rule on its signed() file (ApprovalInput.ScriptPaths).
	Paths func() ([]string, error)
	// Pins are the builders f's policy.star names for its per-review
	// checks (CheckPins), nil when it has none or the change can't be
	// read.
	Pins func() CheckPins
}

// Into sets in's Script, NewScript and ScriptPaths to fns.
func (fns ScriptFns) Into(in ApprovalInput) ApprovalInput {
	in.Script, in.NewScript, in.ScriptPaths = fns.Script, fns.NewScript, fns.Paths
	return in
}

// ScriptFuncs are the ApprovalInput.Script, NewScript and ScriptPaths of
// rev under f, the one way every surface runs a review's policy.star.
// change reads the review's change facts (the git side's PolicyChange);
// it is called at most once, and only when a func is. A caller passes nil when it knows
// the facts are not needed: f has no script and the review changes no
// owner-controlled file, so it can't change policy.star. A read error is
// returned wrapped in ErrChangeUnavailable.
//
// Script runs f's policy.star on the review (ScriptRequirements on
// ScriptInput), once: a second call returns the first result, so a caller
// can read RequiredChecks and SignedPath after EvaluateApprovals ran it.
// It is nil when f has no script in force (HasScript). NewScript runs the
// review's own policy.star on the same input when the review changes it
// (decision 10): has is false when it does not, or deletes the file.
// prAuthors gives the accounts of a PR-synced review's author
// (PRAuthors), asked only when a script runs; nil gives none.
//
// checks reads what the review's per-review checks reported, for r.checks
// (Input.Checks: the results and their dismissals, which the memo keys
// on, so a new result or a dismissal runs the script once more); it is
// called at most once, when a script runs, and nil reads none. It reads
// each check's results only from the builder f's policy.star names for it
// (the pins it is handed), never from one a review's own policy.star
// asked (decision 17), so a review can't feed its own script's r.checks.
// A read error is returned wrapped in ErrChangeUnavailable, as a change's
// is.
func ScriptFuncs(ctx context.Context, f File, rev *store.Review, change func() (ReviewChange, error), prAuthors func() []string,
	resolve func(entry string) (ulid, handle string, ok bool), checks CheckReader) ScriptFns {
	if change == nil && !f.HasScript() {
		return ScriptFns{}
	}
	var fns ScriptFns
	// The change is read once; the script's input (which resolves the
	// authors' accounts) is built only when a script runs, so a review
	// that changes no policy.star under no script costs no user reads.
	var facts struct {
		once   sync.Once
		rc     ReviewChange
		err    error
		inOnce sync.Once
		in     policyscript.Input
		inErr  error
		// base is in without r.checks, built once.
		baseOnce sync.Once
		base     policyscript.Input
		// pins are the base script's pins, read once (basePins).
		pinsOnce sync.Once
		pins     CheckPins
		// pinsAsked: the reader asked for the pins, so it found requests.
		pinsAsked bool
		// full is the whole change, read once through rc.Full.
		fullOnce sync.Once
		full     policyscript.Change
		fullErr  error
	}
	read := func() (ReviewChange, error) {
		facts.once.Do(func() {
			if change == nil {
				facts.err = fmt.Errorf("%w: not read", ErrChangeUnavailable)
				return
			}
			rc, err := change()
			if err != nil {
				facts.err = fmt.Errorf("%w: %v", ErrChangeUnavailable, err)
				return
			}
			facts.rc = rc
		})
		return facts.rc, facts.err
	}
	baseInput := func(rc ReviewChange) policyscript.Input {
		facts.baseOnce.Do(func() {
			var prs []string
			if prAuthors != nil {
				prs = prAuthors()
			}
			facts.base = ScriptInput(rev, rc.Change, prs, resolve)
		})
		return facts.base
	}
	// runIn runs src on in: a change handed over without its diffs
	// (rc.Full) is looked up by its Key first, and read whole only when
	// the result is not memoized.
	runIn := func(src []byte, in policyscript.Input, rc ReviewChange) (policyscript.Result, error) {
		if rc.Full != nil {
			if res, err, ok := policyscript.Cached(src, in); ok {
				return res, err
			}
			facts.fullOnce.Do(func() { facts.full, facts.fullErr = rc.Full() })
			if facts.fullErr != nil {
				return policyscript.Result{}, fmt.Errorf("%w: %v", ErrChangeUnavailable, facts.fullErr)
			}
			in.Change = facts.full
		}
		return RunScript(ctx, src, in)
	}
	// basePins runs f's policy.star once with no r.checks to learn the
	// builder each per-review check is asked of, so r.checks reads only
	// results from the builders the base branch's script names. The run
	// is memoized like any other, and its input does not change as
	// results arrive. A script that fails pins nothing: r.checks is then
	// empty.
	basePins := func(rc ReviewChange) CheckPins {
		facts.pinsOnce.Do(func() {
			if !f.HasScript() {
				return
			}
			res, err := runIn(f.Script, baseInput(rc), rc)
			if err != nil {
				return
			}
			facts.pins = PinsOf(res)
		})
		return facts.pins
	}
	input := func(rc ReviewChange) (policyscript.Input, error) {
		facts.inOnce.Do(func() {
			facts.in = baseInput(rc)
			if checks != nil {
				cs, err := checks(func() CheckPins { facts.pinsAsked = true; return basePins(rc) })
				if err != nil {
					facts.inErr = fmt.Errorf("%w: reading the review's checks: %v", ErrChangeUnavailable, err)
					return
				}
				if len(cs) > 0 {
					facts.in.Checks = cs
				}
			}
		})
		return facts.in, facts.inErr
	}
	// repin runs f's policy.star once more when its run, res, asks a
	// builder for a per-review check that the pins its r.checks was read
	// with lack: a check() the script makes only once another check has
	// reported. r.checks is read again with both pins, so a result can
	// reach the script that asked for it. Once only, so a script whose
	// builders keep changing with its results still settles.
	repin := func(rc ReviewChange, res policyscript.Result) (policyscript.Result, error) {
		if !facts.pinsAsked || checks == nil {
			return res, nil
		}
		merged, grew := facts.pins.with(PinsOf(res))
		if !grew {
			return res, nil
		}
		cs, err := checks(func() CheckPins { return merged })
		if err != nil {
			return policyscript.Result{}, fmt.Errorf("%w: reading the review's checks: %v", ErrChangeUnavailable, err)
		}
		in := baseInput(rc)
		if len(cs) > 0 {
			in.Checks = cs
		}
		return runIn(f.Script, in, rc)
	}
	// run runs src on the review, r.checks included.
	run := func(src []byte, rc ReviewChange) (policyscript.Result, error) {
		in, err := input(rc)
		if err != nil {
			return policyscript.Result{}, err
		}
		return runIn(src, in, rc)
	}
	if f.HasScript() {
		fns.input = func() (policyscript.Input, bool) {
			rc, err := read()
			if err != nil {
				return policyscript.Input{}, false
			}
			in, err := input(rc)
			if err != nil {
				return policyscript.Input{}, false
			}
			if _, _, ok := policyscript.Cached(f.Script, in); ok {
				return policyscript.Input{}, false
			}
			if rc.Full != nil {
				facts.fullOnce.Do(func() { facts.full, facts.fullErr = rc.Full() })
				if facts.fullErr != nil {
					return policyscript.Input{}, false
				}
				in.Change = facts.full
			}
			return in, true
		}
		var (
			once sync.Once
			res  policyscript.Result
			err  error
		)
		fns.Script = func() (policyscript.Result, error) {
			once.Do(func() {
				var rc ReviewChange
				if rc, err = read(); err == nil {
					res, err = run(f.Script, rc)
				}
				if err == nil {
					res, err = repin(rc, res)
				}
			})
			return res, err
		}
	}
	fns.Pins = func() CheckPins {
		rc, err := read()
		if err != nil {
			return nil
		}
		return basePins(rc)
	}
	fns.Paths = func() ([]string, error) {
		rc, err := read()
		if err != nil {
			return nil, err
		}
		return rc.Paths(), nil
	}
	if change != nil {
		fns.NewScript = func() (policyscript.Result, bool, error) {
			rc, err := read()
			if err != nil {
				return policyscript.Result{}, true, err
			}
			if !rc.TouchesScript || rc.NewScript == nil {
				return policyscript.Result{}, false, nil
			}
			res, err := run(rc.NewScript, rc)
			if err == nil {
				err = signedConflict(res)
			}
			return res, true, err
		}
	}
	return fns
}

// CheckReader reads a review's per-review check results for r.checks
// (ScriptFuncs); the httpapi's ReviewCheckResults is one. pins gives the
// builders the base branch's policy.star names for each check, read only
// when the reader finds any request: a check's result comes only from a
// builder its pins name, and a check with no pin is absent.
type CheckReader func(pins func() CheckPins) (map[string]policyscript.CheckResult, error)

// CheckPins are the builders a policy.star names for its per-review
// checks: each check's name to the by= of every check() that asks for it
// per review ("" for the repo's only builder).
type CheckPins map[string][]string

// with is p and more together, and whether more added any.
func (p CheckPins) with(more CheckPins) (CheckPins, bool) {
	out := CheckPins{}
	for n, bys := range p {
		out[n] = slices.Clone(bys)
	}
	grew := false
	for n, bys := range more {
		for _, by := range bys {
			if !slices.Contains(out[n], by) {
				out[n], grew = append(out[n], by), true
			}
		}
	}
	return out, grew
}

// PinsOf are res's pins: its per-review check() requirements (a check is
// top level only, as CheckSpecs reads them).
func PinsOf(res policyscript.Result) CheckPins {
	out := CheckPins{}
	for _, r := range res.Requirements {
		if r.Kind == policyscript.KindCheck && r.Per == policyscript.PerReview && !slices.Contains(out[r.Name], r.Builder) {
			out[r.Name] = append(out[r.Name], r.Builder)
		}
	}
	return out
}

// Batch bounds for PrimeScripts: the inputs one child process gets, by
// count and by their changes' size (diffs included, policyscript.Change.Size).
const (
	primeBatchMax      = 32
	primeBatchMaxBytes = 16 << 20
)

// PrimeScripts runs f's policy.star on the reviews of fns whose result is
// not memoized, together (policyscript.RunAll: one child process per
// batch on a server, not one per review), so their Script funcs then find
// their results memoized. A surface that judges many reviews of one repo
// calls it before reading them; it reads each review's change facts as
// Script would. Errors are left for Script to report.
func PrimeScripts(ctx context.Context, f File, fns []ScriptFns) {
	if !f.HasScript() {
		return
	}
	var batch []policyscript.Input
	size := 0
	flush := func() {
		if len(batch) > 1 {
			policyscript.RunAll(ctx, f.Script, batch)
		}
		batch, size = nil, 0
	}
	for _, fn := range fns {
		if fn.input == nil || ctx.Err() != nil {
			continue
		}
		in, ok := fn.input()
		if !ok {
			continue
		}
		n := in.Size()
		if len(batch) == primeBatchMax || (len(batch) > 0 && size+n > primeBatchMaxBytes) {
			flush()
		}
		batch = append(batch, in)
		size += n
	}
	flush()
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

// CheckSpecs are the check(...) requirements res asks of rev, each once
// by name and builder, in the order the script gave them, as the
// requested-results gate reads them (checkpolicy.Spec): a per-review
// check gates on rev's latest tip, or an earlier one with the same diff
// (store.SameDiffTips), a batch check on the land's top tip.
func CheckSpecs(res policyscript.Result, rev *store.Review) []checkpolicy.Spec {
	var out []checkpolicy.Spec
	for _, r := range res.Requirements {
		if r.Kind != policyscript.KindCheck {
			continue
		}
		s := checkpolicy.Spec{Name: r.Name, Builder: r.Builder, Always: r.Always, Labels: r.Labels}
		if rev != nil {
			s.Review = rev.ReviewID
			if r.Per == policyscript.PerReview && len(rev.Patchsets) > 0 {
				s.Tip = rev.Patchsets[len(rev.Patchsets)-1].TipSHA
				s.SameDiff = store.SameDiffTips(rev, s.Tip)
			}
		}
		if !slices.ContainsFunc(out, func(o checkpolicy.Spec) bool { return o.Name == s.Name && o.Builder == s.Builder }) {
			out = append(out, s)
		}
	}
	return out
}

// AdvisorySpecs are the checks own, the result of rev's own new
// policy.star, asks of rev that base, the base script's result, does not
// (docs/design/2026-12-05-policy-star-checks.md, decision 17): each as
// CheckSpecs pins it, marked Advisory. They are requested and shown as
// "from this review's policy.star", and never gate.
func AdvisorySpecs(base, own policyscript.Result, rev *store.Review) []checkpolicy.Spec {
	have := map[string]bool{}
	for _, s := range CheckSpecs(base, rev) {
		have[s.Name+"\x00"+s.Builder] = true
	}
	var out []checkpolicy.Spec
	for _, s := range CheckSpecs(own, rev) {
		if have[s.Name+"\x00"+s.Builder] {
			continue
		}
		s.Advisory, s.Always = true, false
		out = append(out, s)
	}
	return out
}

// Advisory is rev's advisory checks from fns, its script funcs
// (AdvisorySpecs): nil when it does not change policy.star, or either
// script fails. Where the base has no script (fns.Script is nil), the
// review adds the repo's first policy.star, and every check it asks for
// is advisory.
func (fns ScriptFns) Advisory(rev *store.Review) []checkpolicy.Spec {
	if fns.NewScript == nil {
		return nil
	}
	own, has, err := fns.NewScript()
	if !has || err != nil {
		return nil
	}
	var base policyscript.Result
	if fns.Script != nil {
		if base, err = fns.Script(); err != nil {
			return nil
		}
	}
	return AdvisorySpecs(base, own, rev)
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
