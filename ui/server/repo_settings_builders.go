package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// buildersSection is the Builders section's anchor and rail key.
const buildersSection = "builders"

// BuildersService is a repo's builders, as the settings page manages them
// (the builders API's operations, httpapi's CreateBuilder and friends).
type BuildersService interface {
	// Kinds is every kind of builder the server runs, in the order the
	// form offers them, each saying why rec cannot add it, if so.
	Kinds(rec *registry.Repo) []BuilderKind
	List(ctx context.Context, rec *registry.Repo) ([]Builder, error)
	// PolicyCallsCheck reports whether the base branch's policy.star asks
	// for a check.
	PolicyCallsCheck(ctx context.Context, rec *registry.Repo) bool
	// Create checks spec with the service and adds the builder; a refusal
	// is a *BuilderError.
	Create(ctx context.Context, actor *users.User, rec *registry.Repo, spec BuilderSpec) (BuilderCreated, error)
	// Update changes the builder's settings and timeout; a refusal is a
	// *BuilderError.
	Update(ctx context.Context, actor *users.User, rec *registry.Repo, name string, change BuilderChange) error
	Delete(ctx context.Context, actor *users.User, rec *registry.Repo, name string) error
	// Test sends a webhook builder a signed test delivery and answers the
	// status its URL answered, or why it could not reach it.
	Test(ctx context.Context, rec *registry.Repo, name string) (int, error)
	// NewToken and NewSecret replace the builder's token or signing
	// secret, answering the new one.
	NewToken(ctx context.Context, actor *users.User, rec *registry.Repo, name string) (string, error)
	NewSecret(ctx context.Context, actor *users.User, rec *registry.Repo, name string) (string, error)
}

// BuilderKind is one kind of builder the add form offers.
type BuilderKind struct {
	Kind, Label string
	// Unavailable says why the repo cannot add one, "" when it can.
	Unavailable    string
	TimeoutMinutes int
	Fields         []BuilderField
}

// BuilderField is one setup field; a Secret one is sealed and never shown
// again.
type BuilderField struct {
	Key, Label, Help, Placeholder string
	Secret                        bool
}

// Builder is one of a repo's builders.
type Builder struct {
	Name, Kind, Label, Remote string
	Settings                  map[string]string
	TimeoutMinutes            int
	// Broken: the service refused its credentials; StatusDetail says how.
	Broken       bool
	StatusDetail string
	// Delivery is ok, no_deliveries or last_delivery_failed (with
	// DeliveryError); DeliveryAt is RFC 3339.
	Delivery, DeliveryError, DeliveryAt string
	WebhookURL                          string
	TokenUsedAt                         string
	UsedBy                              []string
}

// BuilderSpec is a builder to add.
type BuilderSpec struct {
	Name, Kind string
	Settings   map[string]string
	Timeout    time.Duration
}

// BuilderChange is an edit: the builder's settings again (a secret left
// empty keeps its secret) and its timeout.
type BuilderChange struct {
	Settings map[string]string
	Timeout  time.Duration
}

// BuilderCreated is what an add made, shown once.
type BuilderCreated struct {
	WebhookSecret, Token string
}

// BuilderError is a refused change, with the field at fault.
type BuilderError struct {
	Message, Field string
}

func (e *BuilderError) Error() string { return e.Message }

// repoSettingsBuilders is the Builders section, nil when the server runs
// no builders.
func (s *Server) repoSettingsBuilders(ctx context.Context, rec *registry.Repo) *views.RepoSettingsBuilders {
	if s.opts.Builders == nil {
		return nil
	}
	kinds := s.opts.Builders.Kinds(rec)
	if len(kinds) == 0 {
		return nil
	}
	public := strings.TrimRight(s.opts.PublicURL, "/")
	b := &views.RepoSettingsBuilders{
		Action:     repoSettingsPath(rec.Namespace, rec.Name) + "/builders",
		ChecksAPI:  public + "/api/v1/repos/" + rec.Namespace + "/" + rec.Name + "/commits/{sha}/checks",
		BaseBranch: rec.BaseBranch(),
	}
	fields := map[string][]views.RepoSettingsField{}
	for _, k := range kinds {
		vk := views.RepoSettingsBuilderKind{Kind: k.Kind, Label: k.Label, Unavailable: k.Unavailable, TimeoutMinutes: k.TimeoutMinutes}
		for _, f := range k.Fields {
			vk.Fields = append(vk.Fields, views.RepoSettingsField{Key: f.Key, Label: f.Label, Help: f.Help, Placeholder: f.Placeholder, Secret: f.Secret})
		}
		fields[k.Kind] = vk.Fields
		b.Kinds = append(b.Kinds, vk)
	}
	list, err := s.opts.Builders.List(ctx, rec)
	if err != nil {
		log.WarnContext(ctx, "repo settings builders", "repo", rec.QualifiedName(), "err", err)
	}
	now := time.Now()
	for _, in := range list {
		v := views.RepoSettingsBuilder{Name: in.Name, Kind: in.Kind, Label: in.Label, Remote: in.Remote, Settings: in.Settings,
			TimeoutMinutes: in.TimeoutMinutes, Status: in.Delivery, WebhookURL: in.WebhookURL, UsedBy: in.UsedBy, Fields: fields[in.Kind]}
		switch {
		case in.Broken:
			v.Status, v.Detail = "broken", in.StatusDetail
		case in.Delivery == "last_delivery_failed":
			v.Detail = in.DeliveryError
			if t, ok := parseSettingsTime(in.DeliveryAt); ok {
				v.When = settingsAgo(t, now).Text
			}
		}
		if t, ok := parseSettingsTime(in.TokenUsedAt); ok {
			v.TokenUsed = settingsAgo(t, now).Text
		}
		b.Builders = append(b.Builders, v)
	}
	if len(b.Builders) == 0 {
		b.PolicyCallsCheck = s.opts.Builders.PolicyCallsCheck(ctx, rec)
	}
	return b
}

// buildersRailItem is the Builders section's rail entry.
func buildersRailItem(b *views.RepoSettingsBuilders) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: buildersSection, Label: "Builders", Status: "None", Tone: views.ToneGray}
	if len(b.Builders) == 0 {
		if b.PolicyCallsCheck {
			it.Tone = views.ToneAmber
		}
		return it
	}
	for _, in := range b.Builders {
		switch in.Status {
		case "broken":
			return views.SettingsRailItem{Key: buildersSection, Label: "Builders", Status: in.Name + " broken", Tone: views.ToneRed}
		case "last_delivery_failed":
			return views.SettingsRailItem{Key: buildersSection, Label: "Builders", Status: in.Name + " last delivery failed", Tone: views.ToneRed}
		}
	}
	it.Status, it.Tone = strconv.Itoa(len(b.Builders))+" builders", views.ToneGreen
	if len(b.Builders) == 1 {
		it.Status = "1 builder"
	}
	return it
}

// buildersAccess is repoAccessManager for the Builders section's posts,
// with the form parsed.
func (s *Server) buildersAccess(w http.ResponseWriter, r *http.Request) (*registry.Repo, *users.User, bool) {
	rec, viewer, ok := s.repoAccessManager(w, r)
	if !ok {
		return nil, nil, false
	}
	if s.opts.Builders == nil {
		s.renderNotFound(w, r)
		return nil, nil, false
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return nil, nil, false
	}
	return rec, viewer, true
}

// buildersNow is the section as it stands after a change, the record read
// again (a change moves the repo's integration count).
func (s *Server) buildersNow(ctx context.Context, rec *registry.Repo) (*registry.Repo, *views.RepoSettingsBuilders) {
	if fresh, ok := s.opts.Repos.Get(ctx, rec.Namespace, rec.Name); ok && fresh != nil {
		rec = fresh
	}
	b := s.repoSettingsBuilders(ctx, rec)
	if b == nil {
		b = &views.RepoSettingsBuilders{Action: repoSettingsPath(rec.Namespace, rec.Name) + "/builders"}
	}
	return rec, b
}

// renderBuildersSection answers a Builders post: the section itself for
// htmx, which swaps it in place (the only place a new secret or token is
// shown) with the rail's Builders entry out of band, else the whole
// settings page at the section.
func (s *Server) renderBuildersSection(w http.ResponseWriter, r *http.Request, rec *registry.Repo, b *views.RepoSettingsBuilders) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if r.Header.Get("HX-Request") == "true" {
		_ = views.RepoBuildersSection(b).Render(r.Context(), w)
		_ = views.SettingsRailEntry(buildersRailItem(b), false, true).Render(r.Context(), w)
		return
	}
	viewer, csrf, _ := s.currentUser(r)
	data := s.repoSettingsData(r.Context(), rec, viewer, repoPerms(viewer, rec), url.Values{})
	data.Builders = b
	_ = views.RepoSettings(data, csrf).Render(r.Context(), w)
}

// builderTimeout reads a timeout field in minutes; ok is false for one
// that is not a whole number.
func builderTimeout(v string) (time.Duration, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return 0, false
	}
	if n <= 0 {
		// Zero or less is refused by the service, never the default.
		return -time.Minute, true
	}
	return time.Duration(n) * time.Minute, true
}

// builderRefusal is err as the form shows it, and its field.
func builderRefusal(ctx context.Context, rec *registry.Repo, what string, err error) (string, string) {
	var be *BuilderError
	if errors.As(err, &be) {
		return be.Message, be.Field
	}
	log.WarnContext(ctx, "repo settings builder "+what, "repo", rec.QualifiedName(), "err", err)
	return "Could not " + what + " the builder. Try again.", ""
}

// handleRepoBuilderAdd serves POST /{ns}/{name}/settings/builders.
func (s *Server) handleRepoBuilderAdd(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.buildersAccess(w, r)
	if !ok {
		return
	}
	kind := r.PostFormValue("kind")
	spec := BuilderSpec{Name: strings.TrimSpace(r.PostFormValue("name")), Kind: kind, Settings: map[string]string{}}
	values := map[string]string{"name": spec.Name}
	for _, k := range s.opts.Builders.Kinds(rec) {
		if k.Kind != kind {
			continue
		}
		for _, f := range k.Fields {
			spec.Settings[f.Key] = r.PostFormValue(kind + "." + f.Key)
			if !f.Secret {
				values[kind+"."+f.Key] = spec.Settings[f.Key]
			}
		}
	}
	tv := r.PostFormValue(kind + ".timeout")
	values[kind+".timeout"] = tv
	timeout, okTimeout := builderTimeout(tv)
	spec.Timeout = timeout
	var created BuilderCreated
	var err error
	if okTimeout {
		created, err = s.opts.Builders.Create(r.Context(), viewer, rec, spec)
	} else {
		err = &BuilderError{Message: "Enter the timeout in whole minutes, at most 1440.", Field: "timeout_minutes"}
	}
	rec, b := s.buildersNow(r.Context(), rec)
	if err != nil {
		b.Adding, b.AddKind, b.AddValues = true, kind, values
		b.AddError, b.AddErrorField = builderRefusal(r.Context(), rec, "add", err)
		s.renderBuildersSection(w, r, rec, b)
		return
	}
	c := &views.RepoSettingsBuilderCreated{Name: spec.Name, Kind: kind, WebhookSecret: created.WebhookSecret, Token: created.Token}
	for _, row := range b.Builders {
		if row.Name == spec.Name {
			c.Remote, c.WebhookURL = row.Remote, row.WebhookURL
		}
	}
	b.Created = c
	s.renderBuildersSection(w, r, rec, b)
}

// handleRepoBuilderUpdate serves POST /{ns}/{name}/settings/builders/{builder}/update.
func (s *Server) handleRepoBuilderUpdate(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.buildersAccess(w, r)
	if !ok {
		return
	}
	name := chi.URLParam(r, "builder")
	change := BuilderChange{Settings: map[string]string{}}
	for k, v := range r.PostForm {
		if key, ok := strings.CutPrefix(k, "s."); ok && len(v) > 0 {
			change.Settings[key] = v[0]
		}
	}
	timeout, okTimeout := builderTimeout(r.PostFormValue("timeout"))
	change.Timeout = timeout
	var err error
	if okTimeout {
		err = s.opts.Builders.Update(r.Context(), viewer, rec, name, change)
	} else {
		err = &BuilderError{Message: "Enter the timeout in whole minutes, at most 1440.", Field: "timeout_minutes"}
	}
	rec, b := s.buildersNow(r.Context(), rec)
	b.Open = name
	if err != nil {
		b.EditError, _ = builderRefusal(r.Context(), rec, "save", err)
	} else {
		b.Notice = "Saved " + name + "."
	}
	s.renderBuildersSection(w, r, rec, b)
}

// handleRepoBuilderDelete serves POST /{ns}/{name}/settings/builders/{builder}/delete.
func (s *Server) handleRepoBuilderDelete(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.buildersAccess(w, r)
	if !ok {
		return
	}
	name := chi.URLParam(r, "builder")
	err := s.opts.Builders.Delete(r.Context(), viewer, rec, name)
	rec, b := s.buildersNow(r.Context(), rec)
	if err != nil {
		b.Open = name
		b.EditError, _ = builderRefusal(r.Context(), rec, "remove", err)
	} else {
		b.Notice = "Removed " + name + "."
	}
	s.renderBuildersSection(w, r, rec, b)
}

// handleRepoBuilderTest serves POST /{ns}/{name}/settings/builders/{builder}/test.
func (s *Server) handleRepoBuilderTest(w http.ResponseWriter, r *http.Request) {
	rec, _, ok := s.buildersAccess(w, r)
	if !ok {
		return
	}
	name := chi.URLParam(r, "builder")
	status, err := s.opts.Builders.Test(r.Context(), rec, name)
	rec, b := s.buildersNow(r.Context(), rec)
	b.Open = name
	var be *BuilderError
	switch {
	case errors.As(err, &be):
		b.Tested = &views.RepoSettingsBuilderTest{Text: be.Message}
	case err != nil:
		b.Tested = &views.RepoSettingsBuilderTest{Text: "Could not reach it: " + err.Error()}
	default:
		b.Tested = &views.RepoSettingsBuilderTest{OK: status/100 == 2, Text: "It answered " + strconv.Itoa(status) + "."}
	}
	s.renderBuildersSection(w, r, rec, b)
}

// handleRepoBuilderToken serves POST /{ns}/{name}/settings/builders/{builder}/token.
func (s *Server) handleRepoBuilderToken(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.buildersAccess(w, r)
	if !ok {
		return
	}
	name := chi.URLParam(r, "builder")
	token, err := s.opts.Builders.NewToken(r.Context(), viewer, rec, name)
	rec, b := s.buildersNow(r.Context(), rec)
	b.Open = name
	if err != nil {
		b.EditError, _ = builderRefusal(r.Context(), rec, "make a token for", err)
	} else {
		b.Revealed = &views.RepoSettingsBuilderReveal{Token: token}
	}
	s.renderBuildersSection(w, r, rec, b)
}

// handleRepoBuilderSecret serves POST /{ns}/{name}/settings/builders/{builder}/secret.
func (s *Server) handleRepoBuilderSecret(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.buildersAccess(w, r)
	if !ok {
		return
	}
	name := chi.URLParam(r, "builder")
	secret, err := s.opts.Builders.NewSecret(r.Context(), viewer, rec, name)
	rec, b := s.buildersNow(r.Context(), rec)
	b.Open = name
	if err != nil {
		b.EditError, _ = builderRefusal(r.Context(), rec, "make a secret for", err)
	} else {
		b.Revealed = &views.RepoSettingsBuilderReveal{WebhookSecret: secret}
	}
	s.renderBuildersSection(w, r, rec, b)
}
