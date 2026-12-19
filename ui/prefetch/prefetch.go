// Package prefetch lets the console start a page's request before the
// viewer clicks its link.
//
// Console pages navigate with hx-boost: a link click is an htmx GET whose
// response replaces the body. shell.js sends the same GET a little earlier,
// when the pointer rests on a link or presses it, with fetch and the
// headers htmx will send plus Header. The response to that request may sit
// in the browser's cache for MaxAge seconds instead of being revalidated,
// so htmx's own request for the URL, when the click comes, is answered
// from the cache (or joins the prefetch still in flight) instead of
// waiting on the network.
//
// Only the read-only pages named in Pages are prefetched. Gate refuses a
// prefetch of any other route before it reaches a handler, so a GET that
// does something (signing in, approving a CLI login, starting an OAuth
// flow) never runs on a hover.
package prefetch

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
)

// Header marks a request as a prefetch. shell.js sends it with the value
// "1".
const Header = "X-GS-Prefetch"

// MaxAge is how long, in seconds, the browser may reuse a prefetched page
// without asking again. It only needs to cover the time from hover to
// click; a longer one would show a page that much older. shell.js does not
// prefetch a URL again within it.
const MaxAge = 10

// cacheControl is the policy of a prefetched page. private keeps shared
// caches (the CDN) from storing it, as for every page.
var cacheControl = "private, max-age=" + strconv.Itoa(MaxAge)

// vary names every request header a prefetched page's content can depend
// on that htmx's request for it sends. The browser reuses the cached page
// only for a request whose values match the prefetch's on each one, so a
// history restore (HX-History-Restore-Request), a programmatic htmx GET
// (no HX-Boosted), a full page load (no HX-Request), a code browser
// sidebar with other folders open (X-Cb-Expanded) or a navigation after a
// change made on the page (X-GS-Nav-Epoch, which shell.js moves on every
// htmx request that is not a GET) goes to the server instead.
const vary = "HX-Request, HX-Boosted, HX-Target, HX-History-Restore-Request, X-Cb-Expanded, X-GS-Nav-Epoch"

// defaultCacheControl is the Cache-Control every response starts with
// (internal/server/httpapi, privateCacheDefault). A page that set a policy
// of its own keeps it.
const defaultCacheControl = "private, no-cache"

// Pages are the route patterns a prefetch may reach: pages whose GET only
// reads. Every one must be a route the UI registers (ui/server tests it).
var Pages = []string{
	"/{ns}",
	"/{ns}/{name}",
	"/{ns}/{name}/stacks",
	"/{ns}/{name}/issues",
	"/{ns}/{name}/issues/{ref}",
	"/{ns}/{name}/branches/{branch}",
	"/{ns}/{name}/branches/{branch}/uncovered",
	"/{ns}/{name}/history",
	"/{ns}/{name}/history/commits",
	"/{ns}/{name}/commit/{sha}",
	"/{ns}/{name}/reviews/{reviewId}",
	"/{ns}/{name}/reviews/{reviewId}/{patchset}",
	"/{ns}/{name}/tree/{rev}/*",
	"/{ns}/{name}/blob/{rev}/*",
}

var pageSet = func() map[string]bool {
	m := make(map[string]bool, len(Pages))
	for _, p := range Pages {
		m[p] = true
	}
	return m
}()

// Requested reports whether r is a prefetch. Behind Gate, a prefetch only
// reaches the handlers of Pages; one of those that records a view (an
// analytics event) skips it for a prefetch, which nobody may ever look at.
func Requested(r *http.Request) bool {
	return r.Header.Get(Header) != ""
}

// Gate passes a prefetch on only when it is a GET of one of Pages, as
// routes would route it, and answers any other with an empty 204 the
// browser does not store. A prefetch it passes gets cacheControl and vary
// when its page answers 200 with the default policy.
//
// It must run before routing (a router-level middleware), so a refused
// request never reaches its handler; routes is the router it guards.
func Gate(routes chi.Routes) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !Requested(r) {
				next.ServeHTTP(w, r)
				return
			}
			if !allowed(routes, r) {
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(&writer{ResponseWriter: w}, r)
		})
	}
}

// allowed reports whether r is a GET that routes would hand to one of
// Pages. The path is the one chi routes on: the escaped form when the URL
// has one. A go-get lookup is answered ahead of routing (and counted), so
// it is never a page.
func allowed(routes chi.Routes, r *http.Request) bool {
	if r.Method != http.MethodGet || r.URL.Query().Has("go-get") {
		return false
	}
	path := r.URL.RawPath
	if path == "" {
		path = r.URL.Path
	}
	return pageSet[routes.Find(chi.NewRouteContext(), r.Method, path)]
}

// writer sets the prefetch caching policy as the response's headers go
// out, once the status is known: only a 200 is kept, so an error or a
// redirect is asked for again on the click.
type writer struct {
	http.ResponseWriter
	done bool
}

func (w *writer) set(code int) {
	if w.done {
		return
	}
	w.done = true
	h := w.Header()
	if code != http.StatusOK || h.Get("Cache-Control") != defaultCacheControl {
		return
	}
	h.Set("Cache-Control", cacheControl)
	h.Add("Vary", vary)
}

func (w *writer) WriteHeader(code int) {
	w.set(code)
	w.ResponseWriter.WriteHeader(code)
}

func (w *writer) Write(b []byte) (int, error) {
	w.set(http.StatusOK)
	return w.ResponseWriter.Write(b)
}

// Flush forwards to the underlying writer so a streamed page keeps working
// through the wrap.
func (w *writer) Flush() {
	w.set(http.StatusOK)
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *writer) Unwrap() http.ResponseWriter { return w.ResponseWriter }
