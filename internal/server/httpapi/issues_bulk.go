package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/issues"
)

// bulkMax caps the issues one bulk change names.
const bulkMax = 100

// issueBulkResult is one issue's outcome in a bulk change.
type issueBulkResult struct {
	Ref   string        `json:"ref"`
	OK    bool          `json:"ok"`
	Error *issueRefusal `json:"error,omitempty"`
}

// handleIssueBulk applies one change to many issues: POST /issues/bulk
// {refs, add_labels, remove_labels, add_assignees, remove_assignees,
// state, reason}, the list's triage bar. Write only. Labels and assignees
// change only on trackers edited here (GitStack's own); a state change on
// any tracker that takes one here. Each issue is changed on its own, so
// one refusal leaves the others changed; the answer says, per reference,
// whether it changed and why not.
func (s *Server) handleIssueBulk(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Refs            []string `json:"refs"`
		AddLabels       []string `json:"add_labels"`
		RemoveLabels    []string `json:"remove_labels"`
		AddAssignees    []string `json:"add_assignees"`
		RemoveAssignees []string `json:"remove_assignees"`
		State           string   `json:"state"`
		Reason          string   `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "malformed JSON body")
		return
	}
	if s.issues == nil {
		writeErr(w, http.StatusServiceUnavailable, "issues_disabled", "this server keeps no issues")
		return
	}
	tags := len(req.AddLabels)+len(req.RemoveLabels)+len(req.AddAssignees)+len(req.RemoveAssignees) > 0
	switch {
	case len(req.Refs) == 0:
		writeErr(w, http.StatusBadRequest, "bad_request", "name the issues to change (refs)")
		return
	case len(req.Refs) > bulkMax:
		writeErr(w, http.StatusBadRequest, "bad_request", "a bulk change names at most 100 issues")
		return
	case !tags && req.State == "":
		writeErr(w, http.StatusBadRequest, "bad_request", "nothing to change")
		return
	case req.State == "closed" && req.Reason == connect.ReasonDuplicate:
		writeErr(w, http.StatusBadRequest, "bad_request", "close duplicates one at a time")
		return
	}
	rec := ctxRepo(r)
	if !s.checkAssignees(w, r, rec, req.AddAssignees) {
		return
	}
	srcs, err := s.issues.VisibleSources(r.Context(), *rec, true)
	if err != nil {
		writeInternalErr(r.Context(), w, "issues", err)
		return
	}
	m := issues.NewMap(srcs)
	// Who a state change is made as, per tracker, first: a tracker that
	// posts elsewhere (GitHub) may need the viewer to sign in there, which
	// answers the whole request before anything changes.
	actors := map[string]connect.Actor{}
	if req.State != "" {
		for _, ref := range req.Refs {
			at, err := m.Resolve(strings.TrimSpace(ref))
			if err != nil {
				continue
			}
			if _, done := actors[at.IntegrationID]; done {
				continue
			}
			src, _ := m.Source(at.IntegrationID)
			actor, ok := s.writeActor(w, r, src)
			if !ok {
				return
			}
			actors[at.IntegrationID] = actor
		}
	}
	out := struct {
		Results []issueBulkResult `json:"results"`
		Changed int               `json:"changed"`
	}{Results: []issueBulkResult{}}
	for _, ref := range req.Refs {
		ref = strings.TrimSpace(ref)
		res := issueBulkResult{Ref: ref, Error: s.bulkChange(r, m, ref, req.AddLabels, req.RemoveLabels, req.AddAssignees, req.RemoveAssignees, req.State, req.Reason, actors)}
		if res.Error == nil {
			res.OK = true
			out.Changed++
		}
		out.Results = append(out.Results, res)
	}
	writeJSON(w, http.StatusOK, out)
}

// bulkChange applies one bulk change to the issue ref names, answering
// its refusal.
func (s *Server) bulkChange(r *http.Request, m issues.Map, ref string, addLabels, removeLabels, addAssignees, removeAssignees []string,
	state, reason string, actors map[string]connect.Actor,
) *issueRefusal {
	at, err := m.Resolve(ref)
	if err != nil {
		return refuse(http.StatusNotFound, "issue_not_found", "no issue "+ref)
	}
	src, _ := m.Source(at.IntegrationID)
	pages, ok := src.Tracker.(connect.Pages)
	if !ok {
		return refuse(http.StatusConflict, "issue_elsewhere", src.Label()+" issues are not shown on GitStack")
	}
	if len(addLabels)+len(removeLabels)+len(addAssignees)+len(removeAssignees) > 0 {
		ed, ok := src.Tracker.(connect.Editor)
		if !ok {
			return refuse(http.StatusConflict, "issue_elsewhere", src.Label()+" issues are labeled and assigned on "+src.Label())
		}
		edit := connect.IssueEdit{AddLabels: addLabels, RemoveLabels: removeLabels, AddAssignees: addAssignees, RemoveAssignees: removeAssignees,
			LabelColors: s.labelColorsFor(r.Context(), *ctxRepo(r), src, addLabels)}
		if _, err := ed.Edit(r.Context(), src.In, at.Key, edit, s.issueActor(r)); err != nil {
			return trackerRefusal(err)
		}
	}
	if state != "" {
		return s.issueState(r, src, pages, at.Key, state, reason, "", actors[at.IntegrationID])
	}
	return nil
}
