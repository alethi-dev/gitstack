package policyscript

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync/atomic"
)

// MaxConcurrent is how many evaluations the process makes at once: in
// this process, or child processes under a Subprocess evaluator. A burst
// of reviews to judge (a dashboard of a busy repo, a land batch) must not
// start them all together. A memoized result takes no slot.
const MaxConcurrent = 4

// slots is the semaphore an evaluation takes a slot of.
var slots = make(chan struct{}, MaxConcurrent)

// acquire takes an evaluation slot, honouring ctx while it waits: a
// canceled wait is ctx's error, which errors.Is tells from a broken
// script as it does a canceled run.
func acquire(ctx context.Context) (release func(), err error) {
	select {
	case slots <- struct{}{}:
		return func() { <-slots }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait to run %s: %w", Path, ctx.Err())
	}
}

// ErrUnavailable is an evaluator's own failure, not the script's: the
// child process could not be started. A caller reads it as "try again",
// and it is never memoized.
var ErrUnavailable = errors.New("can't run the policy script")

// Outcome is one input's result: what review(r) returned, or why it
// failed (an *Error for the script's failure).
type Outcome struct {
	Result Result
	Err    error
}

// Evaluation is what an Evaluator made of one script and its inputs.
type Evaluation struct {
	// Compile is src's compile error (an *Error), nil when it compiled.
	Compile error
	// Outcomes are the inputs' outcomes in order, when src compiled.
	Outcomes []Outcome
}

// Evaluator compiles a script and runs it on inputs somewhere other than
// in this process's own memory: a server must not let a repo's script
// (which anyone who can push a review may write) exhaust it. err is the
// evaluator's own failure (wrapping ErrUnavailable) or ctx's; a script
// that fails, runs out of memory or time is an *Error in the Evaluation.
type Evaluator interface {
	Evaluate(ctx context.Context, src []byte, ins []Input) (Evaluation, error)
}

// evaluator is the installed Evaluator; nil evaluates in this process.
var evaluator atomic.Pointer[Evaluator]

// PushEvaluator is an Evaluator that also runs push(p) on ref updates
// (EvaluatePush, as Evaluate runs a review's functions). Under an
// installed Evaluator that is not one, RunAllPush fails with
// ErrUnavailable rather than run the script in this process.
type PushEvaluator interface {
	Evaluator
	EvaluatePush(ctx context.Context, src []byte, ins []PushInput) (Evaluation, error)
}

// UseEvaluator installs e for every Run, RunAll and Check of the process;
// nil goes back to evaluating in this process, which is right for the gs
// CLI (it runs the user's own script) and unit tests. A server installs a
// Subprocess at startup.
func UseEvaluator(e Evaluator) {
	if e == nil {
		evaluator.Store(nil)
		return
	}
	evaluator.Store(&e)
}

func currentEvaluator() Evaluator {
	if p := evaluator.Load(); p != nil {
		return *p
	}
	return nil
}

// Run compiles src and runs it on in, memoized: results by the hash of
// src and in (in.Key standing for its Change when set). A script's result
// depends only on those two, so a page view or a new LGTM re-judges
// without running Starlark. Errors are memoized too, except a canceled
// run's and an evaluator's own failure (ErrUnavailable). A miss takes an
// evaluation slot (MaxConcurrent) and goes to the installed Evaluator, or
// runs in this process when there is none.
func Run(ctx context.Context, src []byte, in Input) (Result, error) {
	out := RunAll(ctx, src, []Input{in})[0]
	return out.Result, out.Err
}

// RunAll is Run on each of ins under one script. The inputs whose result
// is not memoized are evaluated together, in one child process under a
// Subprocess evaluator: what a surface judging many reviews of one repo
// calls to pay for one process start, not one per review.
func RunAll(ctx context.Context, src []byte, ins []Input) []Outcome {
	return runAll(ctx, src, ins, reviewJob)
}

// RunPush compiles src and runs its push(p) on in, memoized and evaluated
// as Run is. A script without push(p) gives an empty Result.
func RunPush(ctx context.Context, src []byte, in PushInput) (Result, error) {
	out := RunAllPush(ctx, src, []PushInput{in})[0]
	return out.Result, out.Err
}

// RunAllPush is RunPush on each of ins under one script, those not
// memoized evaluated together as RunAll's are.
func RunAllPush(ctx context.Context, src []byte, ins []PushInput) []Outcome {
	return runAll(ctx, src, ins, pushJob)
}

// job is what runs one kind of input, a review's Input or a PushInput:
// how its result is keyed, run in this process and sent to an Evaluator.
type job[T any] struct {
	// fn names the function the input runs, for the result limits.
	fn     string
	key    func(srcKey [32]byte, in T) ([32]byte, bool)
	local  func(p *Program, ctx context.Context, in T) (Result, error)
	remote func(e Evaluator, ctx context.Context, src []byte, ins []T) (Evaluation, error)
}

var (
	reviewJob = job[Input]{fn: "review(r)", key: resultKey, local: (*Program).Run, remote: Evaluator.Evaluate}
	pushJob   = job[PushInput]{fn: "push(p)", key: pushKey, local: (*Program).RunPush, remote: evaluatePush}
)

// evaluatePush sends ins to e when it runs push(p), and fails with
// ErrUnavailable when it doesn't: a server's script must never fall back
// to running in its own memory.
func evaluatePush(e Evaluator, ctx context.Context, src []byte, ins []PushInput) (Evaluation, error) {
	pe, ok := e.(PushEvaluator)
	if !ok {
		return Evaluation{}, fmt.Errorf("%w: the installed evaluator does not run push(p)", ErrUnavailable)
	}
	return pe.EvaluatePush(ctx, src, ins)
}

func runAll[T any](ctx context.Context, src []byte, ins []T, j job[T]) []Outcome {
	srcKey := sha256.Sum256(src)
	outs := make([]Outcome, len(ins))
	keys := make([][32]byte, len(ins))
	keyed := make([]bool, len(ins))
	var miss []int
	for i, in := range ins {
		keys[i], keyed[i] = j.key(srcKey, in)
		if keyed[i] {
			if r, ok := results.get(keys[i]); ok {
				outs[i] = Outcome{Result: r.res.clone(), Err: copyErr(r.err)}
				continue
			}
		}
		miss = append(miss, i)
	}
	if len(miss) == 0 {
		return outs
	}
	if err := ctx.Err(); err != nil {
		for _, i := range miss {
			outs[i].Err = canceled(err)
		}
		return outs
	}
	missed := make([]T, len(miss))
	for k, i := range miss {
		missed[k] = ins[i]
	}
	got := evaluate(ctx, src, srcKey, missed, j)
	for k, i := range miss {
		outs[i] = tidy(got[k], src, j.fn)
		got[k] = outs[i]
		if keyed[i] && memoizable(got[k].Err) {
			results.put(keys[i], ran{res: got[k].Result.clone(), err: got[k].Err})
		}
	}
	return outs
}

// Check reports whether src compiles (its top-level code runs), as an
// *Error naming the place in the file, memoized by the hash of src. Under
// a Subprocess evaluator the compile runs in a child process too: top-level
// code is the script's as much as review(r) is.
func Check(ctx context.Context, src []byte) error {
	if len(src) > MaxScriptBytes {
		return scriptTooLarge()
	}
	key := sha256.Sum256(src)
	e := currentEvaluator()
	if e == nil {
		if c, ok := programs.get(key); ok {
			return tidyErr(c.err, src)
		}
	} else if c, ok := checked.get(key); ok {
		return copyErr(c.err)
	}
	release, err := acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	if e == nil {
		_, err := program(src, key)
		return tidyErr(err, src)
	}
	ev, err := e.Evaluate(ctx, src, nil)
	if err != nil {
		return err
	}
	compileErr := tidyErr(ev.Compile, src)
	checked.put(key, compileCheck{err: compileErr, size: 256 + errLen(compileErr)})
	return copyErr(compileErr)
}

// evaluate runs src on ins, which are not memoized, under an evaluation
// slot: in this process, or through the installed Evaluator. A compile
// error is every input's error, and an Evaluator's compile result is
// memoized for Check and the next run.
func evaluate[T any](ctx context.Context, src []byte, srcKey [32]byte, ins []T, j job[T]) []Outcome {
	outs := make([]Outcome, len(ins))
	all := func(err error) []Outcome {
		for i := range outs {
			outs[i] = Outcome{Err: copyErr(err)}
		}
		return outs
	}
	if len(src) > MaxScriptBytes {
		return all(scriptTooLarge())
	}
	e := currentEvaluator()
	if e != nil {
		if c, ok := checked.get(srcKey); ok && c.err != nil {
			return all(c.err)
		}
	}
	release, err := acquire(ctx)
	if err != nil {
		return all(err)
	}
	defer release()
	if e == nil {
		p, err := program(src, srcKey)
		if err != nil {
			return all(err)
		}
		for i, in := range ins {
			outs[i].Result, outs[i].Err = j.local(p, ctx, in)
		}
		return outs
	}
	ev, err := j.remote(e, ctx, src, ins)
	if err != nil {
		return all(err)
	}
	// Check serves this entry as it is, so it holds the tidied error.
	compileErr := tidyErr(ev.Compile, src)
	checked.put(srcKey, compileCheck{err: compileErr, size: 256 + errLen(compileErr)})
	if compileErr != nil {
		return all(compileErr)
	}
	if len(ev.Outcomes) != len(ins) {
		return all(&Error{Msg: fmt.Sprintf("the evaluator returned %d results for %d inputs", len(ev.Outcomes), len(ins))})
	}
	return ev.Outcomes
}

// memoizable reports whether an outcome with err may be memoized: a
// result, or the script's own failure, but not a canceled run nor an
// evaluator that could not run.
func memoizable(err error) bool {
	if err == nil {
		return true
	}
	var e *Error
	return errors.As(err, &e) && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) &&
		!errors.Is(err, ErrUnavailable)
}

func errLen(err error) int {
	if err == nil {
		return 0
	}
	return len(err.Error())
}
