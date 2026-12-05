package httpapi

import (
	"html/template"
	"net/http"
	"strings"
	"sync"
	"time"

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
// go_import_resolved. Its client says who asked: the go command, or
// something else. The module mirror (proxy.golang.org) runs the go command,
// so its lookups count as "go" too; its git fetches are counted apart, as
// go_mirror_fetch (withGoMirrorFetch). Lookups of paths no repo has are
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
	if strings.HasPrefix(ua, "GoCommand/") {
		return "go"
	}
	return "other"
}

// goMirrorUA starts the User-Agent of the git the module mirror runs:
// "GoModuleMirror/1.0 (+https://proxy.golang.org)".
const goMirrorUA = "GoModuleMirror/"

// goMirrorWindow is how long one mirror visit to a repo lasts: it runs git
// ls-remote and then git fetch, each asking for the refs, within a second
// or two.
const goMirrorWindow = time.Minute

// withGoMirrorFetch records the module mirror fetching a repo's refs, as
// go_mirror_fetch, once per repo per visit. The mirror fetches when a
// version it has not seen is asked for, and when it refreshes a module's
// @latest, so the count follows demand through proxy.golang.org, whose
// cached downloads never reach this server. It runs after the read check,
// so the repo is one the mirror may read.
func (s *Server) withGoMirrorFetch(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.UserAgent(), goMirrorUA) && r.URL.Query().Get("service") == "git-upload-pack" && s.analytics.Enabled() {
			repo := ctxRepo(r)
			if s.goMirrorVisits.first(repo.ID, time.Now()) {
				s.analytics.Capture(healthDistinctID, "go_mirror_fetch", map[string]any{
					"repo":                    repo.Namespace + "/" + repo.Name,
					"visibility":              string(repo.Visibility),
					"$process_person_profile": false,
				})
			}
		}
		next.ServeHTTP(w, r)
	})
}

// visitWindow remembers when each repo was last seen, to count one visit
// per window. The zero value is ready to use.
type visitWindow struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

// first reports whether a request for key at now starts a new visit: none
// was seen in the window before it.
func (v *visitWindow) first(key string, now time.Time) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.seen == nil {
		v.seen = map[string]time.Time{}
	}
	if last, ok := v.seen[key]; ok && now.Sub(last) < goMirrorWindow {
		return false
	}
	if len(v.seen) >= 1000 {
		for k, t := range v.seen {
			if now.Sub(t) >= goMirrorWindow {
				delete(v.seen, k)
			}
		}
	}
	v.seen[key] = now
	return true
}
