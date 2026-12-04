package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/webhook"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// issuesSection is the Issues section's anchor and rail key.
const issuesSection = "issues"

// IssueSettings is a repo's trackers as the settings page configures them
// (issues.Service).
type IssueSettings interface {
	Sources(ctx context.Context, rec registry.Repo) ([]issues.Source, error)
	Configure(ctx context.Context, rec registry.Repo, integrationID string, c issues.Config) error
	Builtins() map[string]string
	TurnOff(ctx context.Context, rec registry.Repo, integrationID string) error
	TurnOn(ctx context.Context, rec registry.Repo, kind, by string) error
	// Setups, Connect, Remove and Check are the outside trackers an owner
	// connects here (the HTTP kind).
	Setups() []issues.Setup
	Connect(ctx context.Context, rec registry.Repo, kind string, values map[string]string, by string) (issues.Connected, error)
	Remove(ctx context.Context, rec registry.Repo, integrationID string) error
	Check(ctx context.Context, rec registry.Repo, integrationID string) error
}

// repoSettingsIssues is the Issues section as rec stands; nil without
// IssueSettings.
func (s *Server) repoSettingsIssues(ctx context.Context, rec *registry.Repo) *views.RepoSettingsIssues {
	if s.opts.IssueSettings == nil || rec == nil {
		return nil
	}
	c := &views.RepoSettingsIssues{
		Action: "/" + rec.Namespace + "/" + rec.Name + "/settings/issues",
		Public: rec.Visibility == registry.VisibilityPublic,
	}
	srcs, err := s.opts.IssueSettings.Sources(ctx, *rec)
	if err != nil {
		log.WarnContext(ctx, "repo settings issues", "repo", rec.QualifiedName(), "err", err)
		c.Error = "Could not read the repo's issue trackers."
		return c
	}
	creators := issues.CreatorsOf(srcs)
	on := map[string]bool{}
	for _, src := range srcs {
		if src.Tracker == nil {
			continue
		}
		on[src.In.Kind] = true
		_, builtin := src.Tracker.(connect.BuiltinTracker)
		_, creator := src.Tracker.(connect.Creator)
		t := views.RepoSettingsIssueTracker{
			ID: src.In.ID, Kind: src.In.Kind, Label: src.Label(),
			Prefixes: strings.Join(issues.Prefixes(src.In), " "), Example: src.Ref("12"),
			Public:     issues.Visible(src, registry.Repo{Visibility: registry.VisibilityPublic, GitHubLink: rec.GitHubLink}, false),
			Default:    len(creators) > 0 && creators[0].In.ID == src.In.ID,
			CanDefault: creator, Builtin: builtin,
			Broken: src.Status == integrations.StatusBroken,
		}
		if issues.Connectable(src) {
			t.Connected, t.KindLabel = true, src.Tracker.Label()
			t.Secret = src.In.Secrets[connect.WebhookSecret]
			for _, f := range src.Tracker.Setup() {
				if v := src.In.Settings[f.Key]; v != "" && !f.Secret && f.Key != "name" {
					t.Values = append(t.Values, views.RepoSettingsIssueValue{Key: f.Key, Label: f.Label, Value: v})
				}
			}
		}
		t.Labels = trackerLabels(ctx, src)
		c.Trackers = append(c.Trackers, t)
	}
	kinds := s.opts.IssueSettings.Builtins()
	var off []string
	for kind := range kinds {
		if !on[kind] {
			off = append(off, kind)
		}
	}
	slices.Sort(off)
	for _, kind := range off {
		c.Off = append(c.Off, views.RepoSettingsIssueOff{Kind: kind, Label: kinds[kind]})
	}
	for _, st := range s.opts.IssueSettings.Setups() {
		vs := views.RepoSettingsIssueSetup{Kind: st.Kind, Label: st.Label,
			Fields: []views.RepoSettingsCIField{{Key: issues.FieldPrefix, Label: "Prefix", Placeholder: "ENG-", Help: "References start with it, as in ENG-12."}}}
		for _, f := range st.Fields {
			vs.Fields = append(vs.Fields, views.RepoSettingsCIField{Key: f.Key, Label: f.Label, Help: f.Help, Placeholder: f.Placeholder, Secret: f.Secret})
		}
		// The name first, then the prefix, then the tracker's own.
		if len(vs.Fields) > 1 && vs.Fields[1].Key == "name" {
			vs.Fields[0], vs.Fields[1] = vs.Fields[1], vs.Fields[0]
		}
		c.Setups = append(c.Setups, vs)
	}
	return c
}

// trackerLabels is src's labels for the settings page, when their colors
// are set here.
func trackerLabels(ctx context.Context, src issues.Source) []views.RepoSettingsIssueLabel {
	ed, ok := src.Tracker.(connect.Editor)
	if _, paints := src.Tracker.(connect.LabelPainter); !ok || !paints {
		return nil
	}
	all, err := ed.Labels(ctx, src.In)
	if err != nil {
		log.WarnContext(ctx, "repo settings issue labels", "repo", src.In.Repo.QualifiedName(), "err", err)
		return nil
	}
	out := make([]views.RepoSettingsIssueLabel, 0, len(all))
	for _, l := range all {
		color := "#" + l.Color
		if _, _, ok := labelHueChroma(l.Color); !ok {
			color = "#cfd3d7"
		}
		out = append(out, views.RepoSettingsIssueLabel{Chip: views.IssueLabel{Name: l.Name, Tint: labelTint(l.Color)}, Color: color})
	}
	return out
}

// issuesRailItem is the Issues section's rail entry.
func issuesRailItem(c *views.RepoSettingsIssues) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: issuesSection, Label: "Issues", Status: "No trackers", Tone: views.ToneGray}
	var names []string
	for _, t := range c.Trackers {
		if t.Broken {
			return views.SettingsRailItem{Key: issuesSection, Label: "Issues", Status: t.Label + " broken", Tone: views.ToneRed}
		}
		names = append(names, t.Label)
	}
	if len(names) > 0 {
		it.Status, it.Tone = strings.Join(names, ", "), views.ToneGreen
	}
	return it
}

// issuesSettingsAccess is repoAccessManager for the Issues section's posts.
func (s *Server) issuesSettingsAccess(w http.ResponseWriter, r *http.Request) (*registry.Repo, string, bool) {
	rec, viewer, ok := s.repoAccessManager(w, r)
	if !ok {
		return nil, "", false
	}
	if s.opts.IssueSettings == nil {
		s.renderNotFound(w, r)
		return nil, "", false
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return nil, "", false
	}
	return rec, viewer.ULID, true
}

// renderIssuesSection answers an Issues post: the section for htmx, else
// the whole settings page.
func (s *Server) renderIssuesSection(w http.ResponseWriter, r *http.Request, rec *registry.Repo, c *views.RepoSettingsIssues) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if r.Header.Get("HX-Request") == "true" {
		_ = views.RepoIssuesSection(c).Render(r.Context(), w)
		return
	}
	viewer, csrf, _ := s.currentUser(r)
	data := s.repoSettingsData(r.Context(), rec, viewer, repoPerms(viewer, rec), url.Values{})
	data.Issues = c
	_ = views.RepoSettings(data, csrf).Render(r.Context(), w)
}

// issuesFailure is what the section says of err.
func issuesFailure(ctx context.Context, rec *registry.Repo, err error) string {
	var ce *issues.ConfigError
	if errors.As(err, &ce) {
		return ce.Message
	}
	log.WarnContext(ctx, "repo settings issues", "repo", rec.QualifiedName(), "err", err)
	return "Could not save. Try again."
}

// handleRepoIssuesConfigure serves POST /{ns}/{name}/settings/issues/{id}:
// a tracker's prefixes, visibility and whether it is the default.
func (s *Server) handleRepoIssuesConfigure(w http.ResponseWriter, r *http.Request) {
	rec, _, ok := s.issuesSettingsAccess(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	cfg := issues.Config{Prefixes: strings.Fields(r.FormValue("prefixes")), Public: r.FormValue("public"), Default: r.FormValue("default") == "true"}
	err := s.opts.IssueSettings.Configure(r.Context(), *rec, id, cfg)
	c := s.repoSettingsIssues(r.Context(), rec)
	if err != nil {
		c.Error, c.ErrorID = issuesFailure(r.Context(), rec, err), id
	} else {
		c.Notice = "Saved."
	}
	s.renderIssuesSection(w, r, rec, c)
}

// handleRepoIssuesLabelColor serves POST
// /{ns}/{name}/settings/issues/{id}/labels: a label's new color, from its
// color box ("#rrggbb").
func (s *Server) handleRepoIssuesLabelColor(w http.ResponseWriter, r *http.Request) {
	rec, _, ok := s.issuesSettingsAccess(w, r)
	if !ok {
		return
	}
	id, name := chi.URLParam(r, "id"), r.FormValue("name")
	color := strings.TrimPrefix(strings.TrimSpace(r.FormValue("color")), "#")
	err := s.setIssueLabelColor(r.Context(), rec, id, name, color)
	c := s.repoSettingsIssues(r.Context(), rec)
	switch {
	case errors.Is(err, errBadLabelColor):
		c.Error, c.ErrorID = "A color is six hex digits, as in #d73a4a.", id
	case errors.Is(err, connect.ErrNoLabel):
		c.Error, c.ErrorID = "There is no label "+name+".", id
	case err != nil:
		c.Error, c.ErrorID = issuesFailure(r.Context(), rec, err), id
	default:
		c.Notice = "Saved the color of " + name + "."
	}
	s.renderIssuesSection(w, r, rec, c)
}

var errBadLabelColor = errors.New("bad label color")

// setIssueLabelColor gives the label name of rec's tracker id the color.
func (s *Server) setIssueLabelColor(ctx context.Context, rec *registry.Repo, id, name, color string) error {
	if _, _, ok := labelHueChroma(color); !ok {
		return errBadLabelColor
	}
	srcs, err := s.opts.IssueSettings.Sources(ctx, *rec)
	if err != nil {
		return err
	}
	for _, src := range srcs {
		if src.In.ID != id {
			continue
		}
		p, ok := src.Tracker.(connect.LabelPainter)
		if !ok {
			return connect.ErrNoLabel
		}
		return p.SetLabelColor(ctx, src.In, name, color)
	}
	return connect.ErrNoLabel
}

// handleRepoIssuesOff serves POST /{ns}/{name}/settings/issues/{id}/off.
func (s *Server) handleRepoIssuesOff(w http.ResponseWriter, r *http.Request) {
	rec, _, ok := s.issuesSettingsAccess(w, r)
	if !ok {
		return
	}
	err := s.opts.IssueSettings.TurnOff(r.Context(), *rec, chi.URLParam(r, "id"))
	c := s.repoSettingsIssues(r.Context(), rec)
	if err != nil {
		c.Error = issuesFailure(r.Context(), rec, err)
	} else {
		c.Notice = "Turned off. Its issues are kept and come back when it is turned on."
	}
	s.renderIssuesSection(w, r, rec, c)
}

// handleRepoIssuesOn serves POST /{ns}/{name}/settings/issues/on.
func (s *Server) handleRepoIssuesOn(w http.ResponseWriter, r *http.Request) {
	rec, by, ok := s.issuesSettingsAccess(w, r)
	if !ok {
		return
	}
	err := s.opts.IssueSettings.TurnOn(r.Context(), *rec, r.FormValue("kind"), by)
	c := s.repoSettingsIssues(r.Context(), rec)
	if err != nil {
		c.Error = issuesFailure(r.Context(), rec, err)
	} else {
		c.Notice = "Turned on."
	}
	s.renderIssuesSection(w, r, rec, c)
}

// handleRepoIssuesConnect serves POST /{ns}/{name}/settings/issues/connect:
// an outside tracker's connect form.
func (s *Server) handleRepoIssuesConnect(w http.ResponseWriter, r *http.Request) {
	rec, by, ok := s.issuesSettingsAccess(w, r)
	if !ok {
		return
	}
	kind := r.FormValue("kind")
	values := map[string]string{}
	for k, v := range r.PostForm {
		if k != "kind" && len(v) > 0 {
			values[k] = v[0]
		}
	}
	got, err := s.opts.IssueSettings.Connect(r.Context(), *rec, kind, values, by)
	c := s.repoSettingsIssues(r.Context(), rec)
	if err != nil {
		c.ConnectKind, c.Values = kind, values
		var ce *issues.ConfigError
		if errors.As(err, &ce) {
			c.ConnectError, c.ConnectField = ce.Message, ce.Field
		} else {
			log.WarnContext(r.Context(), "repo settings issues connect", "repo", rec.QualifiedName(), "err", err)
			c.ConnectError = "Could not connect. Try again."
		}
		s.renderIssuesSection(w, r, rec, c)
		return
	}
	c.Notice = "Connected " + got.Label + ". Give your adapter the signing secret, then press Check."
	s.renderIssuesSection(w, r, rec, c)
}

// handleRepoIssuesRemove serves POST /{ns}/{name}/settings/issues/{id}/remove.
func (s *Server) handleRepoIssuesRemove(w http.ResponseWriter, r *http.Request) {
	rec, _, ok := s.issuesSettingsAccess(w, r)
	if !ok {
		return
	}
	err := s.opts.IssueSettings.Remove(r.Context(), *rec, chi.URLParam(r, "id"))
	c := s.repoSettingsIssues(r.Context(), rec)
	if err != nil {
		c.Error = issuesFailure(r.Context(), rec, err)
	} else {
		c.Notice = "Removed."
	}
	s.renderIssuesSection(w, r, rec, c)
}

// handleRepoIssuesCheck serves POST /{ns}/{name}/settings/issues/{id}/check:
// asks the tracker for one issue, as the issue list does.
func (s *Server) handleRepoIssuesCheck(w http.ResponseWriter, r *http.Request) {
	rec, _, ok := s.issuesSettingsAccess(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	err := s.opts.IssueSettings.Check(r.Context(), *rec, id)
	c := s.repoSettingsIssues(r.Context(), rec)
	label := "The tracker"
	for _, t := range c.Trackers {
		if t.ID == id {
			label = t.Label
		}
	}
	if err != nil {
		c.Error, c.ErrorID = label+" did not answer: "+checkFailure(err), id
	} else {
		c.Notice = label + " answered."
	}
	s.renderIssuesSection(w, r, rec, c)
}

// checkFailure is why a tracker's check failed, in words for its owner.
func checkFailure(err error) string {
	var ce *connect.Error
	var op *net.OpError
	switch {
	case errors.As(err, &ce):
		return strings.TrimSuffix(ce.Message, ".") + "."
	case errors.Is(err, webhook.ErrRefusedAddress):
		return "GitStack does not call that address."
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		return "it took longer than " + issues.SourceTimeout.String() + "."
	case errors.As(err, &op) && op.Op == "dial":
		return "GitStack could not connect to it."
	}
	msg := err.Error()
	if i := strings.LastIndex(msg, "httptracker: "); i >= 0 {
		msg = msg[i+len("httptracker: "):]
	}
	return strings.TrimSuffix(msg, ".") + "."
}
