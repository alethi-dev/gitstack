package policyscript

import (
	"fmt"

	"go.starlark.net/starlark"
)

// maxLGTMs is the most LGTMs one lgtms() may ask for.
const maxLGTMs = 10

// predeclared are the names policy.star sees besides Starlark's own.
var predeclared = func() starlark.StringDict {
	d := starlark.StringDict{
		"lgtms":     starlark.NewBuiltin("lgtms", lgtmsBuiltin),
		"reviewers": starlark.NewBuiltin("reviewers", reviewersBuiltin),
		"any_of":    starlark.NewBuiltin("any_of", nestBuiltin(KindAnyOf)),
		"all_of":    starlark.NewBuiltin("all_of", nestBuiltin(KindAllOf)),
		"check":     starlark.NewBuiltin("check", namedBuiltin(KindCheck, "name")),
		"signed":    starlark.NewBuiltin("signed", namedBuiltin(KindSigned, "path")),
		"block":     starlark.NewBuiltin("block", messageBuiltin(KindBlock)),
		"warn":      starlark.NewBuiltin("warn", messageBuiltin(KindWarn)),
		"group":     starlark.NewBuiltin("group", groupBuiltin),
		"OWNERS":    &groupValue{g: Group{Builtin: GroupOwners}},
		"WRITERS":   &groupValue{g: Group{Builtin: GroupWriters}},
		"HUMANS":    &groupValue{g: Group{Builtin: GroupHumans}},
		"AGENTS":    &groupValue{g: Group{Builtin: GroupAgents}},
	}
	d.Freeze()
	return d
}()

// requirementValue is a requirement in Starlark: opaque, made only by the
// builtins.
type requirementValue struct{ req Requirement }

var _ starlark.Value = (*requirementValue)(nil)

func (r *requirementValue) String() string       { return r.req.String() }
func (r *requirementValue) Type() string         { return "requirement" }
func (r *requirementValue) Freeze()              {}
func (r *requirementValue) Truth() starlark.Bool { return true }
func (r *requirementValue) Hash() (uint32, error) {
	return 0, fmt.Errorf("unhashable type: requirement")
}

// groupValue is a group in Starlark: a built-in constant or a group().
type groupValue struct{ g Group }

var _ starlark.Value = (*groupValue)(nil)

func (g *groupValue) String() string        { return g.g.String() }
func (g *groupValue) Type() string          { return "group" }
func (g *groupValue) Freeze()               {}
func (g *groupValue) Truth() starlark.Bool  { return true }
func (g *groupValue) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable type: group") }

func lgtmsBuiltin(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		n      int
		by     starlark.Value = starlark.None
		reason string
	)
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "n", &n, "by?", &by, "reason?", &reason); err != nil {
		return nil, err
	}
	if n < 0 || n > maxLGTMs {
		return nil, errorf(b, "n must be 0 to %d, got %d", maxLGTMs, n)
	}
	groups, err := groupsArg(b, by)
	if err != nil {
		return nil, err
	}
	return &requirementValue{Requirement{Kind: KindLGTMs, N: n, By: groups, Reason: reason}}, nil
}

// groupsArg reads lgtms' by: a group or a list or tuple of them, WRITERS
// when left out.
func groupsArg(b *starlark.Builtin, by starlark.Value) ([]Group, error) {
	switch v := by.(type) {
	case starlark.NoneType:
		return []Group{{Builtin: GroupWriters}}, nil
	case *groupValue:
		return []Group{v.g}, nil
	case *starlark.List, starlark.Tuple:
		seq := v.(starlark.Indexable)
		if seq.Len() == 0 {
			return nil, errorf(b, "by is an empty %s; name at least one group", by.Type())
		}
		out := make([]Group, 0, seq.Len())
		for i := range seq.Len() {
			g, ok := seq.Index(i).(*groupValue)
			if !ok {
				return nil, errorf(b, "by[%d] is %s, want a group", i, seq.Index(i).Type())
			}
			out = append(out, g.g)
		}
		return out, nil
	}
	return nil, errorf(b, "by is %s, want a group or a list of groups", by.Type())
}

func reviewersBuiltin(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var reason string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "reason?", &reason); err != nil {
		return nil, err
	}
	return &requirementValue{Requirement{Kind: KindReviewers, Reason: reason}}, nil
}

// nestBuiltin makes any_of or all_of.
func nestBuiltin(kind Kind) func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error) {
	return func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var reason string
		if err := starlark.UnpackArgs(b.Name(), nil, kwargs, "reason?", &reason); err != nil {
			return nil, err
		}
		if len(args) == 0 {
			return nil, errorf(b, "needs at least one requirement")
		}
		children := make([]Requirement, 0, len(args))
		for i, a := range args {
			rv, ok := a.(*requirementValue)
			if !ok {
				return nil, errorf(b, "argument %d is %s, want a requirement", i+1, a.Type())
			}
			switch rv.req.Kind {
			case KindLGTMs, KindReviewers, KindAnyOf, KindAllOf:
			default:
				return nil, errorf(b, "%s can't be nested; check, signed, block and warn are top level only", rv.req.Kind)
			}
			children = append(children, rv.req)
		}
		return &requirementValue{Requirement{Kind: kind, Children: children, Reason: reason}}, nil
	}
}

// namedBuiltin makes check(name) or signed(path).
func namedBuiltin(kind Kind, param string) func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error) {
	return func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var name, reason string
		if err := starlark.UnpackArgs(b.Name(), args, kwargs, param, &name, "reason?", &reason); err != nil {
			return nil, err
		}
		if name == "" {
			return nil, errorf(b, "%s is empty", param)
		}
		if kind == KindSigned && name[0] == '/' {
			return nil, errorf(b, "path %q is repo-relative, drop the leading /", name)
		}
		return &requirementValue{Requirement{Kind: kind, Name: name, Reason: reason}}, nil
	}
}

// messageBuiltin makes block(message, path = "", detail = "") or
// warn(...): message names the problem in a few words, path is the file it
// is about, detail says the rest.
func messageBuiltin(kind Kind) func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error) {
	return func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var msg, path, detail string
		if err := starlark.UnpackArgs(b.Name(), args, kwargs, "message", &msg, "path?", &path, "detail?", &detail); err != nil {
			return nil, err
		}
		if msg == "" {
			return nil, errorf(b, "message is empty")
		}
		return &requirementValue{Requirement{Kind: kind, Message: msg, Path: path, Detail: detail}}, nil
	}
}

func groupBuiltin(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var name string
	if err := starlark.UnpackArgs(b.Name(), nil, kwargs, "name?", &name); err != nil {
		return nil, err
	}
	if len(args) == 0 {
		return nil, errorf(b, "needs at least one handle")
	}
	if len(args) > MaxGroupHandles {
		return nil, errorf(b, "has %d handles, over the limit of %d", len(args), MaxGroupHandles)
	}
	handles := make([]string, 0, len(args))
	for i, a := range args {
		h, ok := starlark.AsString(a)
		if !ok {
			return nil, errorf(b, "argument %d is %s, want a handle string", i+1, a.Type())
		}
		if h == "" {
			return nil, errorf(b, "argument %d is an empty handle", i+1)
		}
		handles = append(handles, h)
	}
	return &groupValue{g: Group{Name: name, Handles: handles}}, nil
}
