package policyscript

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.starlark.net/starlark"

	"github.com/alethi-dev/gitstack/internal/pathglob"
)

// object is a read-only record in Starlark (the review, an author, a
// commit, a file, a diff), named by its type in error messages:
// `file has no .sizee field or method`.
type object struct {
	typ   string
	attrs starlark.StringDict
	names []string
	// unavailable are fields this record leaves out on purpose, each with
	// the error reading it gives: always(r)'s r has no checks.
	unavailable map[string]string
}

var _ starlark.HasAttrs = (*object)(nil)

func newObject(typ string, attrs starlark.StringDict) *object {
	return &object{typ: typ, attrs: attrs, names: attrs.Keys()}
}

func (o *object) Type() string         { return o.typ }
func (o *object) Truth() starlark.Bool { return true }
func (o *object) Hash() (uint32, error) {
	return 0, fmt.Errorf("unhashable type: %s", o.typ)
}

func (o *object) Freeze() {
	for _, v := range o.attrs {
		v.Freeze()
	}
}

func (o *object) Attr(name string) (starlark.Value, error) {
	if msg, ok := o.unavailable[name]; ok {
		return nil, errors.New(msg)
	}
	return o.attrs[name], nil // nil, nil: no such attribute
}

func (o *object) AttrNames() []string { return o.names }

// String lists the record's fields, methods left out.
func (o *object) String() string {
	var b strings.Builder
	b.WriteString(o.typ)
	b.WriteByte('(')
	first := true
	for _, n := range o.names {
		v := o.attrs[n]
		if _, ok := v.(*starlark.Builtin); ok {
			continue
		}
		if !first {
			b.WriteString(", ")
		}
		first = false
		b.WriteString(n)
		b.WriteString(" = ")
		b.WriteString(v.String())
	}
	b.WriteByte(')')
	return b.String()
}

// newReview builds r, its r.checks reading in.Checks and charging t for
// what it builds.
func newReview(in Input, t *starlark.Thread) (*object, *checksValue) {
	attrs := reviewAttrs(in)
	checks := newChecks(in.Checks, t)
	attrs["checks"] = checks
	return newObject("review", attrs), checks
}

// reviewAttrs are r's fields and helpers, r.checks left out.
func reviewAttrs(in Input) starlark.StringDict {
	overCap := in.DiffOverCap || diffBytes(in.Diffs) > MaxDiffBytes
	globs := map[string][]string{} // checked and split once per run
	authors := make([]starlark.Value, len(in.Authors))
	for i, a := range in.Authors {
		authors[i] = authorValue(a)
	}
	commits := make([]starlark.Value, len(in.Commits))
	for i, c := range in.Commits {
		commits[i] = commitValue(c)
	}
	files := make([]starlark.Value, len(in.Files))
	for i, f := range in.Files {
		files[i] = fileValue(f, "review", true, overCap, in.Diffs)
	}
	stackFiles := make([]starlark.Value, len(in.StackFiles))
	for i, f := range in.StackFiles {
		stackFiles[i] = fileValue(f, "review", false, false, nil)
	}
	return starlark.StringDict{
		"id":            starlark.String(in.ID),
		"title":         starlark.String(in.Title),
		"description":   starlark.String(in.Description),
		"base":          starlark.String(in.Base),
		"branch":        starlark.String(in.Branch),
		"is_lane":       starlark.Bool(in.IsLane),
		"agent":         starlark.Bool(in.Agent),
		"author":        authorValue(in.Author),
		"authors":       starlark.NewList(authors),
		"commits":       starlark.NewList(commits),
		"files":         starlark.NewList(files),
		"stack_files":   starlark.NewList(stackFiles),
		"touches":       globHelper("touches", in.Files, touched, globs),
		"adds":          globHelper("adds", in.Files, added, globs),
		"deletes":       globHelper("deletes", in.Files, deleted, globs),
		"stack_touches": globHelper("stack_touches", in.StackFiles, touched, globs),
	}
}

// newPush builds p: the ref update, who pushed it, the reviews a land
// landed, and its commits and files with their diffs, capped as a
// review's are.
func newPush(in PushInput) *object {
	overCap := in.DiffOverCap || diffBytes(in.Diffs) > MaxDiffBytes
	commits := make([]starlark.Value, len(in.Commits))
	for i, c := range in.Commits {
		commits[i] = commitValue(c)
	}
	files := make([]starlark.Value, len(in.Files))
	for i, f := range in.Files {
		files[i] = fileValue(f, "push", true, overCap, in.Diffs)
	}
	landed := in.Reviews[:min(len(in.Reviews), MaxPushReviews)]
	reviews := make([]starlark.Value, len(landed))
	for i, r := range landed {
		reviews[i] = newObject("push_review", starlark.StringDict{
			"id":     starlark.String(r.ID),
			"author": authorValue(r.Author),
		})
	}
	p := newObject("push", starlark.StringDict{
		"ref":     starlark.String(in.Ref),
		"kind":    starlark.String(in.Kind),
		"before":  starlark.String(in.Before),
		"sha":     starlark.String(in.SHA),
		"pusher":  authorValue(in.Pusher),
		"reviews": starlark.NewList(reviews),
		"commits": starlark.NewList(commits),
		"files":   starlark.NewList(files),
	})
	p.Freeze()
	return p
}

// diffBytes is the size of diffs as MaxDiffBytes counts it.
func diffBytes(diffs map[string]Diff) int {
	n := 0
	for _, d := range diffs {
		for _, l := range d.Added {
			n += len(l) + 1
		}
		for _, l := range d.Removed {
			n += len(l) + 1
		}
	}
	return n
}

func authorValue(a Author) *object {
	return newObject("author", starlark.StringDict{
		"handle": starlark.String(a.Handle),
		"agent":  starlark.Bool(a.Agent),
	})
}

func commitValue(c Commit) *object {
	trailers := starlark.NewDict(len(c.Trailers))
	keys := make([]string, 0, len(c.Trailers))
	for k := range c.Trailers {
		keys = append(keys, k)
	}
	slices.Sort(keys) // a Go map's order is random; the script's must not be
	for _, k := range keys {
		_ = trailers.SetKey(starlark.String(k), stringList(c.Trailers[k]))
	}
	return newObject("commit", starlark.StringDict{
		"sha":          starlark.String(c.SHA),
		"subject":      starlark.String(c.Subject),
		"message":      starlark.String(c.Message),
		"author_email": starlark.String(c.AuthorEmail),
		"trailers":     trailers,
	})
}

// fileValue builds a file of a change, of what ("review" or "push").
// inSlice: f is in r.files or p.files, so diff() may read its lines from
// diffs, unless overCap. diff() builds its result once and charges a step
// per line for it.
func fileValue(f File, what string, inSlice, overCap bool, diffs map[string]Diff) *object {
	var built *object
	diff := starlark.NewBuiltin("diff", func(t *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
			return nil, err
		}
		if !inSlice {
			return nil, errors.New("diff() is only available on r.files")
		}
		if overCap {
			return nil, fmt.Errorf("the %s's diff is over the 1 MiB policy.star cap", what)
		}
		if built == nil {
			d := diffs[f.Path]
			charge(t, len(d.Added)+len(d.Removed))
			built = newObject("diff", starlark.StringDict{
				"added_lines":   stringList(d.Added),
				"removed_lines": stringList(d.Removed),
			})
			built.Freeze() // shared by every call
		}
		return built, nil
	})
	return newObject("file", starlark.StringDict{
		"path":     starlark.String(f.Path),
		"old_path": starlark.String(f.OldPath),
		"status":   starlark.String(f.Status),
		"added":    starlark.MakeInt(f.Added),
		"removed":  starlark.MakeInt(f.Removed),
		"size":     starlark.MakeInt64(f.Size),
		"binary":   starlark.Bool(f.Binary),
		"diff":     diff,
	})
}

func stringList(ss []string) *starlark.List {
	vs := make([]starlark.Value, len(ss))
	for i, s := range ss {
		vs[i] = starlark.String(s)
	}
	return starlark.NewList(vs)
}

// touched lists the paths a file is at for touches: both sides of a
// rename.
func touched(f File) []string {
	if f.OldPath != "" && f.OldPath != f.Path {
		return []string{f.Path, f.OldPath}
	}
	return []string{f.Path}
}

// added lists the paths a file adds: an added file's path, and a rename's
// new path, since the rename creates the file there.
func added(f File) []string {
	switch f.Status {
	case StatusAdded, StatusRenamed:
		return []string{f.Path}
	}
	return nil
}

// deleted lists the paths a file deletes: a deleted file's path, and a
// rename's old path, since the file is gone from there.
func deleted(f File) []string {
	switch f.Status {
	case StatusDeleted:
		return []string{f.Path}
	case StatusRenamed:
		if f.OldPath != "" {
			return []string{f.OldPath}
		}
	}
	return nil
}

// globHelper makes touches, adds, deletes or stack_touches: whether a path
// paths(f) gives for some file matches one of the globs. It charges the
// run for the matcher's work, pattern segments times path segments per
// comparison.
func globHelper(name string, files []File, paths func(File) []string, cache map[string][]string) *starlark.Builtin {
	var split [][]string // every path paths gives, split, on first call
	return starlark.NewBuiltin(name, func(t *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		if len(kwargs) > 0 {
			return nil, errorf(b, "unexpected keyword argument %s", kwargs[0][0])
		}
		if len(args) == 0 {
			return nil, errorf(b, "needs at least one glob")
		}
		globs := make([][]string, 0, len(args))
		for i, a := range args {
			s, ok := starlark.AsString(a)
			if !ok {
				return nil, errorf(b, "argument %d is %s, want a glob string", i+1, a.Type())
			}
			g, ok := cache[s]
			if !ok {
				if _, err := pathglob.Compile(s); err != nil {
					return nil, errorf(b, "%v", err)
				}
				g = strings.Split(s, "/")
				cache[s] = g
			}
			globs = append(globs, g)
		}
		if split == nil {
			split = [][]string{}
			for _, f := range files {
				for _, p := range paths(f) {
					split = append(split, strings.Split(p, "/"))
				}
			}
		}
		cost := 0
		defer func() { charge(t, cost) }()
		for _, xs := range split {
			for _, g := range globs {
				cost += len(g) * len(xs)
				if pathglob.MatchSegments(g, xs) {
					return starlark.True, nil
				}
			}
		}
		return starlark.False, nil
	})
}
