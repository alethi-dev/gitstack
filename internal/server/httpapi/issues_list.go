package httpapi

import (
	"net/http"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/issues"
)

// handleIssueList answers one page of the repo's combined issue list: GET
// /issues?state=open|closed|all&source=<kind>&q=<words>&assignee=<handle>&author=<handle>&cursor=<next>.
// state defaults to open; q reads label:<name>, assignee:<handle>,
// author:<handle>, references (I12) and title words as the web list's
// search box does. assignee=none lists the issues no one is on; an
// assignee filter leaves out the trackers whose issues are assigned
// elsewhere, named under unassignable. Every tracker the viewer
// may see is merged, newest update first, 25 a page; a tracker that does
// not answer in time is named under unavailable.
func (s *Server) handleIssueList(w http.ResponseWriter, r *http.Request) {
	if s.issues == nil {
		writeErr(w, http.StatusServiceUnavailable, "issues_disabled", "this server keeps no issues")
		return
	}
	rec := ctxRepo(r)
	canWrite := authz.CanWrite(ctxUser(r), rec)
	qv := r.URL.Query()
	q := issues.ListQuery{State: connect.StateOpen, Source: qv.Get("source"), Cursor: qv.Get("cursor"), CanWrite: canWrite,
		Author: strings.TrimSpace(qv.Get("author")), Label: strings.TrimSpace(qv.Get("label"))}
	setAssignee := func(who string) {
		if strings.EqualFold(who, "none") {
			q.Assignee, q.Unassigned = "", true
		} else {
			q.Assignee, q.Unassigned = who, false
		}
	}
	if who := strings.TrimSpace(qv.Get("assignee")); who != "" {
		setAssignee(who)
	}
	switch st := qv.Get("state"); st {
	case "", "open":
	case "closed":
		q.State = connect.StateClosed
	case "all":
		q.State = ""
	default:
		writeErr(w, http.StatusBadRequest, "bad_request", "state is open, closed or all")
		return
	}
	if words := strings.TrimSpace(qv.Get("q")); words != "" {
		srcs, err := s.issues.VisibleSources(r.Context(), *rec, canWrite)
		if err != nil {
			writeInternalErr(r.Context(), w, "issues", err)
			return
		}
		m := issues.NewMap(srcs)
		var title []string
		for _, word := range strings.Fields(words) {
			if label, ok := strings.CutPrefix(word, "label:"); ok {
				q.Label = label
			} else if who, ok := strings.CutPrefix(word, "assignee:"); ok {
				setAssignee(who)
			} else if who, ok := strings.CutPrefix(word, "author:"); ok {
				q.Author = who
			} else if ref, err := m.Resolve(word); err == nil {
				q.Refs, q.OnlyRefs = append(q.Refs, ref), true
			} else {
				title = append(title, word)
			}
		}
		q.Title = strings.Join(title, " ")
	}
	page, err := s.issues.List(r.Context(), *rec, q)
	if err != nil {
		writeInternalErr(r.Context(), w, "issues", err)
		return
	}
	type sourceJSON struct {
		Tracker  string   `json:"tracker"`
		Source   string   `json:"source"`
		Prefixes []string `json:"prefixes"`
	}
	out := struct {
		Issues      []issueJSON         `json:"issues"`
		Next        string              `json:"next,omitempty"`
		Prev        string              `json:"prev,omitempty"`
		Counts      connect.IssueCounts `json:"counts"`
		Unavailable []string            `json:"unavailable,omitempty"`
		// Unassignable names the sources an assignee filter left out.
		Unassignable []string     `json:"unassignable,omitempty"`
		Sources      []sourceJSON `json:"sources"`
	}{Issues: []issueJSON{}, Next: page.Next, Prev: page.Prev, Counts: page.Counts, Unavailable: page.Unavailable,
		Unassignable: page.Unassignable, Sources: []sourceJSON{}}
	for _, it := range page.Items {
		out.Issues = append(out.Issues, s.issueOut(r.Context(), *rec, it.Source, it.Issue))
	}
	for _, src := range page.Sources {
		out.Sources = append(out.Sources, sourceJSON{Tracker: src.In.Kind, Source: src.Label(), Prefixes: issues.Prefixes(src.In)})
	}
	writeJSON(w, http.StatusOK, out)
}
