package server

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repoicon"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The repo settings page's Profile section (repo_settings_profile.templ):
// the repo's icon and tagline, which the people who manage its access set.
// Both are shown to everyone who can read the repo: the icon in the top
// bar, the settings rail and the repo menu, the tagline on the repo home,
// and both on a public repo's share card and link preview.
//
// Safety, since the icon is a file a person uploads and others' browsers
// load:
//   - The POSTs are ordinary cookie-authed mutations, so the CSRF middleware
//     checks their X-CSRF-Token header like every other settings form, and
//     each needs the manage-access permission (repoAccessManager).
//   - The server never stores or serves the uploaded bytes. repoicon
//     decodes them as a raster image (no SVG) and keeps a PNG it encoded
//     itself, so what GET serves is always pixels.
//   - GET answers only a viewer who can read the repo, as image/png with
//     nosniff and a sandboxing CSP, cacheable by the browser alone; the URL
//     has no file extension, so a CDN that caches by extension leaves it.

const profileSection = "profile"

// maxIconRequestBytes bounds an icon upload's whole request: the image
// plus the multipart envelope.
const maxIconRequestBytes = repoicon.MaxUploadBytes + 64<<10

// iconMaxAge is how long a browser keeps an icon at a versioned URL; the
// version changes with the icon, so a long life is safe.
const iconMaxAge = 30 * 24 * time.Hour

// repoSettingsProfile is the Profile section from rec, with the outcome
// of the last profile form when the query is about it.
func repoSettingsProfile(rec *registry.Repo, q url.Values) *views.RepoSettingsProfile {
	p := &views.RepoSettingsProfile{
		IconURL:    views.RepoIconURL(rec.Namespace, rec.Name, rec.IconVersion),
		Tagline:    rec.Tagline,
		MaxTagline: registry.MaxTaglineLen,
	}
	if q.Get("section") != profileSection {
		return p
	}
	switch q.Get("saved") {
	case "icon":
		p.Notice = "Icon updated."
	case "icon_removed":
		p.Notice = "Icon removed."
	case "tagline":
		p.Notice = "Tagline saved."
	}
	switch code := q.Get("err"); code {
	case "":
	case "tagline_too_long":
		p.TaglineError = "A tagline is at most " + strconv.Itoa(registry.MaxTaglineLen) + " characters."
	case "icon_missing":
		p.IconError = "Choose an image to upload."
	case "icon_too_large":
		p.IconError = "That image is over 1 MB."
	case "icon_dimensions":
		p.IconError = "That image is over 4096 pixels on a side."
	case "icon_unsupported":
		p.IconError = "That file isn't a PNG, JPEG, GIF or WebP image."
	default:
		p.IconError = repoSettingsErrMessage(code)
	}
	return p
}

// repoProfileRailItem is the Profile section's rail entry.
func repoProfileRailItem(p *views.RepoSettingsProfile) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: profileSection, Label: "Profile", Tone: views.ToneGreen}
	switch {
	case p.IconURL != "" && p.Tagline != "":
		it.Status = "Icon and tagline"
	case p.IconURL != "":
		it.Status = "Icon, no tagline"
	case p.Tagline != "":
		it.Status = "Tagline, no icon"
	default:
		it.Status, it.Tone = "Not set", views.ToneGray
	}
	return it
}

// redirectProfile sends the caller back to the Profile section with
// key=value describing the outcome.
func (s *Server) redirectProfile(w http.ResponseWriter, r *http.Request, rec *registry.Repo, key, value string) {
	q := url.Values{"section": {profileSection}, key: {value}}
	s.redirectRepoSettingsTarget(w, r, rec, q.Encode(), profileSection)
}

// handleRepoTagline serves POST /{ns}/{name}/settings/tagline.
func (s *Server) handleRepoTagline(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.repoAccessManager(w, r)
	if !ok {
		return
	}
	tagline, err := registry.NormalizeTagline(r.PostFormValue("tagline"))
	if err != nil {
		s.redirectProfile(w, r, rec, "err", "tagline_too_long")
		return
	}
	if err := s.opts.Repos.SetTagline(r.Context(), rec.Namespace, rec.Name, tagline); err != nil {
		s.serverError(w, r, "set repo tagline failed", err)
		return
	}
	s.auditRepoSettings(r, viewer, "repo.tagline.set", rec, map[string]any{"tagline": tagline})
	s.redirectProfile(w, r, rec, "saved", "tagline")
}

// handleRepoIcon serves POST /{ns}/{name}/settings/icon, a multipart
// upload whose "icon" field is the image.
func (s *Server) handleRepoIcon(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.repoAccessManager(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxIconRequestBytes)
	raw, code := iconUpload(r)
	if code != "" {
		s.redirectProfile(w, r, rec, "err", code)
		return
	}
	icon, err := repoicon.Normalize(raw)
	switch {
	case errors.Is(err, repoicon.ErrTooLarge):
		s.redirectProfile(w, r, rec, "err", "icon_too_large")
		return
	case errors.Is(err, repoicon.ErrDimensions):
		s.redirectProfile(w, r, rec, "err", "icon_dimensions")
		return
	case errors.Is(err, repoicon.ErrUnsupported):
		s.redirectProfile(w, r, rec, "err", "icon_unsupported")
		return
	case err != nil:
		s.serverError(w, r, "encode repo icon failed", err)
		return
	}
	if err := s.opts.Repos.SetIcon(r.Context(), rec.Namespace, rec.Name, icon); err != nil {
		s.serverError(w, r, "set repo icon failed", err)
		return
	}
	s.auditRepoSettings(r, viewer, "repo.icon.set", rec, map[string]any{"version": registry.IconVersionOf(icon)})
	s.redirectProfile(w, r, rec, "saved", "icon")
}

// iconUpload reads the upload's image, or the error code for why it
// can't: no file, or more than repoicon.MaxUploadBytes.
func iconUpload(r *http.Request) ([]byte, string) {
	if err := r.ParseMultipartForm(maxIconRequestBytes); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return nil, "icon_too_large"
		}
		return nil, "bad_form"
	}
	file, _, err := r.FormFile("icon")
	if err != nil {
		return nil, "icon_missing"
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, repoicon.MaxUploadBytes+1))
	if err != nil {
		return nil, "bad_form"
	}
	if len(raw) == 0 {
		return nil, "icon_missing"
	}
	if len(raw) > repoicon.MaxUploadBytes {
		return nil, "icon_too_large"
	}
	return raw, ""
}

// handleRepoIconRemove serves POST /{ns}/{name}/settings/icon/remove.
func (s *Server) handleRepoIconRemove(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.repoAccessManager(w, r)
	if !ok {
		return
	}
	if err := s.opts.Repos.SetIcon(r.Context(), rec.Namespace, rec.Name, nil); err != nil {
		s.serverError(w, r, "remove repo icon failed", err)
		return
	}
	s.auditRepoSettings(r, viewer, "repo.icon.remove", rec, nil)
	s.redirectProfile(w, r, rec, "saved", "icon_removed")
}

// handleRepoIconImage serves GET /{ns}/{name}/icon: the repo's icon to a
// viewer who can read the repo, and the same 404 as a missing repo to
// anyone else (and for a repo with no icon), so the route never confirms
// a private name. ?v= names the version the page linked; when it is the
// current one the browser may keep the image, otherwise it must ask again.
func (s *Server) handleRepoIconImage(w http.ResponseWriter, r *http.Request) {
	ns, name := chi.URLParam(r, "ns"), chi.URLParam(r, "name")
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	if registry.ValidateNamespace(ns) != nil || !registry.ValidName(name) {
		http.NotFound(w, r)
		return
	}
	rec, found := s.opts.Repos.Get(r.Context(), ns, name)
	if !found || rec.IconVersion == "" {
		http.NotFound(w, r)
		return
	}
	viewer, _, _ := s.currentUser(r)
	if !authz.CanRead(viewer, rec) {
		http.NotFound(w, r)
		return
	}
	body, err := s.opts.Repos.Icon(r.Context(), rec.Namespace, rec.Name)
	if errors.Is(err, registry.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.serverError(w, r, "read repo icon failed", err)
		return
	}
	version := registry.IconVersionOf(body)
	// private even for a public repo: only browsers keep it, so a repo
	// made private stops showing its icon to others at once.
	if r.URL.Query().Get("v") == version {
		h.Set("Cache-Control", "private, max-age="+strconv.Itoa(int(iconMaxAge/time.Second))+", immutable")
	} else {
		h.Set("Cache-Control", "private, no-cache")
	}
	// The ETag is the content's own hash, so a copy kept under another
	// version can never revalidate into this one.
	h.Set("ETag", `"`+version+`"`)
	h.Set("Content-Type", "image/png")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
}
