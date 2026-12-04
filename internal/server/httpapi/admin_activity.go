package httpapi

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/activity"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// handleAdminActivityBackfill serves POST /api/v1/admin/activity/backfill
// ({"before":"YYYY-MM-DD","user":"<handle>"}; user "" rebuilds everyone):
// it rebuilds the contribution chart's rows for days strictly before the
// cutoff from every repo's review history (activity.HistoryEvents) and
// replaces them, leaving the live writers' days alone. Rerunning with the
// same cutoff writes the same rows. A repo whose history cannot be read
// fails the whole run rather than wiping that repo's days.
func (s *Server) handleAdminActivityBackfill(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req struct {
		Before string `json:"before"`
		User   string `json:"user"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
		return
	}
	before, ok := activity.ParseDate(req.Before)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "before must be YYYY-MM-DD")
		return
	}
	if s.activity == nil {
		writeErr(w, http.StatusServiceUnavailable, "no_activity", "the contribution chart is not configured")
		return
	}
	var targets []string
	if req.User != "" {
		u, found := s.users.ByHandle(ctx, req.User)
		if !found {
			writeErr(w, http.StatusNotFound, "user_not_found", "no such user")
			return
		}
		targets = []string{u.ULID}
	} else {
		all, err := s.users.All(ctx)
		if err != nil {
			writeInternalErr(r.Context(), w, "list_users", err)
			return
		}
		for _, u := range all {
			targets = append(targets, u.ULID)
		}
	}
	repos := s.repos.List(ctx)
	if len(repos) == 0 {
		// List reads a failure as no repos; rebuilding from nothing would
		// wipe every day before the cutoff.
		writeErr(w, http.StatusConflict, "no_repos", "the registry listed no repos; nothing rebuilt")
		return
	}
	sort.Slice(repos, func(i, j int) bool { return repos[i].ID < repos[j].ID })
	var events []activity.Event
	for _, rec := range repos {
		recs, err := s.reviews.ListReviews(ctx, rec.RepoID(), store.Filter{})
		if err != nil {
			writeInternalErr(r.Context(), w, "list_reviews "+rec.QualifiedName(), err)
			return
		}
		reviews := make([]store.Review, len(recs))
		ids := make([]string, len(recs))
		for i, rr := range recs {
			reviews[i], ids[i] = rr.Review, rr.Review.ReviewID
		}
		approvals, err := s.reviews.Approvals(ctx, rec.RepoID(), ids)
		if err != nil {
			writeInternalErr(r.Context(), w, "approvals "+rec.QualifiedName(), err)
			return
		}
		events = append(events, activity.HistoryEvents(rec.ID, reviews, approvals)...)
	}
	res, err := s.activity.Rebuild(ctx, targets, before, events)
	if err != nil {
		writeInternalErr(r.Context(), w, "rebuild", err)
		return
	}
	target := req.User
	if target == "" {
		target = "*"
	}
	s.recordAudit(ctx, "activity.backfill", "user", target, map[string]any{"before": before.String(), "users": res.Users, "rows": res.Rows})
	writeJSON(w, http.StatusOK, map[string]any{"before": before.String(), "users": res.Users, "rows": res.Rows, "repos": len(repos)})
}

// handleAdminActivityCommits serves POST /api/v1/admin/activity/commits
// ({"repo":"<ns>/<name>","rebuild":true}; repo "" indexes every repo): it
// runs the contribution chart's commit index over the repos now, one at a
// time. Without rebuild each repo catches up from its stored tip (a repo
// never indexed walks its whole history), so a rerun changes nothing;
// rebuild walks each whole history again and replaces the repo's counts,
// as a change to a user's email, verified emails, GitHub link or time zone calls for. A
// repo that fails stops the run; the repos before it stay indexed.
func (s *Server) handleAdminActivityCommits(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req struct {
		Repo    string `json:"repo"`
		Rebuild bool   `json:"rebuild"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
		return
	}
	if s.commitIndex == nil {
		writeErr(w, http.StatusServiceUnavailable, "no_activity", "the contribution chart is not configured")
		return
	}
	var targets []activity.CommitTarget
	if req.Repo != "" {
		ns, name, ok := strings.Cut(req.Repo, "/")
		rec, found := s.repos.Get(ctx, ns, name)
		if !ok || !found {
			writeErr(w, http.StatusNotFound, "repo_not_found", "no such repo")
			return
		}
		targets = []activity.CommitTarget{commitTarget(rec)}
	} else {
		targets = s.commitTargets(ctx)
		sort.Slice(targets, func(i, j int) bool { return targets[i].Repo.ID < targets[j].Repo.ID })
	}
	var out struct {
		Repos   int `json:"repos"`
		Rebuilt int `json:"rebuilt"`
		Commits int `json:"commits"`
		Matched int `json:"matched"`
		Rows    int `json:"rows"`
	}
	for _, t := range targets {
		res, err := s.commitIndex.Index(ctx, t, req.Rebuild)
		if err != nil {
			writeInternalErr(r.Context(), w, "index "+t.Repo.String(), err)
			return
		}
		out.Repos++
		if res.Rebuilt {
			out.Rebuilt++
		}
		out.Commits += res.Commits
		out.Matched += res.Matched
		out.Rows += res.Rows
	}
	target := req.Repo
	if target == "" {
		target = "*"
	}
	s.recordAudit(ctx, "activity.commits", "repo", target, map[string]any{
		"rebuild": req.Rebuild, "repos": out.Repos, "rebuilt": out.Rebuilt, "commits": out.Commits, "matched": out.Matched,
	})
	writeJSON(w, http.StatusOK, out)
}
