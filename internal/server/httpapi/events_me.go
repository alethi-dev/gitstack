package httpapi

import (
	"net/http"

	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
)

// maxUserEventRepos bounds the repos one viewer's stream follows. The
// dashboard's own list has no bound, so a viewer in more repos than this
// hears only the first this many, in the dashboard's order, which puts the
// newest push first (hello says "capped"); each repo is one topic on the
// bus for as long as the page stays open.
const maxUserEventRepos = 100

// handleMeEvents serves GET /api/v1/me/events: one stream on the repo
// topics of every repo on the caller's dashboard (dashboardRepos), for the
// dashboard's live rows. The topics are the ones a repo's own stream offers
// as repo=1, so publishers send nothing new; each event arrives tagged with
// "repo:<ns>/<name>", the repo's name when the stream opened.
//
// A topic is keyed by the repo's id, so the stream never hears a repo
// created later under a name it follows. Who may hear what is checked when
// it opens and again every eventsRecheckEvery:
//
//   - at the open, a repo the caller cannot read (authz.CanRead) is left
//     out, whatever the dashboard's list says;
//   - every recheck reads the stream's repos afresh by id in one query
//     (registry.Store.ByIDs) and drops each topic whose repo is gone, has
//     another name now, or is one the caller can no longer read; a dropped
//     topic delivers nothing more, and the next open (a reconnect, or the
//     stream's lifetime) starts from the dashboard's list again;
//   - the stream ends once the caller's credential no longer signs in as
//     the same user (streamCaller), as a repo's stream does.
//
// Anonymous callers get no stream (requireAuth): the demo's dashboard is
// static.
func (s *Server) handleMeEvents(w http.ResponseWriter, r *http.Request) {
	if s.dashboardRepos == nil {
		writeErr(w, http.StatusNotFound, "not_found", "")
		return
	}
	u := ctxUser(r)
	recs := s.dashboardRepos(r.Context(), u)
	var topics []streamTopic
	seen := map[string]bool{}
	capped := false
	for i := range recs {
		rec := &recs[i]
		if rec.ID == "" || seen[rec.ID] || !authz.CanRead(u, rec) {
			continue
		}
		if len(topics) == maxUserEventRepos {
			capped = true
			break
		}
		seen[rec.ID] = true
		qual := rec.QualifiedName()
		topics = append(topics, streamTopic{bus: events.RepoTopic(rec.ID), wire: "repo:" + qual, repoID: rec.ID, repo: qual})
	}
	wire := make([]string, len(topics))
	for i, t := range topics {
		wire[i] = t.wire
	}
	s.serveEventStream(w, r, eventStream{
		topics: topics,
		hello:  map[string]any{"topics": wire, "capped": capped},
		recheck: func(topics []streamTopic) ([]streamTopic, bool) {
			return s.meStreamTopics(r, topics)
		},
	})
}

// meStreamTopics is handleMeEvents' recheck: the topics of a viewer's
// stream they may still hear, or false when the stream must end (the
// caller no longer signs in as the same user, or the repos could not be
// read, which the reconnect retries).
func (s *Server) meStreamTopics(r *http.Request, topics []streamTopic) ([]streamTopic, bool) {
	ctx := reqmemo.With(r.Context())
	u, ok := s.streamCaller(ctx, r)
	if !ok || u == nil {
		return nil, false
	}
	if len(topics) == 0 {
		return topics, true
	}
	ids := make([]string, len(topics))
	for i, t := range topics {
		ids[i] = t.repoID
	}
	recs, err := s.repos.ByIDs(ctx, ids)
	if err != nil {
		return nil, false
	}
	readable := make(map[string]string, len(recs))
	for i := range recs {
		if authz.CanRead(u, &recs[i]) {
			readable[recs[i].ID] = recs[i].QualifiedName()
		}
	}
	kept := topics[:0:0]
	for _, t := range topics {
		if name, ok := readable[t.repoID]; ok && name == t.repo {
			kept = append(kept, t)
		}
	}
	return kept, true
}
