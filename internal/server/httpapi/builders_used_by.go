package httpapi

import (
	"context"
	"slices"
	"strconv"

	"go.starlark.net/syntax"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// builderUses is which checks the base branch's policy.star asks each
// builder for, for the builders list's used_by (what deleting a builder
// leaves without a runner). It reads the script's check(..., by = ...)
// calls without running it: a call whose check name or builder is a
// string literal counts, wherever it is in the script; one that computes
// either is not seen. Nil when the base has no script or it does not
// parse.
func (s *Server) builderUses(ctx context.Context, rec *registry.Repo) map[string][]string {
	if s.settings == nil || rec == nil {
		return nil
	}
	f, err := s.loadPolicyFile(ctx, rec)
	if err != nil {
		log.WarnContext(ctx, "builders: read the base's policy", "repo", rec.QualifiedName(), "err", err)
		return nil
	}
	return checksByBuilder(f.Script)
}

// noBuilder is checksByBuilder's key for the checks that name no builder
// (check(name) with no by), which go to a repo's only builder.
const noBuilder = ""

// checksByBuilder is src's literal check(name, by = builder) calls: check
// names by builder, sorted, each once; the calls with no by under
// noBuilder.
func checksByBuilder(src []byte) map[string][]string {
	if len(src) == 0 {
		return nil
	}
	file, err := (&syntax.FileOptions{Set: true, While: true, TopLevelControl: true, GlobalReassign: true, Recursion: true}).
		Parse(policyscript.Path, src, 0)
	if err != nil {
		return nil
	}
	out := map[string][]string{}
	syntax.Walk(file, func(n syntax.Node) bool {
		call, ok := n.(*syntax.CallExpr)
		if !ok {
			return true
		}
		if fn, ok := call.Fn.(*syntax.Ident); !ok || fn.Name != "check" {
			return true
		}
		name, by := "", ""
		for i, arg := range call.Args {
			if bin, ok := arg.(*syntax.BinaryExpr); ok && bin.Op == syntax.EQ {
				key, _ := bin.X.(*syntax.Ident)
				if key == nil {
					continue
				}
				switch key.Name {
				case "by":
					by = stringLit(bin.Y)
				case "name":
					name = stringLit(bin.Y)
				}
			} else if i == 0 {
				name = stringLit(arg)
			}
		}
		// A check with no by goes to the repo's only builder, if it has
		// exactly one: noBuilder holds those until Builders knows.
		if name != "" && !slices.Contains(out[by], name) {
			out[by] = append(out[by], name)
		}
		return true
	})
	for _, names := range out {
		slices.Sort(names)
	}
	return out
}

// stringLit is e's value when it is a string literal, else "".
func stringLit(e syntax.Expr) string {
	lit, ok := e.(*syntax.Literal)
	if !ok || lit.Token != syntax.STRING {
		return ""
	}
	if s, ok := lit.Value.(string); ok {
		return s
	}
	v, _ := strconv.Unquote(lit.Raw)
	return v
}
