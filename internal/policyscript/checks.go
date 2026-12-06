package policyscript

import (
	"fmt"
	"slices"
	"strings"

	"go.starlark.net/starlark"
)

// findingSteps is what reading one finding charges: building an object of
// ten fields.
const findingSteps = 10

// checksValue is r.checks: the review's per-review check results by name,
// read-only. A name with no entry reads as state "none" rather than a
// KeyError, so a script can ask for a check and read it in the same
// function before the check was ever requested. Each read of a result
// that has not finished is recorded (pending), since the verdict built
// on it is provisional until it does; the run keeps only the reads of
// checks it asks for per review (reportable), the only ones that can
// ever report.
type checksValue struct {
	results map[string]CheckResult
	names   []string
	// t is the run's thread, charged for each result built: indexing
	// reaches Get with no thread of its own.
	t       *starlark.Thread
	built   map[string]*object
	pending map[string]bool
}

var (
	_ starlark.Mapping   = (*checksValue)(nil)
	_ starlark.Container = (*checksValue)(nil)
	_ starlark.Sequence  = (*checksValue)(nil)
	_ starlark.HasAttrs  = (*checksValue)(nil)
)

func newChecks(results map[string]CheckResult, t *starlark.Thread) *checksValue {
	names := make([]string, 0, len(results))
	for n := range results {
		names = append(names, n)
	}
	slices.Sort(names) // a Go map's order is random; the script's must not be
	return &checksValue{results: results, names: names, t: t, built: map[string]*object{}, pending: map[string]bool{}}
}

func (c *checksValue) Type() string         { return "checks" }
func (c *checksValue) Freeze()              {}
func (c *checksValue) Truth() starlark.Bool { return len(c.names) > 0 }
func (c *checksValue) Len() int             { return len(c.names) }
func (c *checksValue) Hash() (uint32, error) {
	return 0, fmt.Errorf("unhashable type: checks")
}

func (c *checksValue) String() string {
	return "checks(" + strings.Join(c.names, ", ") + ")"
}

// Iterate lists the names with an entry, in order; it reads no result.
func (c *checksValue) Iterate() starlark.Iterator { return &namesIter{names: c.names} }

// Get is r.checks[name]: the entry, or a result with state "none".
func (c *checksValue) Get(k starlark.Value) (starlark.Value, bool, error) {
	name, err := checkName(k)
	if err != nil {
		return nil, false, err
	}
	return c.read(name), true, nil
}

// Has is `name in r.checks`: whether the name has an entry. The answer
// can change when results arrive, so it counts as a read.
func (c *checksValue) Has(k starlark.Value) (bool, error) {
	name, err := checkName(k)
	if err != nil {
		return false, err
	}
	r, ok := c.results[name]
	c.note(name, r)
	return ok, nil
}

func (c *checksValue) Attr(name string) (starlark.Value, error) {
	if name != "get" {
		return nil, nil // no such attribute
	}
	return starlark.NewBuiltin("get", func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var k, def starlark.Value = nil, starlark.None
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &k, &def); err != nil {
			return nil, err
		}
		name, err := checkName(k)
		if err != nil {
			return nil, errorf(b, "%v", err)
		}
		if r, ok := c.results[name]; !ok {
			c.note(name, r)
			return def, nil
		}
		return c.read(name), nil
	}), nil
}

func (c *checksValue) AttrNames() []string { return []string{"get"} }

func checkName(k starlark.Value) (string, error) {
	s, ok := starlark.AsString(k)
	if !ok {
		return "", fmt.Errorf("checks are named by strings, got %s", k.Type())
	}
	return s, nil
}

// note records a read of name's result r when it has not finished.
func (c *checksValue) note(name string, r CheckResult) {
	if r.State == "" {
		r.State = CheckNone
	}
	if !r.Finished() {
		c.pending[name] = true
	}
}

// read is name's result as a frozen object, built once per run.
func (c *checksValue) read(name string) *object {
	r := c.results[name]
	c.note(name, r)
	if o, ok := c.built[name]; ok {
		return o
	}
	charge(c.t, 1+len(r.Labels)+findingSteps*len(r.Findings))
	o := checkResultValue(r)
	o.Freeze()
	c.built[name] = o
	return o
}

// pendingNames are the names read whose results had not finished, sorted.
func (c *checksValue) pendingNames() []string {
	if c == nil || len(c.pending) == 0 {
		return nil
	}
	out := make([]string, 0, len(c.pending))
	for n := range c.pending {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

func checkResultValue(r CheckResult) *object {
	state := r.State
	if state == "" {
		state = CheckNone
	}
	findings := make([]starlark.Value, len(r.Findings))
	for i, f := range r.Findings {
		findings[i] = findingValue(f)
	}
	return newObject("check_result", starlark.StringDict{
		"state":    starlark.String(state),
		"outcome":  starlark.String(r.Outcome),
		"labels":   stringList(r.Labels),
		"findings": starlark.NewList(findings),
		"summary":  starlark.String(r.Summary),
		"url":      starlark.String(r.URL),
	})
}

func findingValue(f Finding) *object {
	var by starlark.Value = starlark.None
	if f.DismissedBy != nil {
		by = authorValue(*f.DismissedBy)
	}
	return newObject("finding", starlark.StringDict{
		"key":              starlark.String(f.Key),
		"severity":         starlark.String(f.Severity),
		"path":             starlark.String(f.Path),
		"line":             starlark.MakeInt(f.Line),
		"message":          starlark.String(f.Message),
		"detail":           starlark.String(f.Detail),
		"dismissed":        starlark.Bool(f.Dismissed),
		"dismissed_by":     by,
		"dismissed_reason": starlark.String(f.DismissedReason),
		"dismissed_as":     starlark.String(f.DismissedAs),
	})
}

// namesIter iterates r.checks' names.
type namesIter struct {
	names []string
	i     int
}

func (it *namesIter) Next(p *starlark.Value) bool {
	if it.i >= len(it.names) {
		return false
	}
	*p = starlark.String(it.names[it.i])
	it.i++
	return true
}

func (it *namesIter) Done() {}
