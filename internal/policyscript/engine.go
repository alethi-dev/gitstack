package policyscript

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync/atomic"

	"go.starlark.net/resolve"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// DefaultMaxSteps is the step budget of one run: top-level code at
// Compile, and each call of review(r). Starlark counts 10 steps per call
// or loop iteration, and the builtins charge for their own work (the
// glob helpers pattern segments times path segments per comparison,
// diff() a step per line). Ten million steps is a tenth of a second of
// plain Starlark, or a quarter of a second of glob matching, so a runaway
// loop stops fast and a hosted server doesn't stall on one; a script can
// still walk a 20,000-file stack with a few calls per file a dozen times
// over. A million would leave room for only one or two such walks.
const DefaultMaxSteps = 10_000_000

// maxPrintBytes caps what a run keeps of the script's print output.
const maxPrintBytes = 64 << 10

// fileOptions are the Starlark dialect policy.star is written in: the
// defaults (no while, no recursion, no top-level if/for, no global
// reassignment) plus set().
var fileOptions = &syntax.FileOptions{Set: true}

// Program is a compiled policy script with its top-level code run. It is
// safe for concurrent use.
type Program struct {
	review *starlark.Function
	prints []string
}

// Compile parses src, runs its top-level code and checks that it defines
// review(r).
func Compile(src []byte) (*Program, error) {
	if len(src) > MaxScriptBytes {
		return nil, scriptTooLarge()
	}
	_, prog, err := starlark.SourceProgramOptions(fileOptions, Path, src, predeclared.Has)
	if err != nil {
		return nil, toError(err, false)
	}
	if prog.NumLoads() > 0 {
		_, pos := prog.Load(0)
		return nil, &Error{Pos: posString(pos), Msg: "load is not supported in policy.star"}
	}
	thread, st := newThread(nil)
	globals, err := prog.Init(thread, predeclared)
	if err != nil {
		return nil, toError(err, st.exhausted)
	}
	globals.Freeze()
	v, ok := globals["review"]
	if !ok {
		return nil, &Error{Msg: "review(r) is not defined"}
	}
	fn, ok := v.(*starlark.Function)
	if !ok {
		return nil, &Error{Msg: fmt.Sprintf("review must be a function, got %s", v.Type())}
	}
	if fn.NumParams() != 1 || fn.HasVarargs() || fn.HasKwargs() {
		return nil, &Error{Pos: posString(fn.Position()), Msg: "review must take one parameter, review(r)"}
	}
	return &Program{review: fn, prints: st.prints.lines}, nil
}

// Run calls review(r) with in. The Result carries what the script
// printed even when Run fails.
func (p *Program) Run(ctx context.Context, in Input) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{Prints: append([]string(nil), p.prints...)}, canceled(err)
	}
	thread, st := newThread(p.prints)
	stop := context.AfterFunc(ctx, func() {
		st.canceled.Store(true)
		thread.Cancel("canceled")
	})
	defer stop()
	r, checks := newReview(in, thread)
	r.Freeze()
	v, err := starlark.Call(thread, p.review, starlark.Tuple{r}, nil)
	res := Result{Prints: st.prints.lines}
	if err != nil {
		if st.canceled.Load() && ctx.Err() != nil {
			return res, canceled(ctx.Err())
		}
		return res, toError(err, st.exhausted)
	}
	reqs, err := p.requirements(v)
	if err != nil {
		return res, err
	}
	// A failed run reports no pending checks: there is no verdict to be
	// provisional, and what it read may be over the limits.
	pending := checks.pendingNames()
	if e := bound("review(r)", reqs, pending); e != nil {
		e.Pos = posString(p.review.Position())
		return res, e
	}
	res.Requirements, res.Pending = reqs, pending
	return res, nil
}

// requirements checks review(r)'s return value.
func (p *Program) requirements(v starlark.Value) ([]Requirement, error) {
	bad := func(msg string) error {
		return &Error{Pos: posString(p.review.Position()), Msg: msg}
	}
	if v == starlark.None {
		return nil, nil
	}
	var items []starlark.Value
	switch v := v.(type) {
	case *starlark.List:
		for i := range v.Len() {
			items = append(items, v.Index(i))
		}
	case starlark.Tuple:
		items = v
	default:
		return nil, bad(fmt.Sprintf("review(r) must return a list of requirements or None, got %s", v.Type()))
	}
	out := make([]Requirement, 0, len(items))
	for i, it := range items {
		rv, ok := it.(*requirementValue)
		if !ok {
			return nil, bad(fmt.Sprintf("review(r) returned %s at index %d, want a requirement", it.Type(), i))
		}
		out = append(out, rv.req)
	}
	// A top-level group's handles are shared by every run; copy them out.
	return cloneReqs(out), nil
}

// threadState is what a thread's callbacks record: its print output,
// whether it ran out of steps and whether its context canceled it.
type threadState struct {
	prints    printer
	exhausted bool
	canceled  atomic.Bool
}

// newThread makes a thread with the step budget and print capture, its
// output starting with prior.
func newThread(prior []string) (*starlark.Thread, *threadState) {
	st := &threadState{}
	for _, l := range prior {
		st.prints.add(l)
	}
	t := &starlark.Thread{
		Name:  Path,
		Print: func(_ *starlark.Thread, msg string) { st.prints.add(msg) },
		OnMaxSteps: func(t *starlark.Thread) {
			st.exhausted = true
			t.Cancel("step budget exhausted")
		},
	}
	t.SetMaxExecutionSteps(DefaultMaxSteps)
	return t, st
}

// printer keeps print output up to maxPrintBytes, each line counted with
// what holding it costs (printLineCost), so a flood of empty prints is
// bounded as a flood of long ones is.
type printer struct {
	lines     []string
	bytes     int
	truncated bool
}

func (p *printer) add(msg string) {
	if p.truncated {
		return
	}
	n := printLineCost + len(msg)
	if p.bytes+n > maxPrintBytes {
		p.truncated = true
		p.lines = append(p.lines, "(print output truncated)")
		return
	}
	p.bytes += n
	p.lines = append(p.lines, msg)
}

// printLineCost is what one kept line costs beyond its bytes: a string
// header, in the child and in every decoded result.
const printLineCost = 16

// charge adds n steps of a builtin's own work to the thread's count; the
// interpreter stops the run when the count passes the budget.
func charge(t *starlark.Thread, n int) {
	if n > 0 {
		t.Steps += uint64(n)
	}
}

func canceled(err error) *Error {
	return &Error{Msg: "evaluation canceled: " + err.Error(), err: err}
}

// toError turns a Starlark error into an *Error at its place in
// policy.star. exhausted: the run ran out of steps.
func toError(err error, exhausted bool) *Error {
	var (
		syn  syntax.Error
		res  resolve.ErrorList
		eval *starlark.EvalError
	)
	switch {
	case errors.As(err, &syn):
		return &Error{Pos: posString(syn.Pos), Msg: syn.Msg}
	case errors.As(err, &res) && len(res) > 0:
		return &Error{Pos: posString(res[0].Pos), Msg: res[0].Msg}
	case errors.As(err, &eval):
		e := &Error{Msg: eval.Msg}
		for i := len(eval.CallStack) - 1; i >= 0; i-- {
			if pos := eval.CallStack[i].Pos; pos.Filename() == Path {
				e.Pos = posString(pos)
				break
			}
		}
		if exhausted {
			e.Msg = fmt.Sprintf("step budget exhausted (%d steps)", DefaultMaxSteps)
		}
		return e
	}
	return &Error{Msg: err.Error()}
}

func posString(p syntax.Position) string {
	if !p.IsValid() {
		return ""
	}
	if p.Col <= 0 {
		return strconv.Itoa(int(p.Line))
	}
	return fmt.Sprintf("%d:%d", p.Line, p.Col)
}

// errorf is a builtin's error, named after it like Starlark's own
// argument errors.
func errorf(b *starlark.Builtin, format string, args ...any) error {
	return fmt.Errorf("%s: %s", b.Name(), fmt.Sprintf(format, args...))
}
