package codesearch

import (
	"bytes"
	"path"
	"regexp"
	"strings"
)

// Import resolution. A qualified reference (qual.Name) or an imported name
// says where its definition lives: the import that binds qual (or Name)
// names a package, module or file, which is either a place in this repo or
// outside it. The rules are per import syntax, not per language grammar:
// Go's import blocks, JS/TS import statements and Python from/import
// lines, read with regular expressions over the file's lines.

// Import is one binding a file's imports create.
type Import struct {
	// Name is the identifier the file uses: a Go package name or alias,
	// a JS/TS namespace or named import, a Python module alias or name.
	Name string
	// Spec is the import as written: a Go import path, a JS module
	// specifier, a Python dotted module.
	Spec string
	// Named marks a JS/TS or Python import of one name from a module
	// (import { Name } from, from m import Name): Name is then a
	// definition in the module, not the module itself.
	Named bool
}

var (
	goImportLineRe  = regexp.MustCompile(`^\s*(?:import\s+)?(?:([\p{L}_][\p{L}\p{N}_]*|\.)\s+)?"([^"]+)"`)
	jsImportFromRe  = regexp.MustCompile(`^\s*import\s+(?:type\s+)?(.+?)\s+from\s+["']([^"']+)["']`)
	jsNamespaceRe   = regexp.MustCompile(`^\*\s+as\s+([\p{L}_$][\p{L}\p{N}_$]*)$`)
	pyFromImportRe  = regexp.MustCompile(`^\s*from\s+(\.*[\w.]*)\s+import\s+(.+)$`)
	pyImportRe      = regexp.MustCompile(`^\s*import\s+([\w.]+)(?:\s+as\s+(\w+))?\s*$`)
	identRunRe      = regexp.MustCompile(`[\p{L}_$][\p{L}\p{N}_$]*`)
	jsNamedImportRe = regexp.MustCompile(`([\p{L}_$][\p{L}\p{N}_$]*)(?:\s+as\s+([\p{L}_$][\p{L}\p{N}_$]*))?`)
)

// fileLang is the import syntax a path's extension implies.
func fileLang(p string) string {
	switch path.Ext(p) {
	case ".go":
		return "go"
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts":
		return "js"
	case ".py":
		return "py"
	}
	return ""
}

// ParseImports reads the imports of a file (its path picks the syntax).
func ParseImports(p string, lines [][]byte) []Import {
	switch fileLang(p) {
	case "go":
		return goImports(lines)
	case "js":
		return jsImports(lines)
	case "py":
		return pyImports(lines)
	}
	return nil
}

func goImports(lines [][]byte) []Import {
	var out []Import
	inBlock := false
	for _, l := range lines {
		t := bytes.TrimSpace(l)
		switch {
		case bytes.HasPrefix(t, []byte("import (")):
			inBlock = true
			continue
		case inBlock && bytes.HasPrefix(t, []byte(")")):
			inBlock = false
			continue
		case !inBlock && !bytes.HasPrefix(t, []byte("import ")):
			// Imports come first; stop at the first declaration.
			if bytes.HasPrefix(t, []byte("func ")) || bytes.HasPrefix(t, []byte("type ")) ||
				bytes.HasPrefix(t, []byte("var ")) || bytes.HasPrefix(t, []byte("const ")) {
				return out
			}
			continue
		}
		m := goImportLineRe.FindSubmatch(t)
		if m == nil {
			continue
		}
		spec := string(m[2])
		name := string(m[1])
		if name == "" || name == "." {
			name = goPackageName(spec)
		}
		if name == "_" {
			continue
		}
		out = append(out, Import{Name: name, Spec: spec})
	}
	return out
}

// goPackageName guesses a Go import's package name from its path: the last
// segment, skipping a major-version suffix (v2) and a gopkg.in ".vN".
func goPackageName(spec string) string {
	segs := strings.Split(spec, "/")
	last := segs[len(segs)-1]
	if len(segs) > 1 && len(last) > 1 && last[0] == 'v' && strings.Trim(last[1:], "0123456789") == "" {
		last = segs[len(segs)-2]
	}
	if i := strings.Index(last, ".v"); i > 0 {
		last = last[:i]
	}
	return strings.ReplaceAll(last, "-", "_")
}

func jsImports(lines [][]byte) []Import {
	var out []Import
	for _, l := range lines {
		m := jsImportFromRe.FindSubmatch(l)
		if m == nil {
			continue
		}
		clause, spec := strings.TrimSpace(string(m[1])), string(m[2])
		if ns := jsNamespaceRe.FindStringSubmatch(clause); ns != nil {
			out = append(out, Import{Name: ns[1], Spec: spec})
			continue
		}
		// default, { a, b as c }
		named := ""
		def := clause
		if i := strings.Index(clause, "{"); i >= 0 {
			def = strings.TrimRight(strings.TrimSpace(clause[:i]), ",")
			if j := strings.Index(clause, "}"); j > i {
				named = clause[i+1 : j]
			}
		}
		if d := strings.TrimSpace(def); d != "" && identRunRe.MatchString(d) && !strings.Contains(d, "*") {
			out = append(out, Import{Name: d, Spec: spec})
		}
		for _, nm := range jsNamedImportRe.FindAllStringSubmatch(named, -1) {
			if nm[1] == "type" && nm[2] == "" {
				continue
			}
			local := nm[1]
			if nm[2] != "" {
				local = nm[2]
			}
			out = append(out, Import{Name: local, Spec: spec, Named: true})
		}
	}
	return out
}

func pyImports(lines [][]byte) []Import {
	var out []Import
	for _, l := range lines {
		if m := pyFromImportRe.FindSubmatch(l); m != nil {
			mod := string(m[1])
			for _, part := range strings.Split(strings.Trim(string(m[2]), "() "), ",") {
				f := strings.Fields(part)
				if len(f) == 0 {
					continue
				}
				local := f[0]
				if len(f) == 3 && f[1] == "as" {
					local = f[2]
				}
				out = append(out, Import{Name: local, Spec: mod, Named: true})
			}
			continue
		}
		if m := pyImportRe.FindSubmatch(l); m != nil {
			mod := string(m[1])
			local := string(m[2])
			if local == "" {
				local = strings.Split(mod, ".")[0]
			}
			out = append(out, Import{Name: local, Spec: mod})
		}
	}
	return out
}

// RepoFiles is what import resolution needs to know about the repo's
// tree: its file paths, and its Go modules (go.mod dir -> module path).
type RepoFiles struct {
	Files     map[string]bool
	Dirs      map[string]bool
	GoModules map[string]string
}

// Resolve places an import: dirs and files in the repo it names (a Go
// package directory, a JS/TS or Python module file or package dir), or
// external when it names nothing here. from is the importing file.
func (rf *RepoFiles) Resolve(from string, imp Import) (targets []string, external bool) {
	switch fileLang(from) {
	case "go":
		if d, ok := rf.goImportDir(imp.Spec); ok {
			return []string{d}, false
		}
		return nil, true
	case "js":
		if !strings.HasPrefix(imp.Spec, ".") {
			return nil, true
		}
		base := path.Join(path.Dir(from), imp.Spec)
		for _, cand := range jsCandidates(base) {
			if rf.Files[cand] {
				return []string{cand}, false
			}
		}
		return nil, true
	case "py":
		spec := imp.Spec
		// A relative import (from .x) starts at the file's package; an
		// absolute one at whichever import root holds it: the repo root, or
		// the file's directory or one of its parents (a script's directory
		// is on its path, and src/ layouts nest the root).
		var roots []string
		if strings.HasPrefix(spec, ".") {
			dots := len(spec) - len(strings.TrimLeft(spec, "."))
			dir := path.Dir(from)
			for i := 1; i < dots; i++ {
				dir = path.Dir(dir)
			}
			roots = []string{dir}
			spec = spec[dots:]
		} else {
			for d := path.Dir(from); ; d = path.Dir(d) {
				roots = append(roots, d)
				if d == "." || d == "/" {
					break
				}
			}
		}
		for _, root := range roots {
			if root == "." {
				root = ""
			}
			if out := rf.pyModule(path.Join(root, strings.ReplaceAll(spec, ".", "/")), imp); len(out) > 0 {
				return out, false
			}
		}
		return nil, true
	}
	return nil, false
}

// pyModule lists what a Python module path names here: a module file, a
// package directory, and, for from pkg import mod, a module of its own.
func (rf *RepoFiles) pyModule(base string, imp Import) []string {
	var out []string
	if imp.Named && base != "" {
		if sub := path.Join(base, imp.Name) + ".py"; rf.Files[sub] {
			out = append(out, sub)
		}
	}
	if base != "" && rf.Files[base+".py"] {
		out = append(out, base+".py")
	}
	if base != "" && rf.Dirs[base] {
		out = append(out, base)
	}
	return out
}

func jsCandidates(base string) []string {
	exts := []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".d.ts"}
	out := []string{base}
	for _, e := range exts {
		out = append(out, base+e)
	}
	for _, e := range exts {
		out = append(out, base+"/index"+e)
	}
	return out
}

// goImportDir maps a Go import path to a repo directory through the
// repo's go.mod module paths, falling back (in a repo with none) to the
// longest suffix of the path that is a directory here, two segments at
// least so a bare "config" never lands on an unrelated folder.
func (rf *RepoFiles) goImportDir(spec string) (string, bool) {
	best, bestLen := "", -1
	for dir, mod := range rf.GoModules {
		if spec != mod && !strings.HasPrefix(spec, mod+"/") {
			continue
		}
		if len(mod) > bestLen {
			best = path.Join(dir, strings.TrimPrefix(strings.TrimPrefix(spec, mod), "/"))
			bestLen = len(mod)
		}
	}
	if bestLen >= 0 {
		if best == "." {
			best = ""
		}
		return best, best == "" || rf.Dirs[best]
	}
	if len(rf.GoModules) > 0 {
		return "", false
	}
	segs := strings.Split(spec, "/")
	for i := 0; i+2 <= len(segs); i++ {
		if d := strings.Join(segs[i:], "/"); rf.Dirs[d] {
			return d, true
		}
	}
	return "", false
}

var goModuleRe = regexp.MustCompile(`(?m)^module\s+"?([^"\s]+)"?`)

// goModulePath reads the module path out of a go.mod file.
func goModulePath(gomod []byte) string {
	if m := goModuleRe.FindSubmatch(gomod); m != nil {
		return string(m[1])
	}
	return ""
}

// inTarget reports whether a file path lies in one of an import's targets
// (a directory's files directly, not its subpackages, or the file).
func inTarget(p string, targets []string) bool {
	for _, t := range targets {
		if p == t || path.Dir(p) == t {
			return true
		}
		if t == "" && !strings.Contains(p, "/") {
			return true
		}
	}
	return false
}
