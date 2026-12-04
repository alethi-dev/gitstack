package httpapi

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// redirectCloneURLToRepo sends a GET for a clone URL, /{ns}/{name}.git, to
// the repo's page, /{ns}/{name}, as a browser expects. It looks nothing up:
// the repo page applies its own read gate, so a private or missing repo
// answers there exactly as it does for its own URL. A namespace or name that
// is not valid is a 404, which also keeps the redirect from ever starting
// "//" (another host to a browser).
func redirectCloneURLToRepo(w http.ResponseWriter, r *http.Request) {
	ns := chi.URLParam(r, "ns")
	name := strings.TrimSuffix(chi.URLParam(r, "name"), ".git")
	if registry.ValidateNamespace(ns) != nil || !registry.ValidName(name) {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, "/"+ns+"/"+name, http.StatusMovedPermanently)
}
