package server

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/ogcard"
	"github.com/alethi-dev/gitstack/ui/views"
)

// Share cards for repo and profile pages (ui/ogcard): the image a link
// preview in Slack, X, Bluesky, iMessage or Discord shows for /ns/name or
// /handle. The pages name them in og:image (repoCardPath, namespaceCardPath)
// and these routes draw them; every page under a public repo names its
// repo's card (withPageCard). Every other console page names the console
// card (consoleCardPath): the wordmark and stack with no line, so a page
// with no card of its own neither names anything nor shows the homepage's
// marketing card.
//
// A card is public and cacheable, so it exists only for what an anonymous
// visitor can already see: a public repo, an existing user or org. A
// private repo answers exactly as a missing one does (ogCardNotFound),
// whoever asks, so the image route never confirms a private name.
//
// Cloudflare caches .png responses, so the URL carries ?v=<card version>:
// a new design or a renamed repo is a new URL. A repo made private stops
// getting a card from the origin at once; a copy already at the CDN or in
// a chat app's preview cache can outlive that by up to ogCardMaxAge (CDN)
// or however long the chat app keeps previews (not ours to control). The
// card shows only the name, which was public until then.

// ogCardMaxAge is how long browsers and the CDN keep a card.
const ogCardMaxAge = time.Hour

// ogCardCacheSize is how many rendered cards the process keeps (about
// 60 KB each).
const ogCardCacheSize = 256

func repoCardPath(rec *registry.Repo) string {
	return "/og/repo/" + url.PathEscape(rec.Namespace) + "/" + url.PathEscape(rec.Name) + ".png?v=" + ogcard.RepoVersion(repoCard(rec))
}

// repoCard is what rec's share card shows: its name, tagline and icon.
func repoCard(rec *registry.Repo) ogcard.Repo {
	return ogcard.Repo{NS: rec.Namespace, Name: rec.Name, Tagline: rec.Tagline, IconVersion: rec.IconVersion}
}

func namespaceCardPath(handle string) string {
	return "/og/ns/" + url.PathEscape(handle) + ".png?v=" + ogcard.NamespaceVersion(handle)
}

// withPageCard stamps the share card of the page r asks for: on a page
// under a public repo (/{ns}/{name} and every route below it), the repo's
// card, and its tagline as the page's description until the handler sets
// one of its own; anywhere else, the console card. A handler with a card
// of its own (a user's or org's page) replaces it. A private repo's pages
// get the console card like a missing repo's, so the card names nothing a
// visitor could not already see.
func (s *Server) withPageCard(ctx context.Context, r *http.Request) context.Context {
	if rec, ok := s.publicRepoOfRoute(ctx, r); ok {
		if rec.Tagline != "" {
			ctx = views.WithPageDescription(ctx, rec.Tagline)
		}
		return views.WithPageImage(ctx, repoCardPath(rec))
	}
	return views.WithPageImage(ctx, consoleCardPath())
}

// publicRepoOfRoute is the repo r's route is under, when that repo is
// public.
func (s *Server) publicRepoOfRoute(ctx context.Context, r *http.Request) (*registry.Repo, bool) {
	if p := routePattern(r); p != "/{ns}/{name}" && !strings.HasPrefix(p, "/{ns}/{name}/") {
		return nil, false
	}
	ns, name := chi.URLParam(r, "ns"), chi.URLParam(r, "name")
	if registry.ValidateNamespace(ns) != nil || !registry.ValidName(name) {
		return nil, false
	}
	rec, found := s.opts.Repos.Get(ctx, ns, name)
	if !found || !authz.CanRead(nil, rec) {
		return nil, false
	}
	return rec, true
}

// errStaleIcon: the stored icon is newer than the record being drawn.
var errStaleIcon = errors.New("repo icon changed while drawing its card")

func consoleCardPath() string {
	return "/og/console.png?v=" + ogcard.ConsoleVersion()
}

// handleConsoleCard serves GET /og/console.png.
func (s *Server) handleConsoleCard(w http.ResponseWriter, r *http.Request) {
	s.serveCard(w, r, ogcard.ConsoleVersion(), s.ogCards.Console)
}

// handleRepoCard serves GET /og/repo/{ns}/{name}.png.
func (s *Server) handleRepoCard(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name, ok := strings.CutSuffix(chi.URLParam(r, "file"), ".png")
	// Names that cannot exist end here, before any lookup.
	if !ok || registry.ValidateNamespace(ns) != nil || !registry.ValidName(name) {
		ogCardNotFound(w)
		return
	}
	rec, found := s.opts.Repos.Get(r.Context(), ns, name)
	if !found || !authz.CanRead(nil, rec) {
		ogCardNotFound(w)
		return
	}
	card := repoCard(rec)
	s.serveCard(w, r, ogcard.RepoVersion(card), func() (ogcard.Card, error) {
		return s.ogCards.Repo(card, func() ([]byte, error) {
			body, err := s.opts.Repos.Icon(r.Context(), rec.Namespace, rec.Name)
			// An icon changed since rec was read is not the one the
			// card's version names; the card goes without it.
			if err == nil && registry.IconVersionOf(body) != card.IconVersion {
				return nil, errStaleIcon
			}
			return body, err
		})
	})
}

// handleNamespaceCard serves GET /og/ns/{file}, file being "<handle>.png".
func (s *Server) handleNamespaceCard(w http.ResponseWriter, r *http.Request) {
	handle, ok := strings.CutSuffix(chi.URLParam(r, "file"), ".png")
	if !ok || registry.ValidateNamespace(handle) != nil {
		ogCardNotFound(w)
		return
	}
	owner, found := s.cardNamespace(r.Context(), handle)
	if !found {
		ogCardNotFound(w)
		return
	}
	s.serveCard(w, r, ogcard.NamespaceVersion(owner.Handle), func() (ogcard.Card, error) {
		return s.ogCards.Namespace(owner.Handle)
	})
}

// cardNamespace resolves handle to the user or org whose page gets a
// card: any that exists, except a disabled account.
func (s *Server) cardNamespace(ctx context.Context, handle string) (namespace.Owner, bool) {
	owner, ok := namespace.Resolve(ctx, s.opts.Users, s.opts.OrgNamespaces, handle)
	if !ok {
		return namespace.Owner{}, false
	}
	if owner.Kind == namespace.KindUser {
		if u, found := s.opts.Users.ByULID(ctx, owner.UserULID); !found || u.Disabled {
			return namespace.Owner{}, false
		}
	}
	return owner, true
}

// serveCard answers with the card for version: a 304 when the client
// already holds it (the ETag is the version, so no render is needed to
// tell), else the PNG, rendered or from the cache.
func (s *Server) serveCard(w http.ResponseWriter, r *http.Request, version string, card func() (ogcard.Card, error)) {
	etag := `"` + version + `"`
	h := w.Header()
	h.Set("Cache-Control", "public, max-age="+strconv.Itoa(int(ogCardMaxAge/time.Second)))
	h.Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	c, err := card()
	if err != nil {
		h.Set("Cache-Control", "no-store")
		h.Del("ETag")
		s.serverError(w, r, "render share card failed", err)
		return
	}
	h.Set("Content-Type", "image/png")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(c.PNG))
}

// ogCardNotFound is the one answer for every card that does not exist: a
// missing or private repo, an unknown or disabled account, a malformed
// path. no-store keeps the CDN from holding a 404 past the moment the repo
// or account starts to exist.
func ogCardNotFound(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, "404 page not found", http.StatusNotFound)
}
