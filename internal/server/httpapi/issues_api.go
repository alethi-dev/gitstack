package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/gitstackissues"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/issueevents"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/vouch"
)

// The issues API (docs/design/2026-11-24-issue-trackers.md, GitStack
// issues), at /api/v1/repos/{ns}/{name}/issues: list (issues_list.go),
// create, get, update and comment (and edit or delete a comment), plus
// state for the issue page's buttons. An issue is named by its page's
// path segment (issues.IssuePath): its reference with "#" dropped
// ("I12"), and a bare number as GitHub's "#12". Every route dispatches
// through the repo's trackers, so GitHub issues keep working on the same
// paths.
//
// Who may do what: read access to see a source the viewer may see
// (issues.Visible); to file and comment, read access and a session where
// the tracker takes writes from readers (GitStack's own), else write; to
// label, assign, and close or edit someone else's issue, write.

// vouchAllows is the repo's vouch gate (docs/design/2026-11-24-vouch.md)
// on an issue create (vouch.SurfaceIssues) or comment
// (vouch.SurfaceComments): it writes the refusal and answers false.
func (s *Server) vouchAllows(w http.ResponseWriter, r *http.Request, rec *registry.Repo, surface vouch.Surface) bool {
	if refusal := s.vouch.Check(r.Context(), rec, ctxUser(r), surface); refusal != nil {
		writeVouchRefusal(w, refusal)
		return false
	}
	return true
}

// registerIssueRoutes mounts the issues API on the per-repo subtree.
func (s *Server) registerIssueRoutes(r chi.Router) {
	r.With(s.requirePerm(authz.PermRead)).Get("/issues", s.handleIssueList)
	r.With(s.requirePerm(authz.PermRead)).Get("/issues/templates", s.handleIssueTemplates)
	r.With(s.requireAuthPerm(authz.PermRead)).Post("/issues", s.boundedMutation(s.handleIssueCreate))
	r.With(s.requirePerm(authz.PermRead)).Get("/issues/{ref}", s.handleIssueGet)
	r.With(s.requireAuthPerm(authz.PermRead)).Patch("/issues/{ref}", s.boundedMutation(s.handleIssueUpdate))
	r.With(s.requireAuthPerm(authz.PermRead)).Post("/issues/{ref}/comments", s.boundedMutation(s.handleIssueComment))
	r.With(s.requireAuthPerm(authz.PermRead)).Patch("/issues/{ref}/comments/{id}", s.boundedMutation(s.handleIssueCommentEdit))
	r.With(s.requireAuthPerm(authz.PermRead)).Delete("/issues/{ref}/comments/{id}", s.boundedMutation(s.handleIssueCommentDelete))
	r.With(s.requireAuthPerm(authz.PermRead)).Post("/issues/{ref}/state", s.boundedMutation(s.handleIssueState))
	r.With(s.requireAuthPerm(authz.PermWrite)).Post("/issues/bulk", s.boundedMutation(s.handleIssueBulk))
	r.With(s.requireAuthPerm(authz.PermRead)).Put("/issues/{ref}/subscription", s.boundedMutation(s.handleIssueSubscription))
}

// issueLabelJSON is one label: its name and color (six hex digits, "" for
// none).
type issueLabelJSON struct {
	Name  string `json:"name"`
	Color string `json:"color"`
}

// issueJSON is one issue as the API answers it.
type issueJSON struct {
	// Ref is the issue as people type it now ("I12", "#12"), ready for
	// --fixes.
	Ref string `json:"ref"`
	// Tracker is the tracker's kind ("gitstack", "github"), Source its
	// name as people read it.
	Tracker string `json:"tracker"`
	Source  string `json:"source"`
	Key     string `json:"key"`
	Title   string `json:"title"`
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
	// DuplicateOf is, for an issue closed as a duplicate, the issue it
	// repeats as people type it now ("#4").
	DuplicateOf string           `json:"duplicate_of,omitempty"`
	Status      string           `json:"status,omitempty"`
	Labels      []issueLabelJSON `json:"labels"`
	Assignees   []string         `json:"assignees"`
	Author      string           `json:"author"`
	Body        string           `json:"body,omitempty"`
	// Comments counts the comments; absent when the tracker does not say.
	Comments  *int   `json:"comments,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
	ClosedAt  string `json:"closed_at,omitempty"`
	// URL is the issue's page on GitStack; SourceURL the issue at its
	// tracker, when that is elsewhere.
	URL       string `json:"url"`
	SourceURL string `json:"source_url,omitempty"`
}

// issueCommentJSON is one comment.
type issueCommentJSON struct {
	ID          string `json:"id"`
	Author      string `json:"author"`
	Body        string `json:"body"`
	CreatedAt   string `json:"created_at,omitempty"`
	Edited      bool   `json:"edited,omitempty"`
	ViaGitStack bool   `json:"via_gitstack,omitempty"`
}

// issueEventJSON is one change in an issue's history (issueevents): who
// made it (a handle, "" for GitStack), when, and what changed.
type issueEventJSON struct {
	Kind        string   `json:"kind"`
	Actor       string   `json:"actor,omitempty"`
	At          string   `json:"at"`
	Added       []string `json:"added,omitempty"`
	Removed     []string `json:"removed,omitempty"`
	From        string   `json:"from,omitempty"`
	To          string   `json:"to,omitempty"`
	Reason      string   `json:"reason,omitempty"`
	DuplicateOf string   `json:"duplicate_of,omitempty"`
	Branch      string   `json:"branch,omitempty"`
	Review      string   `json:"review,omitempty"`
	Reviews     []string `json:"reviews,omitempty"`
}

// issueEventsOut is an issue's history as the API answers it, comments
// left out (they are the comments): labels and branches as they are,
// people by handle, a duplicate's issue as people type it now.
func (s *Server) issueEventsOut(ctx context.Context, rec registry.Repo, integrationID, key string) []issueEventJSON {
	out := []issueEventJSON{}
	events, err := s.issues.Events(ctx, integrationID, key)
	if err != nil || len(events) == 0 {
		return out
	}
	var ids []string
	for _, e := range events {
		ids = append(ids, e.ActorID)
		if e.Kind == issueevents.Assigned {
			ids = append(ids, e.Data.Added...)
			ids = append(ids, e.Data.Removed...)
		}
	}
	people, _ := s.users.ByULIDs(ctx, ids)
	handle := func(id string) string {
		if u := people[id]; u != nil {
			return u.Handle
		}
		return ""
	}
	handles := func(ids []string) []string {
		var hs []string
		for _, id := range ids {
			if h := handle(id); h != "" {
				hs = append(hs, h)
			}
		}
		return hs
	}
	m, _ := s.issues.Map(ctx, rec)
	for _, e := range events {
		if e.Kind == issueevents.Commented {
			continue
		}
		j := issueEventJSON{Kind: e.Kind, Actor: handle(e.ActorID), At: stamp(e.At), Added: e.Data.Added, Removed: e.Data.Removed,
			From: e.Data.From, To: e.Data.To, Reason: e.Data.Reason, Branch: e.Data.Branch, Review: e.Data.Review, Reviews: e.Data.Reviews}
		if e.Kind == issueevents.Assigned {
			j.Added, j.Removed = handles(e.Data.Added), handles(e.Data.Removed)
		}
		if id, k, ok := strings.Cut(e.Data.DuplicateOf, "/"); ok {
			j.DuplicateOf, _ = m.Canonical(id, k)
		}
		out = append(out, j)
	}
	return out
}

// issueStackJSON is one stack that names an issue (issues.LinkedStack).
type issueStackJSON struct {
	Branch   string `json:"branch"`
	State    string `json:"state"`
	ReviewID string `json:"review_id,omitempty"`
	Title    string `json:"title,omitempty"`
	URL      string `json:"url,omitempty"`
	LandedAt string `json:"landed_at,omitempty"`
	ClosedAt string `json:"closed_at,omitempty"`
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// issueOut is iss of src on rec as the API answers it.
func (s *Server) issueOut(ctx context.Context, rec registry.Repo, src issues.Source, iss connect.Issue) issueJSON {
	ref := src.Ref(iss.Key)
	out := issueJSON{
		Ref: ref, Tracker: src.In.Kind, Source: src.Label(), Key: iss.Key, Title: iss.Title,
		State: string(iss.State), Reason: iss.Reason, Status: iss.Status, Labels: []issueLabelJSON{},
		Assignees: iss.Assignees, Author: iss.Author, Body: iss.Body,
		CreatedAt: stamp(iss.CreatedAt), UpdatedAt: stamp(iss.UpdatedAt), ClosedAt: stamp(iss.ClosedAt),
		URL: strings.TrimRight(s.publicBase(), "/") + issues.IssuePath(rec, ref),
	}
	if out.Assignees == nil {
		out.Assignees = []string{}
	}
	for _, l := range iss.Labels {
		out.Labels = append(out.Labels, issueLabelJSON{Name: l.Name, Color: l.Color})
	}
	if iss.Comments >= 0 {
		n := iss.Comments
		out.Comments = &n
	}
	if iss.URL != "" && iss.URL != out.URL {
		out.SourceURL = iss.URL
	}
	if iss.DuplicateOf != "" && s.issues != nil {
		if m, err := s.issues.Map(ctx, rec); err == nil {
			id, key, _ := strings.Cut(iss.DuplicateOf, "/")
			out.DuplicateOf, _ = m.Canonical(id, key)
		}
	}
	return out
}

// publicBase is the server's address for links it answers with, "" when
// it has none configured (links stay relative).
func (s *Server) publicBase() string {
	if s.cfg == nil {
		return ""
	}
	return s.cfg.PublicURL
}

// issueAt is the tracker and key the route's {ref} names, when the viewer
// may see it. It answers the request itself (and ok is false) when the
// repo has no such tracker, the viewer may not see it, or the tracker
// renders no pages.
func (s *Server) issueAt(w http.ResponseWriter, r *http.Request) (src issues.Source, pages connect.Pages, key string, ok bool) {
	src, key, ok = s.issueRef(w, r)
	if !ok {
		return src, nil, "", false
	}
	pages, ok = src.Tracker.(connect.Pages)
	if !ok {
		writeErr(w, http.StatusConflict, "issue_elsewhere", src.Label()+" issues are not shown on GitStack")
		return src, nil, "", false
	}
	return src, pages, key, true
}

// issueRef is the tracker and key the route's {ref} names, when the
// viewer may see it, whatever the tracker renders. It answers the request
// itself (and ok is false) otherwise.
func (s *Server) issueRef(w http.ResponseWriter, r *http.Request) (src issues.Source, key string, ok bool) {
	if s.issues == nil {
		writeErr(w, http.StatusServiceUnavailable, "issues_disabled", "this server keeps no issues")
		return src, "", false
	}
	rec := ctxRepo(r)
	src, key, err := s.issues.ResolvePath(r.Context(), *rec, chi.URLParam(r, "ref"))
	var unknown *issues.UnknownPrefixError
	var bad *issues.BadKeyError
	switch {
	case errors.As(err, &unknown), errors.As(err, &bad):
		writeErr(w, http.StatusNotFound, "issue_not_found", err.Error())
		return src, "", false
	case err != nil:
		writeInternalErr(r.Context(), w, "issues", err)
		return src, "", false
	}
	if !issues.Visible(src, *rec, authz.CanWrite(ctxUser(r), rec)) {
		writeErr(w, http.StatusNotFound, "issue_not_found", "no issue "+chi.URLParam(r, "ref"))
		return src, "", false
	}
	return src, key, true
}

// issueRefusal is a refusal of an issue write, answered whole by one
// request or per issue by a bulk one.
type issueRefusal struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func refuse(status int, code, msg string) *issueRefusal {
	return &issueRefusal{Status: status, Code: code, Message: msg}
}

func (f *issueRefusal) write(w http.ResponseWriter) { writeErr(w, f.Status, f.Code, f.Message) }

// trackerRefusal is a tracker's refusal of a write.
func trackerRefusal(err error) *issueRefusal {
	var ce *connect.Error
	var unknown *gitstackissues.UnknownAccountError
	switch {
	case errors.Is(err, connect.ErrNoIssue):
		return refuse(http.StatusNotFound, "issue_not_found", "no such issue")
	case errors.Is(err, connect.ErrNoComment):
		return refuse(http.StatusNotFound, "comment_not_found", "no such comment")
	case errors.As(err, &unknown):
		return refuse(http.StatusBadRequest, "unknown_account", unknown.Error())
	case errors.As(err, &ce):
		return refuse(http.StatusConflict, "not_linked", ce.Message)
	default:
		return refuse(http.StatusBadGateway, "tracker_failed", err.Error())
	}
}

// writeTrackerErr answers a tracker's refusal of a write.
func writeTrackerErr(w http.ResponseWriter, err error) { trackerRefusal(err).write(w) }

// mayWrite reports whether the viewer may file in or comment on src:
// a writer always, a reader only where the tracker takes their writes.
func mayWrite(src issues.Source, canWrite bool) bool {
	return canWrite || issues.OpenToReaders(src)
}

// writeActor is who a write to src is made as: the viewer, and for a
// tracker that posts to an outside service, their identity there
// (writeBackActor) when they post as themselves.
func (s *Server) writeActor(w http.ResponseWriter, r *http.Request, src issues.Source) (connect.Actor, bool) {
	if issues.OpenToReaders(src) {
		return s.issueActor(r), true
	}
	return s.writeBackActor(w, r, ctxRepo(r).Namespace)
}

// checkAssignees refuses a handle that names no account with write on rec:
// only they can be assigned.
func (s *Server) checkAssignees(w http.ResponseWriter, r *http.Request, rec *registry.Repo, handles []string) bool {
	if f := s.assigneeRefusal(r.Context(), rec, handles); f != nil {
		f.write(w)
		return false
	}
	return true
}

func (s *Server) assigneeRefusal(ctx context.Context, rec *registry.Repo, handles []string) *issueRefusal {
	for _, h := range handles {
		h = strings.TrimPrefix(strings.TrimSpace(h), "@")
		if h == "" {
			continue
		}
		u, ok := s.users.ByHandle(ctx, h)
		if !ok || u == nil {
			return refuse(http.StatusBadRequest, "unknown_account", "no account @"+h)
		}
		if !authz.CanWrite(s.withOrgMemberships(ctx, u), rec) {
			return refuse(http.StatusBadRequest, "assignee_not_writer", "@"+h+" can't be assigned: only people with write on "+rec.QualifiedName()+" can")
		}
	}
	return nil
}

// handleIssueCreate files an issue: POST /issues {title, body, labels,
// assignees, tracker, template}. tracker is a kind ("github"); "" is the
// repo's default. Labels and assignees need write. template names one of
// the repo's issue templates (issues.Templates): the title takes its
// prefix, an empty body its text, and the issue its labels, whoever files
// it, since they come from the repo's own files.
func (s *Server) handleIssueCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title     string   `json:"title"`
		Body      string   `json:"body"`
		Labels    []string `json:"labels"`
		Assignees []string `json:"assignees"`
		Tracker   string   `json:"tracker"`
		Template  string   `json:"template"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "malformed JSON body")
		return
	}
	var tpl *issues.Template
	if req.Template != "" {
		all, err := issues.Templates(r.Context(), s.git, *ctxRepo(r))
		if err != nil {
			writeInternalErr(r.Context(), w, "issue_templates", err)
			return
		}
		t, ok := issues.FindTemplate(all, req.Template)
		if !ok {
			writeErr(w, http.StatusBadRequest, "template_not_found", "no issue template "+req.Template+" in "+issues.TemplatesDir)
			return
		}
		tpl = &t
	}
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" {
		writeErr(w, http.StatusBadRequest, "title_required", "an issue needs a title")
		return
	}
	if s.issues == nil {
		writeErr(w, http.StatusServiceUnavailable, "issues_disabled", "this server keeps no issues")
		return
	}
	rec, u := ctxRepo(r), ctxUser(r)
	canWrite := authz.CanWrite(u, rec)
	src, err := s.issues.Creator(r.Context(), *rec, req.Tracker)
	if errors.Is(err, issues.ErrNoCreator) {
		msg := "this repo files no issues"
		if req.Tracker != "" {
			msg = "this repo files no " + req.Tracker + " issues"
		}
		writeErr(w, http.StatusConflict, "no_tracker", msg)
		return
	}
	if err != nil {
		writeInternalErr(r.Context(), w, "issues", err)
		return
	}
	if !issues.Visible(src, *rec, canWrite) || !mayWrite(src, canWrite) {
		writeErr(w, http.StatusForbidden, "forbidden", "only people with write on "+rec.QualifiedName()+" file "+src.Label()+" issues here")
		return
	}
	if !canWrite && (len(req.Labels) > 0 || len(req.Assignees) > 0) {
		writeErr(w, http.StatusForbidden, "forbidden", "only people with write label and assign issues")
		return
	}
	if tpl != nil {
		req.Title = tpl.TitleWith(req.Title)
		if strings.TrimSpace(req.Body) == "" {
			req.Body = tpl.Body
		}
		for _, l := range tpl.Labels {
			if !slices.ContainsFunc(req.Labels, func(x string) bool { return strings.EqualFold(strings.TrimSpace(x), l) }) {
				req.Labels = append(req.Labels, l)
			}
		}
	}
	if !s.checkAssignees(w, r, rec, req.Assignees) || !s.vouchAllows(w, r, rec, vouch.SurfaceIssues) || !s.discussionAllowed(r.Context(), w, rec, u, true) {
		return
	}
	actor, ok := s.writeActor(w, r, src)
	if !ok {
		return
	}
	iss, err := src.Tracker.(connect.Creator).Create(r.Context(), src.In, connect.NewIssue{
		Title: req.Title, Body: req.Body, Labels: req.Labels, Assignees: req.Assignees,
		LabelColors: s.labelColorsFor(r.Context(), *rec, src, req.Labels),
	}, actor)
	if err != nil {
		writeTrackerErr(w, err)
		return
	}
	s.recordComments(r.Context(), rec, u, 1)
	writeJSON(w, http.StatusCreated, s.issueOut(r.Context(), *rec, src, iss))
}

// labelColorsFor is the colors rec's other trackers give the labels names
// (its GitHub issues' labels, say), so a label src makes for the first
// time takes the color people already know it by. A tracker that cannot
// list its labels gives none.
func (s *Server) labelColorsFor(ctx context.Context, rec registry.Repo, src issues.Source, names []string) map[string]string {
	if len(names) == 0 || s.issues == nil {
		return nil
	}
	srcs, err := s.issues.Sources(ctx, rec)
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for _, other := range srcs {
		lister, ok := other.Tracker.(connect.LabelLister)
		if !ok || other.In.ID == src.In.ID {
			continue
		}
		labels, err := lister.Labels(ctx, other.In)
		if err != nil {
			continue
		}
		for _, l := range labels {
			for _, n := range names {
				if l.Color != "" && strings.EqualFold(strings.TrimSpace(n), l.Name) && out[n] == "" {
					out[n] = l.Color
				}
			}
		}
	}
	return out
}

// handleIssueGet answers one issue with its comments and the stacks that
// name it.
func (s *Server) handleIssueGet(w http.ResponseWriter, r *http.Request) {
	src, key, ok := s.issueRef(w, r)
	if !ok {
		return
	}
	rec := ctxRepo(r)
	iss, comments, err := src.Get(r.Context(), key)
	if err != nil {
		writeTrackerErr(w, err)
		return
	}
	out := struct {
		Issue    issueJSON          `json:"issue"`
		Comments []issueCommentJSON `json:"comments"`
		Stacks   []issueStackJSON   `json:"stacks"`
		// Events is the issue's history, oldest first: labels, assignees,
		// title, state, and the stacks that linked and unlinked it.
		Events []issueEventJSON `json:"events"`
	}{Issue: s.issueOut(r.Context(), *rec, src, iss), Comments: []issueCommentJSON{}, Stacks: []issueStackJSON{},
		Events: s.issueEventsOut(r.Context(), *rec, src.In.ID, key)}
	for _, c := range comments {
		out.Comments = append(out.Comments, issueCommentJSON{ID: c.ID, Author: c.Author, Body: c.Body, CreatedAt: stamp(c.CreatedAt), Edited: c.Edited, ViaGitStack: c.ViaGitStack})
	}
	stacks, err := s.issues.Stacks(r.Context(), *rec, src.In.ID, key)
	if err != nil {
		writeInternalErr(r.Context(), w, "issue_stacks", err)
		return
	}
	for _, st := range stacks {
		j := issueStackJSON{Branch: st.Branch, State: st.State, ReviewID: st.ReviewID, Title: st.Title, LandedAt: st.LandedAt, ClosedAt: st.ClosedAt}
		if st.ReviewID != "" {
			j.URL = strings.TrimRight(s.publicBase(), "/") + "/" + rec.Namespace + "/" + rec.Name + "/reviews/" + st.ReviewID
		}
		out.Stacks = append(out.Stacks, j)
	}
	writeJSON(w, http.StatusOK, out)
}

// isAuthor reports whether u filed iss.
func isAuthor(u *users.User, iss connect.Issue) bool {
	return u != nil && iss.Author != "" && strings.EqualFold(u.Handle, iss.Author)
}

// handleIssueUpdate changes an issue: PATCH /issues/{ref} {title, body,
// state, reason, duplicate_of, add_labels, remove_labels, add_assignees,
// remove_assignees}, each optional. Its author or a writer edits the text
// and the state; labels and assignees need write.
func (s *Server) handleIssueUpdate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title           *string  `json:"title"`
		Body            *string  `json:"body"`
		State           string   `json:"state"`
		Reason          string   `json:"reason"`
		DuplicateOf     string   `json:"duplicate_of"`
		AddLabels       []string `json:"add_labels"`
		RemoveLabels    []string `json:"remove_labels"`
		AddAssignees    []string `json:"add_assignees"`
		RemoveAssignees []string `json:"remove_assignees"`
	}
	src, pages, key, ok := s.issueAt(w, r)
	if !ok {
		return
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "malformed JSON body")
		return
	}
	if req.Title != nil && strings.TrimSpace(*req.Title) == "" {
		writeErr(w, http.StatusBadRequest, "title_required", "an issue needs a title")
		return
	}
	rec, u := ctxRepo(r), ctxUser(r)
	canWrite := authz.CanWrite(u, rec)
	current, _, err := pages.Get(r.Context(), src.In, key)
	if err != nil {
		writeTrackerErr(w, err)
		return
	}
	own := isAuthor(u, current) && issues.OpenToReaders(src)
	tags := len(req.AddLabels)+len(req.RemoveLabels)+len(req.AddAssignees)+len(req.RemoveAssignees) > 0
	switch {
	case tags && !canWrite:
		writeErr(w, http.StatusForbidden, "forbidden", "only people with write label and assign issues")
		return
	case (req.Title != nil || req.Body != nil || req.State != "") && !canWrite && !own:
		writeErr(w, http.StatusForbidden, "forbidden", "only the issue's author and people with write change it")
		return
	}
	edit := connect.IssueEdit{Title: req.Title, Body: req.Body, AddLabels: req.AddLabels, RemoveLabels: req.RemoveLabels,
		AddAssignees: req.AddAssignees, RemoveAssignees: req.RemoveAssignees,
		LabelColors: s.labelColorsFor(r.Context(), *rec, src, req.AddLabels)}
	if req.Title != nil || req.Body != nil || tags {
		ed, ok := src.Tracker.(connect.Editor)
		if !ok {
			writeErr(w, http.StatusConflict, "issue_elsewhere", src.Label()+" issues are edited on "+src.Label())
			return
		}
		if !s.checkAssignees(w, r, rec, req.AddAssignees) {
			return
		}
		if _, err := ed.Edit(r.Context(), src.In, key, edit, s.issueActor(r)); err != nil {
			writeTrackerErr(w, err)
			return
		}
	}
	if req.State != "" {
		if !s.setIssueState(w, r, src, pages, key, req.State, req.Reason, req.DuplicateOf) {
			return
		}
	}
	iss, _, err := pages.Get(r.Context(), src.In, key)
	if err != nil {
		writeTrackerErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.issueOut(r.Context(), *rec, src, iss))
}

// setIssueState closes or reopens key, answering the request itself on
// a refusal. A close as a duplicate names the issue it repeats (dupOf, a
// reference such as "I4" or "#4"), which a duplicate_of alone implies.
func (s *Server) setIssueState(w http.ResponseWriter, r *http.Request, src issues.Source, pages connect.Pages, key, state, reason, dupOf string) bool {
	actor, ok := s.writeActor(w, r, src)
	if !ok {
		return false
	}
	if f := s.issueState(r, src, pages, key, state, reason, dupOf, actor); f != nil {
		f.write(w)
		return false
	}
	return true
}

// issueState is setIssueState as actor, answering its refusal.
func (s *Server) issueState(r *http.Request, src issues.Source, pages connect.Pages, key, state, reason, dupOf string, actor connect.Actor) *issueRefusal {
	if state != "open" && state != "closed" {
		return refuse(http.StatusBadRequest, "bad_request", "state must be open or closed")
	}
	dupOf = strings.TrimSpace(dupOf)
	if state == "closed" && reason == "" && dupOf != "" {
		reason = connect.ReasonDuplicate
	}
	if state == "closed" && reason != "" && reason != connect.ReasonCompleted && reason != connect.ReasonNotPlanned && reason != connect.ReasonDuplicate {
		return refuse(http.StatusBadRequest, "bad_request", "reason must be completed, not_planned or duplicate")
	}
	if state == "closed" && reason == connect.ReasonDuplicate {
		dc, ok := src.Tracker.(connect.DuplicateCloser)
		if !ok {
			return refuse(http.StatusConflict, "duplicate_unsupported", src.Label()+" issues are not closed as duplicates here")
		}
		of, f := s.duplicateTarget(r, src, key, dupOf)
		if f != nil {
			return f
		}
		if err := dc.CloseAsDuplicate(r.Context(), src.In, key, of, actor); err != nil {
			return trackerRefusal(err)
		}
		return nil
	}
	if err := pages.SetState(r.Context(), src.In, key, connect.State(state), reason, actor); err != nil {
		return trackerRefusal(err)
	}
	return nil
}

// duplicateTarget is the issue ref names, as a duplicate's DuplicateOf
// ("<integration id>/<key>"): an issue of the repo the viewer may see,
// other than key itself.
func (s *Server) duplicateTarget(r *http.Request, src issues.Source, key, ref string) (string, *issueRefusal) {
	if ref == "" {
		return "", refuse(http.StatusBadRequest, "duplicate_of_required", "a duplicate names the issue it repeats (duplicate_of)")
	}
	rec := ctxRepo(r)
	target, tkey, err := s.issues.Resolve(r.Context(), *rec, ref)
	var unknown *issues.UnknownPrefixError
	var bad *issues.BadKeyError
	switch {
	case errors.As(err, &unknown), errors.As(err, &bad):
		return "", refuse(http.StatusBadRequest, "duplicate_not_found", "no issue "+ref)
	case err != nil:
		log.WarnContext(r.Context(), "issues: resolve a duplicate's issue", "ref", ref, "err", err)
		return "", refuse(http.StatusInternalServerError, "issues", "could not read the repo's trackers")
	}
	if !issues.Visible(target, *rec, authz.CanWrite(ctxUser(r), rec)) {
		return "", refuse(http.StatusBadRequest, "duplicate_not_found", "no issue "+ref)
	}
	if target.In.ID == src.In.ID && tkey == key {
		return "", refuse(http.StatusBadRequest, "duplicate_of_self", "an issue can't be a duplicate of itself")
	}
	found, err := target.Tracker.Lookup(r.Context(), target.In, []string{tkey})
	if err != nil {
		return "", trackerRefusal(err)
	}
	if _, ok := found[tkey]; !ok {
		return "", refuse(http.StatusBadRequest, "duplicate_not_found", "no issue "+ref)
	}
	return target.In.ID + "/" + tkey, nil
}

// handleIssueComment adds a comment: POST /issues/{ref}/comments {body}.
func (s *Server) handleIssueComment(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Body string `json:"body"`
	}
	src, pages, key, ok := s.issueAt(w, r)
	if !ok {
		return
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Body) == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "body required")
		return
	}
	rec, u := ctxRepo(r), ctxUser(r)
	if !mayWrite(src, authz.CanWrite(u, rec)) {
		writeErr(w, http.StatusForbidden, "forbidden", "only people with write on "+rec.QualifiedName()+" comment on its "+src.Label()+" issues here")
		return
	}
	if !s.vouchAllows(w, r, rec, vouch.SurfaceComments) || !s.discussionAllowed(r.Context(), w, rec, u, true) {
		return
	}
	actor, ok := s.writeActor(w, r, src)
	if !ok {
		return
	}
	if err := pages.Comment(r.Context(), src.In, key, req.Body, actor); err != nil {
		writeTrackerErr(w, err)
		return
	}
	s.recordComments(r.Context(), rec, u, 1)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// issueCommentAt is the comment the route's {id} names on the issue its
// {ref} names, with the tracker that edits it. It answers the request
// itself (and ok is false) when the tracker edits no comments here or the
// issue has no such comment.
func (s *Server) issueCommentAt(w http.ResponseWriter, r *http.Request) (src issues.Source, ed connect.CommentEditor, key string, c connect.IssueComment, ok bool) {
	src, pages, key, ok := s.issueAt(w, r)
	if !ok {
		return src, nil, "", c, false
	}
	ed, ok = src.Tracker.(connect.CommentEditor)
	if !ok {
		writeErr(w, http.StatusConflict, "issue_elsewhere", src.Label()+" comments are edited on "+src.Label())
		return src, nil, "", c, false
	}
	_, comments, err := pages.Get(r.Context(), src.In, key)
	if err != nil {
		writeTrackerErr(w, err)
		return src, nil, "", c, false
	}
	id := chi.URLParam(r, "id")
	for _, cm := range comments {
		if cm.ID == id {
			return src, ed, key, cm, true
		}
	}
	writeErr(w, http.StatusNotFound, "comment_not_found", "no such comment")
	return src, nil, "", c, false
}

// commentAuthor reports whether u wrote c.
func commentAuthor(u *users.User, c connect.IssueComment) bool {
	return u != nil && c.Author != "" && strings.EqualFold(u.Handle, c.Author)
}

// handleIssueCommentEdit changes a comment's text: PATCH
// /issues/{ref}/comments/{id} {body}. Only its author may.
func (s *Server) handleIssueCommentEdit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Body string `json:"body"`
	}
	src, ed, key, c, ok := s.issueCommentAt(w, r)
	if !ok {
		return
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Body) == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "body required")
		return
	}
	if !commentAuthor(ctxUser(r), c) {
		writeErr(w, http.StatusForbidden, "forbidden", "only a comment's author edits it")
		return
	}
	if err := ed.EditComment(r.Context(), src.In, key, c.ID, req.Body, s.issueActor(r)); err != nil {
		writeTrackerErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleIssueCommentDelete removes a comment: DELETE
// /issues/{ref}/comments/{id}. Its author may, and so may people with
// write, who keep the repo's conversations in order.
func (s *Server) handleIssueCommentDelete(w http.ResponseWriter, r *http.Request) {
	src, ed, key, c, ok := s.issueCommentAt(w, r)
	if !ok {
		return
	}
	rec, u := ctxRepo(r), ctxUser(r)
	if !commentAuthor(u, c) && !authz.CanWrite(u, rec) {
		writeErr(w, http.StatusForbidden, "forbidden", "only a comment's author and people with write delete it")
		return
	}
	if err := ed.DeleteComment(r.Context(), src.In, key, c.ID, s.issueActor(r)); err != nil {
		writeTrackerErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleIssueState closes or reopens an issue: POST /issues/{ref}/state
// {state, reason, duplicate_of}, the issue page's close menu. A writer may; so may the
// author of an issue in a tracker that takes readers' writes.
func (s *Server) handleIssueState(w http.ResponseWriter, r *http.Request) {
	var req struct {
		State       string `json:"state"`
		Reason      string `json:"reason"`
		DuplicateOf string `json:"duplicate_of"`
	}
	src, pages, key, ok := s.issueAt(w, r)
	if !ok {
		return
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "state must be open or closed")
		return
	}
	rec, u := ctxRepo(r), ctxUser(r)
	if !authz.CanWrite(u, rec) {
		current, _, err := pages.Get(r.Context(), src.In, key)
		if err != nil {
			writeTrackerErr(w, err)
			return
		}
		if !isAuthor(u, current) || !issues.OpenToReaders(src) {
			writeErr(w, http.StatusForbidden, "forbidden", "only the issue's author and people with write close or reopen it")
			return
		}
	}
	if s.setIssueState(w, r, src, pages, key, req.State, req.Reason, req.DuplicateOf) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// issueTemplateJSON is one issue template (issues.Template).
type issueTemplateJSON struct {
	Slug   string   `json:"slug"`
	Name   string   `json:"name"`
	About  string   `json:"about,omitempty"`
	Title  string   `json:"title,omitempty"`
	Labels []string `json:"labels"`
	Body   string   `json:"body"`
}

// handleIssueTemplates answers the repo's issue templates: GET
// /issues/templates, from .gitstack/issue_templates on the default branch.
func (s *Server) handleIssueTemplates(w http.ResponseWriter, r *http.Request) {
	all, err := issues.Templates(r.Context(), s.git, *ctxRepo(r))
	if err != nil {
		writeInternalErr(r.Context(), w, "issue_templates", err)
		return
	}
	out := struct {
		Templates []issueTemplateJSON `json:"templates"`
	}{Templates: []issueTemplateJSON{}}
	for _, t := range all {
		labels := t.Labels
		if labels == nil {
			labels = []string{}
		}
		out.Templates = append(out.Templates, issueTemplateJSON{Slug: t.Slug, Name: t.Name, About: t.About, Title: t.Title, Labels: labels, Body: t.Body})
	}
	writeJSON(w, http.StatusOK, out)
}

// handleIssueSubscription follows an issue or stops: PUT
// /issues/{ref}/subscription {subscribed}, the issue page's Subscribe
// button. Anyone signed in who sees the issue may, on a tracker GitStack
// sends the emails of (GitStack's own; GitHub sends GitHub's).
func (s *Server) handleIssueSubscription(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Subscribed bool `json:"subscribed"`
	}
	src, _, key, ok := s.issueAt(w, r)
	if !ok {
		return
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "malformed JSON body")
		return
	}
	if _, own := src.Tracker.(connect.BuiltinTracker); !own {
		writeErr(w, http.StatusConflict, "issue_elsewhere", "follow "+src.Label()+" issues on "+src.Label())
		return
	}
	if err := s.issues.Subscribe(r.Context(), *ctxRepo(r), src.In.ID, key, ctxUser(r).ULID, req.Subscribed); err != nil {
		writeInternalErr(r.Context(), w, "issue_subscription", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"subscribed": req.Subscribed})
}
