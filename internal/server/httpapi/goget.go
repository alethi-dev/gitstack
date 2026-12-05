package httpapi

import (
	"html/template"
	"net/http"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// goGet answers the go command's lookup of an import path on this host,
// GET /<ns>/<repo>[/<package path>]?go-get=1, with a page whose go-import
// tag names the repo and its clone URL, so
//
//	go install <host>/<ns>/<repo>/cmd/tool@latest
//
// works as it does for github.com. Versions are the repo's vX.Y.Z tags,
// which the go command (or proxy.golang.org) reads over git.
//
// Every well-formed path gets the same answer, whether the repo is
// public, private or missing, as GitHub's does. The go command asks
// without git credentials (it reads only .netrc), so a 404 for a private
// repo would break GOPRIVATE users whose git clone signs in through gs's
// credential helper; and an answer that is the same for every path says
// nothing about which repos exist. git's own auth guards the code.
//
// It runs ahead of the routes, so a package path no page serves
// (/cmd/tool) still answers.
func (s *Server) goGet(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Query().Get("go-get") != "1" {
			next.ServeHTTP(w, r)
			return
		}
		ns, name, pkg, ok := goImportPath(r.URL.Path)
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		home := requestOrigin(r) + "/" + ns + "/" + name
		prefix := r.Host + "/" + ns + "/" + name
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = goGetPage.Execute(w, goGetData{
			Import: prefix + " git " + home + ".git",
			Source: prefix + " " + home + " " + home + "/tree/HEAD{/dir} " + home + "/blob/HEAD{/dir}/{file}#L{line}",
			Home:   home,
		})
		s.captureGoImport(r, ns, name, pkg)
	})
}

// goImportPath splits a go-get request's path into the repo's namespace
// and name and the package path below them. ok is false for a path that
// cannot be a repo here: one segment, a reserved namespace (the server's
// own routes), or a name no repo can have.
func goImportPath(p string) (ns, name, pkg string, ok bool) {
	parts := strings.SplitN(strings.Trim(p, "/"), "/", 3)
	if len(parts) < 2 {
		return "", "", "", false
	}
	ns, name = parts[0], strings.TrimSuffix(parts[1], ".git")
	if len(parts) == 3 {
		pkg = parts[2]
	}
	if registry.ValidateNamespace(ns) != nil || !registry.ValidName(name) {
		return "", "", "", false
	}
	return ns, name, pkg, true
}

// requestOrigin is the scheme and host the request came to.
func requestOrigin(r *http.Request) string {
	if isSecureRequest(r) {
		return "https://" + r.Host
	}
	return "http://" + r.Host
}

type goGetData struct {
	Import, Source, Home string
}

var goGetPage = template.Must(template.New("go-get").Parse(`<!DOCTYPE html>
<html><head>
<meta name="go-import" content="{{.Import}}">
<meta name="go-source" content="{{.Source}}">
</head><body><a href="{{.Home}}">{{.Home}}</a></body></html>
`))

// captureGoImport records a go-get lookup of a repo that exists, as
// go_import_resolved. Its client says who asked: the module mirror
// (proxy.golang.org, which then caches the version, so later installs
// through it never reach this server), the go command itself (GOPROXY=direct
// or GOPRIVATE), or something else. Lookups of paths no repo has are
// crawlers and typos, and are not counted.
func (s *Server) captureGoImport(r *http.Request, ns, name, pkg string) {
	if !s.analytics.Enabled() {
		return
	}
	repo, ok := s.repos.Get(r.Context(), ns, name)
	if !ok {
		return
	}
	distinct := healthDistinctID
	if u := ctxUser(r); u != nil && u.ULID != "" {
		distinct = u.ULID
	}
	props := map[string]any{
		"repo":       ns + "/" + name,
		"visibility": string(repo.Visibility),
		"package":    pkg,
		"client":     goClient(r.UserAgent()),
	}
	if distinct == healthDistinctID {
		props["$process_person_profile"] = false
	}
	s.analytics.Capture(distinct, "go_import_resolved", props)
}

// goClient names the kind of client from its User-Agent. The go command
// sends "GoCommand/1 (+https://go.dev/cmd/go)" (cmd/go/internal/web).
func goClient(ua string) string {
	switch {
	case strings.Contains(ua, "GoModuleMirror"):
		return "mirror"
	case strings.HasPrefix(ua, "GoCommand/"):
		return "go"
	default:
		return "other"
	}
}
