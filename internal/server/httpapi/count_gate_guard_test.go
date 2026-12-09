package httpapi

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestCountGrowingCallSitesAreGated is a guard test: every write path
// that grows a capped count must call the gate for that count, and a new call
// site fails here by default so a human has to either gate it or justify it in
// the allowlist below.
//
// It exists because the count caps have no single chokepoint. Freezing used to
// be one gate in billing.ReadOnlyReason; now that a count overage refuses only
// the offending action, enforcement is spread across repoQuotaExceeded,
// seatQuotaExceeded and collabQuotaExceeded, each wired separately into the
// JSON API handlers and the SSR handlers. Today the pairing is correct. This
// test is about keeping it correct.
//
// WHAT IT CANNOT SEE. Read this before trusting it, because a guard test that
// is over-trusted is worse than no guard test:
//
//   - It is SYNTACTIC. It matches call expressions by their printed form, so a
//     gate is "called" if its name appears in a call in the function. It does
//     not know types. Renaming the registry field from repos to something else
//     would make the growth sites invisible; the baseline counts at the bottom
//     of each target exist to make that failure loud rather than silent.
//   - It cannot tell a gate passed the WRONG NAMESPACE from a correct one, and
//     it cannot tell a gate whose RESULT IS DISCARDED from one that returns
//     early. `if s.repoQuotaExceeded(ctx, someOtherNS) {}` satisfies it.
//   - It cannot see ORDER. A gate called after the growth passes.
//   - It resolves ONE KIND OF INDIRECTION only: a helper with no gate of its
//     own passes when every in-package caller of it is gated. Growth reached
//     through an interface, a callback, another package, or a goroutine is
//     invisible.
//   - It only walks internal/server/httpapi and ui/server. Growth elsewhere is
//     out of scope by construction, including the GitHub installation
//     membership sync (internal/server/identity/namespace, oms.Upsert), which
//     bypasses the seat gate on purpose so the local projection always mirrors
//     the real GitHub org (documented at plan_gate.go's seatQuotaExceeded).
//     Also out of scope for the same reason: the repos.Create site in
//     internal/server/demoseed (one fixed public demo repo at boot). It is not
//     reachable from a user request, and gating it would delete the demo
//     rather than enforce a cap.
//
// IT DOES NOT COVER THE MEMBER SET GROWING ON A LAND, and that is the sharpest
// statement of its limits. The member set grows when an owners.toml edit
// LANDS, which is not a call to any of the functions below; it is a git ref
// moving. No amount of call-site pairing finds a hole of that shape, which is
// why that case has its own behavioural test (land_member_gate_test.go)
// rather than being folded in here.
func TestCountGrowingCallSitesAreGated(t *testing.T) {
	t.Parallel()
	pkgs := map[string]string{
		"internal/server/httpapi": ".",
		"ui/server":               filepath.Join("..", "..", "..", "ui", "server"),
	}
	targets := []growthTarget{
		// ui/server creates no repos of its own: its GitHub import and create
		// forms go through ImportGitHubRepo and CreateGitHubRepo here.
		{
			what:      "registry.Store.Create (repo count)",
			grow:      regexp.MustCompile(`(^|\.)[Rr]epos\.Create$`),
			gate:      regexp.MustCompile(`(^|\.)[Rr]epoQuotaExceeded$`),
			growFuncs: map[string]int{"internal/server/httpapi": 3, "ui/server": 0},
		},
		{
			what:      "namespace.AddOrgMember (org member count)",
			grow:      regexp.MustCompile(`(^|\.)AddOrgMember$`),
			gate:      regexp.MustCompile(`(^|\.)[Ss]eatQuotaExceeded$`),
			growFuncs: map[string]int{"internal/server/httpapi": 1, "ui/server": 1},
		},
	}

	for _, tc := range targets {
		for pkg, dir := range pkgs {
			funcs := parseCallGraph(t, dir)
			growFuncs := 0
			for _, fn := range funcs {
				if !fn.matches(tc.grow) {
					continue
				}
				growFuncs++
				if reason, ok := tc.allow[pkg+":"+fn.short]; ok {
					t.Logf("%s: %s in %s is an allowed exception: %s", pkg, tc.what, fn.short, reason)
					continue
				}
				if gatedTransitively(funcs, fn.key, tc.gate) {
					continue
				}
				t.Errorf("%s: %s grows a capped count in %s (%s) without calling its gate.\n"+
					"Call the gate in that function, or in every in-package caller of it, "+
					"or add it to this target's allowlist with a written reason.",
					pkg, tc.what, fn.key, fn.pos)
			}
			if want := tc.growFuncs[pkg]; growFuncs < want {
				t.Errorf("%s: found %d functions containing a call to %s, expected at least %d. "+
					"Either such a function was removed or merged into another (lower the baseline) "+
					"or the matcher stopped recognizing them, in which case this whole test is now vacuous.",
					pkg, growFuncs, tc.what, want)
			}
		}
	}
}

// growthTarget pairs a count-growing call with the gate that must precede it.
// growFuncs is the per-package baseline count of FUNCTIONS that contain at
// least one matching call (not call sites: a function with two of them counts
// once). It keeps a matcher that has stopped matching from passing silently;
// allow is the documented exception list, keyed "<pkg>:<function>".
type growthTarget struct {
	what      string
	grow      *regexp.Regexp
	gate      *regexp.Regexp
	growFuncs map[string]int
	allow     map[string]string
}

// declaredFunc is one top-level function or method and the set of call names
// its body makes, each recorded twice: as the full printed selector chain
// ("s.opts.Repos.Create") and as the bare trailing name ("Create"), so a
// pattern can be written against either.
//
// key is receiver-qualified ("(*Server).handleReposCreate") because a package
// really does declare the same method name on several types; keying the map on
// the bare name would silently drop all but one of them, and a dropped
// function is a growth site this test never looks at. short is the bare name,
// which is what a call expression carries.
type declaredFunc struct {
	key   string
	short string
	pos   string
	calls map[string]struct{}
}

func (f *declaredFunc) matches(re *regexp.Regexp) bool {
	for c := range f.calls {
		if re.MatchString(c) {
			return true
		}
	}
	return false
}

// gatedTransitively reports whether the function at key calls the gate itself,
// or is a helper every in-package caller of which is gated. The "every" is the
// point: adding one ungated caller of a gated helper turns the whole helper
// red. A function with no in-package callers can only satisfy the check by
// calling the gate, so an entry point can never pass vacuously.
//
// Caller edges are matched on the BARE name, so two same-named methods share
// each other's callers. That errs toward more callers, and more callers can
// only make "every caller is gated" harder to satisfy, so the imprecision
// cannot turn a red result green.
func gatedTransitively(funcs map[string]*declaredFunc, key string, gate *regexp.Regexp) bool {
	gated := map[string]bool{}
	for k, f := range funcs {
		gated[k] = f.matches(gate)
	}
	for changed := true; changed; {
		changed = false
		for k, f := range funcs {
			if gated[k] {
				continue
			}
			callers := 0
			all := true
			for ck, cf := range funcs {
				if ck == k {
					continue
				}
				if _, calls := cf.calls[f.short]; !calls {
					continue
				}
				callers++
				if !gated[ck] {
					all = false
				}
			}
			if callers > 0 && all {
				gated[k] = true
				changed = true
			}
		}
	}
	return gated[key]
}

// parseCallGraph parses the non-test Go files in dir into one declaredFunc per
// top-level function or method. Calls inside function literals are attributed
// to the enclosing declaration, which is what the gate question is about.
//
// Files are read straight off disk rather than through go/packages: build tags
// are deliberately ignored so a growth site behind one is still examined, and
// the guard must not depend on a tool package the repo does not otherwise use.
func parseCallGraph(t *testing.T, dir string) map[string]*declaredFunc {
	t.Helper()
	fset := token.NewFileSet()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	out := map[string]*declaredFunc{}
	for _, ent := range ents {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", filepath.Join(dir, name), err)
		}
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			f := &declaredFunc{
				key:   receiverPrefix(fd) + fd.Name.Name,
				short: fd.Name.Name,
				pos:   name + ":" + strconv.Itoa(fset.Position(fd.Pos()).Line),
				calls: map[string]struct{}{},
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if s := selectorText(call.Fun); s != "" {
					f.calls[s] = struct{}{}
					if i := strings.LastIndex(s, "."); i >= 0 {
						f.calls[s[i+1:]] = struct{}{}
					}
				}
				return true
			})
			if prev, dup := out[f.key]; dup {
				t.Fatalf("two declarations share the key %q (%s and %s); "+
					"the guard would only examine one of them", f.key, prev.pos, f.pos)
			}
			out[f.key] = f
		}
	}
	if len(out) == 0 {
		t.Fatalf("parsed no functions in %s; the guard would be vacuous", dir)
	}
	return out
}

// selectorText prints an identifier or a dotted selector chain, and "" for
// anything else (a call on an index expression, a call of a call, ...). Those
// are not shapes any gate or growth site is written in.
func selectorText(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		if base := selectorText(v.X); base != "" {
			return base + "." + v.Sel.Name
		}
		return v.Sel.Name
	}
	return ""
}

// receiverPrefix renders a method's receiver type as "(T)." or "(*T).", and ""
// for a plain function.
func receiverPrefix(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return ""
	}
	switch t := fd.Recv.List[0].Type.(type) {
	case *ast.StarExpr:
		return "(*" + selectorText(t.X) + ")."
	default:
		return "(" + selectorText(fd.Recv.List[0].Type) + ")."
	}
}
