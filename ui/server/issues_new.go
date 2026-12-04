package server

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/ui/views"
)

// handleIssueNew serves GET /{ns}/{name}/issues/new, the new-issue form:
// signed in, with a tracker the viewer may file in.
func (s *Server) handleIssueNew(w http.ResponseWriter, r *http.Request) {
	rec, _ := s.opts.Repos.Get(r.Context(), chi.URLParam(r, "ns"), chi.URLParam(r, "name"))
	user, csrf, ok := s.gateRepoRead(w, r, rec)
	if !ok {
		return
	}
	if user == nil {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
		return
	}
	viewer := issueViewerOf(user, rec)
	visible, err := visibleIssueSources(r.Context(), s.issuePageDeps(), *rec, viewer)
	if err != nil {
		s.serverError(w, r, "load issue trackers failed", err)
		return
	}
	data := views.IssueNewData{
		Namespace: rec.Namespace, Name: rec.Name, CSRF: csrf, Viewer: user.Handle, ViewerAvatarURL: user.GitHubAvatarURL,
		ListURL:    "/" + rec.Namespace + "/" + rec.Name + "/issues",
		APIPath:    "/api/v1/repos/" + rec.Namespace + "/" + rec.Name + "/issues",
		SimilarURL: "/" + rec.Namespace + "/" + rec.Name + "/issues/similar",
		CanTag:     viewer.CanWrite,
		Title:      strings.TrimSpace(r.URL.Query().Get("title")),
	}
	var tagger *issues.Source
	for i, src := range issues.CreatorsOf(visible) {
		if !viewer.CanWrite && !issues.OpenToReaders(src) {
			continue
		}
		_, editor := src.Tracker.(connect.Editor)
		data.Creators = append(data.Creators, views.IssueCreatorChoice{
			Kind: src.In.Kind, Label: src.Label(), Default: i == 0, Assigns: editor,
		})
		if editor && tagger == nil {
			tagger = &src
		}
	}
	if len(data.Creators) == 0 {
		s.renderNotFound(w, r)
		return
	}
	if !slices.ContainsFunc(data.Creators, func(c views.IssueCreatorChoice) bool { return c.Default }) {
		data.Creators[0].Default = true
	}
	if data.CanTag && tagger != nil {
		data.RepoLabels, data.Assignable = s.issueTagChoices(r.Context(), *rec, *tagger)
	}
	s.issueNewTemplate(r, *rec, &data)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.IssueNew(data).Render(r.Context(), w)
}

// issueTagChoices is what a writer may put on an issue of src: the
// tracker's labels for the repo, then the labels of the repo's other
// trackers it lacks (a repo's GitHub labels, in their colors, which a
// label made from one keeps), and everyone with write on it, by handle:
// its owner and collaborators, and on an org's repo every member of the
// org (the writers whose LGTM the approval policy counts).
func (s *Server) issueTagChoices(ctx context.Context, rec registry.Repo, src issues.Source) ([]views.IssueLabel, []views.IssuePerson) {
	var all []connect.Label
	if ed, ok := src.Tracker.(connect.Editor); ok {
		if own, err := ed.Labels(ctx, src.In); err == nil {
			all = own
		}
	}
	if s.opts.IssueTrackers != nil {
		if srcs, err := s.opts.IssueTrackers.Sources(ctx, rec); err == nil {
			for _, other := range srcs {
				lister, ok := other.Tracker.(connect.LabelLister)
				if !ok || other.In.ID == src.In.ID {
					continue
				}
				more, err := lister.Labels(ctx, other.In)
				if err != nil {
					continue
				}
				for _, l := range more {
					if !slices.ContainsFunc(all, func(x connect.Label) bool { return strings.EqualFold(x.Name, l.Name) }) {
						all = append(all, l)
					}
				}
			}
		}
	}
	slices.SortStableFunc(all, func(a, b connect.Label) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return connectLabels(all), s.issueAssignable(ctx, rec)
}

// issueFilterChoices is what the list's filter menus offer: the labels of
// the sources the viewer sees (each name once, in its first source's
// color), and for a writer everyone with write.
func (s *Server) issueFilterChoices(ctx context.Context, rec registry.Repo, visible []issues.Source, canWrite bool) ([]views.IssueLabel, []views.IssuePerson) {
	var all []connect.Label
	for _, src := range visible {
		lister, ok := src.Tracker.(connect.LabelLister)
		if !ok {
			continue
		}
		more, err := lister.Labels(ctx, src.In)
		if err != nil {
			continue
		}
		for _, l := range more {
			if !slices.ContainsFunc(all, func(x connect.Label) bool { return strings.EqualFold(x.Name, l.Name) }) {
				all = append(all, l)
			}
		}
	}
	slices.SortStableFunc(all, func(a, b connect.Label) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	if !canWrite {
		return connectLabels(all), nil
	}
	return connectLabels(all), s.issueAssignable(ctx, rec)
}

// issueAssignable is everyone with write on rec, by handle: its owner and
// collaborators, and on an org's repo every member of the org.
func (s *Server) issueAssignable(ctx context.Context, rec registry.Repo) []views.IssuePerson {
	var people []views.IssuePerson
	if s.opts.Users != nil {
		ids := reviewpolicy.Approvers(&rec, s.orgApprovers(ctx, &rec))
		if us, err := s.opts.Users.ByULIDs(ctx, ids); err == nil {
			for _, id := range ids {
				if u := us[id]; u != nil && u.Handle != "" {
					people = append(people, views.IssuePerson{Handle: u.Handle, AvatarURL: u.GitHubAvatarURL})
				}
			}
		}
	}
	slices.SortFunc(people, func(a, b views.IssuePerson) int { return strings.Compare(a.Handle, b.Handle) })
	return people
}

// issueNewTemplate offers rec's issue templates on the new-issue form and
// fills it from the one ?template= picks: the first when it picks none,
// Blank for "blank". A template's labels show checked for a writer; for
// anyone else the server puts them on when the issue is filed.
func (s *Server) issueNewTemplate(r *http.Request, rec registry.Repo, data *views.IssueNewData) {
	all, err := issues.Templates(r.Context(), s.gitReads(), rec)
	if err != nil || len(all) == 0 {
		return
	}
	for _, t := range all {
		data.Templates = append(data.Templates, views.IssueTemplateChoice{Slug: t.Slug, Name: t.Name, About: t.About,
			Title: t.Title, Body: t.Body, Labels: t.Labels})
	}
	pick := strings.TrimSpace(r.URL.Query().Get("template"))
	if strings.EqualFold(pick, "blank") {
		return
	}
	t := all[0]
	if found, ok := issues.FindTemplate(all, pick); ok {
		t = found
	}
	data.Template, data.Body = t.Slug, t.Body
	data.Title = t.TitleWith(data.Title)
	if !data.CanTag {
		return
	}
	for _, name := range t.Labels {
		i := slices.IndexFunc(data.RepoLabels, func(l views.IssueLabel) bool { return strings.EqualFold(l.Name, name) })
		if i < 0 {
			data.RepoLabels = append(data.RepoLabels, views.IssueLabel{Name: name})
			i = len(data.RepoLabels) - 1
		}
		data.TemplateLabels = append(data.TemplateLabels, data.RepoLabels[i])
	}
}
