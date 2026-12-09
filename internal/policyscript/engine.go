package policyscript

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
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
	// review and always are nil when the script leaves them out; it
	// defines one of them at least. push is nil when it has none.
	review, always, push *starlark.Function
	ownersBypass         *bool
	agentsBypass         *bool
	prints               []string
	// groups are the named group()s of the top level, by name.
	groups []Group
}

// bypassName is the top-level constant that turns the owner bypass on or
// off (Result.OwnersBypass); agentsBypassName the one that turns it, and
// the skip-checks override, on or off for agent tokens
// (Result.AgentsBypass).
const (
	bypassName       = "OWNERS_BYPASS"
	agentsBypassName = "AGENTS_BYPASS"
)

// Compile parses src, runs its top-level code and checks that it defines
// review(r) or always(r), that each of those and push(p) takes one
// parameter, and that OWNERS_BYPASS and AGENTS_BYPASS, when set, are
// bools.
func Compile(src []byte) (*Program, error) {
	if len(src) > MaxScriptBytes {
		return nil, scriptTooLarge()
	}
	file, prog, err := starlark.SourceProgramOptions(fileOptions, Path, src, predeclared.Has)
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
	p := &Program{prints: st.prints.lines}
	if p.review, err = function(globals, "review", "r"); err != nil {
		return nil, err
	}
	if p.always, err = function(globals, "always", "r"); err != nil {
		return nil, err
	}
	if p.push, err = function(globals, "push", "p"); err != nil {
		return nil, err
	}
	if p.review == nil && p.always == nil {
		return nil, &Error{Msg: "review(r) is not defined"}
	}
	if p.ownersBypass, err = boolConstant(file, globals, bypassName); err != nil {
		return nil, err
	}
	if p.agentsBypass, err = boolConstant(file, globals, agentsBypassName); err != nil {
		return nil, err
	}
	p.groups = topGroups(globals)
	return p, nil
}

// boolConstant is the top-level constant name as a bool, nil when the
// script does not set it; anything but True or False is an error at its
// assignment.
func boolConstant(file *syntax.File, globals starlark.StringDict, name string) (*bool, error) {
	v, ok := globals[name]
	if !ok {
		return nil, nil
	}
	b, ok := v.(starlark.Bool)
	if !ok {
		return nil, &Error{Pos: assignPos(file, name), Msg: fmt.Sprintf("%s must be True or False, got %s", name, v.Type())}
	}
	return new(bool(b)), nil
}

// function is the global name as a function of one parameter, param;
// nil when the script does not define it.
func function(globals starlark.StringDict, name, param string) (*starlark.Function, error) {
	v, ok := globals[name]
	if !ok {
		return nil, nil
	}
	fn, ok := v.(*starlark.Function)
	if !ok {
		return nil, &Error{Msg: fmt.Sprintf("%s must be a function, got %s", name, v.Type())}
	}
	if fn.NumParams() != 1 || fn.HasVarargs() || fn.HasKwargs() {
		return nil, &Error{Pos: posString(fn.Position()), Msg: fmt.Sprintf("%s must take one parameter, %s(%s)", name, name, param)}
	}
	return fn, nil
}

// assignPos is where the top-level assignment to name is, "" when there
// is none.
func assignPos(f *syntax.File, name string) string {
	for _, stmt := range f.Stmts {
		a, ok := stmt.(*syntax.AssignStmt)
		if !ok {
			continue
		}
		if id, ok := a.LHS.(*syntax.Ident); ok && id.Name == name {
			return posString(id.NamePos)
		}
	}
	return ""
}

// label names the functions a review's run calls, for the result limits'
// errors.
func (p *Program) label() string {
	switch {
	case p.always == nil:
		return "review(r)"
	case p.review == nil:
		return "always(r)"
	}
	return "always(r) and review(r)"
}

// Run calls always(r) and review(r) with in, those the script defines,
// on one step budget. always(r)'s requirements come first, marked
// Always; its r has no checks, so nothing a check reports can reach
// them. The Result carries what the script printed even when Run fails.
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
	var reqs []Requirement
	if p.always != nil {
		r := newObject("review", reviewAttrs(in))
		r.unavailable = map[string]string{"checks": "r.checks is not available in always(r)"}
		r.Freeze()
		got, err := p.call(ctx, thread, st, p.always, "always(r)", r)
		if err != nil {
			return Result{Prints: st.prints.lines}, err
		}
		for i := range got {
			got[i].Always = true
		}
		reqs = got
	}
	var checks *checksValue
	if p.review != nil {
		var r *object
		r, checks = newReview(in, thread)
		r.Freeze()
		got, err := p.call(ctx, thread, st, p.review, "review(r)", r)
		if err != nil {
			return Result{Prints: st.prints.lines}, err
		}
		reqs = append(reqs, got...)
	}
	res := Result{Prints: st.prints.lines}
	// A failed run reports no pending checks: there is no verdict to be
	// provisional, and what it read may be over the limits.
	pending := reportable(checks.pendingNames(), reqs)
	groups := namedGroups(p.groups, reqs)
	if e := bound(p.label(), reqs, pending, groups); e != nil {
		fn := p.review
		if fn == nil {
			fn = p.always
		}
		e.Pos = posString(fn.Position())
		return res, e
	}
	if len(reqs) > 0 {
		res.Requirements = reqs
	}
	res.Pending = pending
	res.Groups = groups
	if p.ownersBypass != nil {
		res.OwnersBypass = new(*p.ownersBypass)
	}
	if p.agentsBypass != nil {
		res.AgentsBypass = new(*p.agentsBypass)
	}
	return res, nil
}

// RunPush calls push(p) with in. A script without push(p) asks for
// nothing, and its Result is empty. The Result carries what the script
// printed even when RunPush fails.
func (p *Program) RunPush(ctx context.Context, in PushInput) (Result, error) {
	if p.push == nil {
		return Result{}, nil
	}
	if err := ctx.Err(); err != nil {
		return Result{Prints: append([]string(nil), p.prints...)}, canceled(err)
	}
	thread, st := newThread(p.prints)
	stop := context.AfterFunc(ctx, func() {
		st.canceled.Store(true)
		thread.Cancel("canceled")
	})
	defer stop()
	v, err := starlark.Call(thread, p.push, starlark.Tuple{newPush(in)}, nil)
	res := Result{Prints: st.prints.lines}
	if err != nil {
		if st.canceled.Load() && ctx.Err() != nil {
			return res, canceled(ctx.Err())
		}
		return res, toError(err, st.exhausted)
	}
	reqs, err := pushRequirements(p.push, v)
	if err != nil {
		return res, err
	}
	if e := bound("push(p)", reqs, nil, nil); e != nil {
		e.Pos = posString(p.push.Position())
		return res, e
	}
	res.Requirements = reqs
	return res, nil
}

// pushRequirements checks push(p)'s return value: a list or tuple of
// check()s, or None. A push only runs checks; who may push is for
// permissions, so nothing else means anything here.
func pushRequirements(fn *starlark.Function, v starlark.Value) ([]Requirement, error) {
	if v == starlark.None {
		return nil, nil
	}
	bad := func(msg string) error {
		return &Error{Pos: posString(fn.Position()), Msg: msg}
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
		return nil, bad(fmt.Sprintf("push(p) must return a list of checks or None, got %s", v.Type()))
	}
	out := make([]Requirement, 0, len(items))
	for i, it := range items {
		rv, ok := it.(*requirementValue)
		if !ok {
			return nil, bad(fmt.Sprintf("push(p) returned %s at index %d, want a check", it.Type(), i))
		}
		switch {
		case rv.req.Kind != KindCheck:
			return nil, bad(fmt.Sprintf("push(p) returned %s at index %d; push(p) returns only checks", rv.req.Kind, i))
		case rv.req.Per == PerReview:
			return nil, bad(fmt.Sprintf("push(p) returned %s at index %d; a push has no review, so its checks can't be per = %q", rv.req.String(), i, PerReview))
		}
		out = append(out, rv.req)
	}
	return cloneReqs(out), nil
}

// call calls fn (named name, "review(r)") with arg on thread and checks
// what it returned. Every failure is an *Error.
func (p *Program) call(ctx context.Context, thread *starlark.Thread, st *threadState, fn *starlark.Function, name string, arg starlark.Value) ([]Requirement, error) {
	v, err := starlark.Call(thread, fn, starlark.Tuple{arg}, nil)
	if err != nil {
		if st.canceled.Load() && ctx.Err() != nil {
			return nil, canceled(ctx.Err())
		}
		return nil, toError(err, st.exhausted)
	}
	return requirements(fn, name, v)
}

// requirements checks the return value of fn, named name: a list or tuple
// of requirements, or None. on_fail belongs to push(p), the only place a
// check can revert anything.
func requirements(fn *starlark.Function, name string, v starlark.Value) ([]Requirement, error) {
	bad := func(msg string) error {
		return &Error{Pos: posString(fn.Position()), Msg: msg}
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
		return nil, bad(fmt.Sprintf("%s must return a list of requirements or None, got %s", name, v.Type()))
	}
	out := make([]Requirement, 0, len(items))
	for i, it := range items {
		rv, ok := it.(*requirementValue)
		if !ok {
			return nil, bad(fmt.Sprintf("%s returned %s at index %d, want a requirement", name, it.Type(), i))
		}
		if rv.req.OnFail != "" {
			return nil, bad(fmt.Sprintf("%s returned %s at index %d; on_fail is only for checks push(p) returns", name, rv.req.String(), i))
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

// reportable are the names of pending that reqs ask for as per-review
// checks. r.checks holds only per-review results of the checks the base
// branch's script asks for, so a read of any other name (a check the
// script never asks for, or asks for only per batch) can never be
// answered: it reads as state "none" and never makes the verdict
// provisional.
func reportable(pending []string, reqs []Requirement) []string {
	if len(pending) == 0 {
		return pending
	}
	asked := map[string]bool{}
	var walk func([]Requirement)
	walk = func(rs []Requirement) {
		for _, r := range rs {
			if r.Kind == KindCheck && r.Per == PerReview {
				asked[r.Name] = true
			}
			walk(r.Children)
		}
	}
	walk(reqs)
	out := pending[:0]
	for _, n := range pending {
		if asked[n] {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// topGroups are the named group()s globals holds, in name order of their
// group names, each name once (the first global, by global name, wins).
func topGroups(globals starlark.StringDict) []Group {
	var out []Group
	for _, k := range globals.Keys() {
		g, ok := globals[k].(*groupValue)
		if !ok || g.g.Name == "" || slices.ContainsFunc(out, func(o Group) bool { return o.Name == g.g.Name }) {
			continue
		}
		out = append(out, Group{Name: g.g.Name, Handles: append([]string(nil), g.g.Handles...)})
	}
	slices.SortFunc(out, func(a, b Group) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// namedGroups are top and the named groups reqs use, nested ones
// included, each name once (top's first), in name order.
func namedGroups(top []Group, reqs []Requirement) []Group {
	out := cloneGroups(top)
	var walk func([]Requirement)
	walk = func(rs []Requirement) {
		for _, r := range rs {
			for _, g := range r.By {
				if g.Builtin != "" || g.Name == "" || slices.ContainsFunc(out, func(o Group) bool { return o.Name == g.Name }) {
					continue
				}
				out = append(out, Group{Name: g.Name, Handles: append([]string(nil), g.Handles...)})
			}
			walk(r.Children)
		}
	}
	walk(reqs)
	slices.SortFunc(out, func(a, b Group) int { return strings.Compare(a.Name, b.Name) })
	return out
}
