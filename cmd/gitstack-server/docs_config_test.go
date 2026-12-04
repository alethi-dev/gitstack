package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// configPage is the self-hosting reference for the server's environment.
const configPage = "marketing/content/docs/31-self-host-configuration.md"

// configExclusions are the GITSTACK_ variables the server reads that the
// configuration page leaves out on purpose, each with the reason. A
// variable a self-host should set belongs on the page instead.
var configExclusions = map[string]string{
	// Hosted service only (the page's "Variables a self-host leaves unset").
	"GITSTACK_HOSTED":                   "hosted",
	"GITSTACK_SEED_DEMO":                "hosted",
	"GITSTACK_PLAN_ENFORCE":             "hosted",
	"GITSTACK_STRIPE_SECRET_KEY":        "hosted",
	"GITSTACK_STRIPE_WEBHOOK_SECRET":    "hosted",
	"GITSTACK_STRIPE_PRICE_PRO_MONTHLY": "hosted",
	"GITSTACK_STRIPE_PRICE_PRO_ANNUAL":  "hosted",
	"GITSTACK_POSTHOG_API_KEY":          "hosted",
	"GITSTACK_POSTHOG_HOST":             "hosted",
	"GITSTACK_POSTHOG_PROJECT_URL":      "hosted",
	"GITSTACK_AHREFS_ANALYTICS_KEY":     "hosted",

	// Development on a laptop: dev login, the local stand-in for GitHub,
	// the local stand-in for Buildkite, the site's dev mode and the storage
	// crash drill.
	"GITSTACK_DEV_AUTH":                   "dev",
	"GITSTACK_GH_OAUTH_MODE":              "dev",
	"GITSTACK_GH_APP_MODE":                "dev",
	"GITSTACK_BUILDKITE_MODE":             "dev",
	"GITSTACK_GH_APP_LOCAL_REPO_ROOT":     "dev",
	"GITSTACK_SITE_DEV_ROOT":              "dev",
	"GITSTACK_STORAGE_STALL_AFTER_UPLOAD": "dev",
	"GITSTACK_STORAGE_STALL_AFTER_COMMIT": "dev",

	// Tests: synchronous webhooks for the integration suite, and the App's
	// GitHub API and git hosts, which no deployment points anywhere but
	// github.com.
	"GITSTACK_GH_WEBHOOK_SYNC":     "test",
	"GITSTACK_GH_APP_API_BASE_URL": "test",
	"GITSTACK_GH_APP_GIT_BASE_URL": "test",

	// Internal: the server sets these for the git processes and hooks it
	// runs itself.
	"GITSTACK_HOOK_SOCKET":  "internal",
	"GITSTACK_SERVER_BIN":   "internal",
	"GITSTACK_LEASE_TOKEN":  "internal",
	"GITSTACK_GIT_COMMAND":  "internal",
	"GITSTACK_RECEIVE_PACK": "internal",
	// Set only by the deploy's config check (cmd/proddeploy), never in a
	// server's environment: the secrets Railway sealed and did not return.
	"GITSTACK_CHECK_SEALED": "internal",

	// Retired: read only to log that they are ignored.
	"GITSTACK_ADMIN_HANDLES": "retired",
}

// The configuration page must document every GITSTACK_ variable the server
// binary reads, apart from configExclusions, and must not document or name
// one it no longer reads. The variables are collected from the source of
// every package gitstack-server is built from: envconfig struct tags, the
// os.Getenv / os.LookupEnv calls and the getenv functions passed down in
// their place, and the settings that an env variable overrides (Env:).
func TestConfigPageCoversServerEnv(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}
	root := filepath.Join("..", "..")
	read := serverEnvReads(t)
	page, err := os.ReadFile(filepath.Join(root, configPage))
	if err != nil {
		t.Fatal(err)
	}
	compose, err := os.ReadFile(filepath.Join(root, "compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	documented := pageTableVariables(string(page))

	for _, name := range sortedKeys(read) {
		if !strings.HasPrefix(name, "GITSTACK_") || documented[name] {
			continue
		}
		if _, ok := configExclusions[name]; ok {
			continue
		}
		t.Errorf("the server reads %s (%s), which %s does not document: add a row for it to the page's table for its area, "+
			"or, if a self-host leaves it unset, add it to configExclusions with the reason", name, read[name], configPage)
	}
	for _, name := range sortedKeys(documented) {
		if _, ok := read[name]; ok || strings.Contains(string(compose), "${"+name) {
			continue
		}
		t.Errorf("%s documents %s in a table, but neither the server nor compose.yaml reads it: remove its row", configPage, name)
	}
	for _, name := range pageMentions(string(page)) {
		if prefix, ok := strings.CutSuffix(name, "*"); ok {
			if !anyWithPrefix(read, prefix) {
				t.Errorf("%s names %s, but the server reads no variable starting %s: remove the mention", configPage, name, prefix)
			}
			continue
		}
		if _, ok := read[name]; !ok && !documented[name] {
			t.Errorf("%s names %s, which the server does not read: remove the mention or correct the name", configPage, name)
		}
	}
	for _, name := range sortedKeys(configExclusions) {
		if _, ok := read[name]; !ok {
			t.Errorf("configExclusions lists %s, which the server no longer reads: drop it from the list", name)
		} else if documented[name] {
			t.Errorf("configExclusions lists %s, which %s documents: drop it from the list", name, configPage)
		}
	}
}

// serverEnvReads is every environment variable the gitstack-server binary
// reads, mapped to the first place that reads it (file:line, from the
// repo root).
func serverEnvReads(t *testing.T) map[string]string {
	t.Helper()
	out, err := exec.Command("go", "list", "-deps", "-f",
		`{{if not .Standard}}{{.ImportPath}}{{"\t"}}{{.Dir}}{{"\t"}}{{join .GoFiles " "}}{{end}}`, ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	const module = "github.com/alethi-dev/gitstack"
	type pkg struct {
		path  string
		files []*ast.File
	}
	fset := token.NewFileSet()
	var pkgs []pkg
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 || (parts[0] != module && !strings.HasPrefix(parts[0], module+"/")) {
			continue
		}
		p := pkg{path: parts[0]}
		for _, name := range strings.Fields(parts[2]) {
			f, err := parser.ParseFile(fset, filepath.Join(parts[1], name), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			p.files = append(p.files, f)
		}
		pkgs = append(pkgs, p)
	}
	// Package-level string constants, so a read through a named constant
	// (os.Getenv(maintenanceEnv), objstore.URLEnv) resolves.
	consts := map[string]string{} // "<import path>.<name>" -> value
	for _, p := range pkgs {
		for _, f := range p.files {
			for _, d := range f.Decls {
				g, ok := d.(*ast.GenDecl)
				if !ok || g.Tok != token.CONST {
					continue
				}
				for _, s := range g.Specs {
					vs := s.(*ast.ValueSpec)
					for i, n := range vs.Names {
						if i < len(vs.Values) {
							if v, ok := stringLit(vs.Values[i]); ok {
								consts[p.path+"."+n.Name] = v
							}
						}
					}
				}
			}
		}
	}

	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	read := map[string]string{}
	add := func(name string, pos token.Pos) {
		if !envName.MatchString(name) {
			return
		}
		if _, ok := read[name]; !ok {
			at := fset.Position(pos)
			rel, err := filepath.Rel(root, at.Filename)
			if err != nil {
				rel = at.Filename
			}
			read[name] = fmt.Sprintf("%s:%d", rel, at.Line)
		}
	}
	for _, p := range pkgs {
		for _, f := range p.files {
			imports := map[string]string{}
			for _, im := range f.Imports {
				path, _ := strconv.Unquote(im.Path.Value)
				name := filepath.Base(path)
				if im.Name != nil {
					name = im.Name.Name
				}
				imports[name] = path
			}
			resolve := func(e ast.Expr) (string, bool) {
				switch e := e.(type) {
				case *ast.Ident:
					v, ok := consts[p.path+"."+e.Name]
					return v, ok
				case *ast.SelectorExpr:
					if x, ok := e.X.(*ast.Ident); ok {
						v, ok := consts[imports[x.Name]+"."+e.Sel.Name]
						return v, ok
					}
				}
				return stringLit(e)
			}
			ast.Inspect(f, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.Field:
					if n.Tag != nil {
						tag, _ := strconv.Unquote(n.Tag.Value)
						if name := reflect.StructTag(tag).Get("envconfig"); name != "" {
							add(name, n.Pos())
						}
					}
				case *ast.CallExpr:
					// getenv("X"), and firstSet(getenv, "X", "Y"), where a
					// getenv is passed down with the names it reads.
					direct := isEnvFunc(n.Fun)
					passed := false
					for _, a := range n.Args {
						passed = passed || isEnvFunc(a)
					}
					if direct || passed {
						for _, a := range n.Args {
							if v, ok := resolve(a); ok {
								add(v, a.Pos())
							}
						}
					}
				case *ast.KeyValueExpr:
					// settings.Def{Env: "X"}: the variable that decides
					// over a stored setting.
					if k, ok := n.Key.(*ast.Ident); ok && k.Name == "Env" {
						if v, ok := resolve(n.Value); ok {
							add(v, n.Pos())
						}
					}
				}
				return true
			})
		}
	}
	if len(read) == 0 {
		t.Fatal("found no environment reads in gitstack-server's packages")
	}
	return read
}

var envName = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// envFuncs are the names of the functions that read a variable: os's own,
// and the getenv / lookupEnv values the server passes down in their place.
var envFuncs = map[string]bool{"Getenv": true, "LookupEnv": true, "getenv": true, "lookupEnv": true, "env": true}

func isEnvFunc(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.Ident:
		return envFuncs[e.Name]
	case *ast.SelectorExpr:
		return envFuncs[e.Sel.Name]
	}
	return false
}

func stringLit(e ast.Expr) (string, bool) {
	b, ok := e.(*ast.BasicLit)
	if !ok || b.Kind != token.STRING {
		return "", false
	}
	v, err := strconv.Unquote(b.Value)
	return v, err == nil
}

// pageTableVariables is the variables in the first column of the page's
// tables headed Variable.
func pageTableVariables(page string) map[string]bool {
	vars := map[string]bool{}
	inVarTable, inTable := false, false
	for _, line := range strings.Split(page, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			inTable = false
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		first := strings.TrimSpace(cells[0])
		if !inTable {
			inTable, inVarTable = true, first == "Variable"
			continue
		}
		if !inVarTable || strings.HasPrefix(first, "---") {
			continue
		}
		for _, m := range backticked.FindAllStringSubmatch(first, -1) {
			if envName.MatchString(m[1]) {
				vars[m[1]] = true
			}
		}
	}
	return vars
}

var backticked = regexp.MustCompile("`([^`]+)`")

// pageMentions is every GITSTACK_ name the page writes anywhere, a family
// such as GITSTACK_STRIPE_* ending in *.
func pageMentions(page string) []string {
	seen := map[string]bool{}
	for _, m := range mention.FindAllString(page, -1) {
		if !strings.HasSuffix(m, "*") {
			m = strings.TrimRight(m, "_")
		}
		seen[m] = true
	}
	return sortedKeys(seen)
}

var mention = regexp.MustCompile(`GITSTACK_[A-Z0-9_]+\*?`)

func anyWithPrefix(m map[string]string, prefix string) bool {
	for k := range m {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
