package httpapi

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// The storage core's debugging views (backs `gsadmin storage
// explain / doctor / history` and the admin console's /admin/storage
// pages). All three are GETs that change nothing: the git side only
// reads (gitserver.StorageInspector), and these handlers write no audit
// row.

// writeStorageViewErr answers a view that ran out of time 504 timed_out,
// and any other failure as an internal error.
func writeStorageViewErr(ctx context.Context, w http.ResponseWriter, code string, err error) {
	if errors.Is(err, gitserver.ErrStorageTimedOut) {
		writeErr(w, http.StatusGatewayTimeout, "timed_out", err.Error())
		return
	}
	writeInternalErr(ctx, w, code, err)
}

// storageInspector is the storage view's read-only half, or nil on a
// server without the view.
func (s *Server) storageInspector() gitserver.StorageInspector {
	in, _ := s.storage.(gitserver.StorageInspector)
	return in
}

// handleAdminStorageExplain serves GET
// /api/v1/admin/storage/explain?repo=ns/name[&verbose=1]: one
// repo explained, with every problem and its fix.
func (s *Server) handleAdminStorageExplain(w http.ResponseWriter, r *http.Request) {
	in := s.storageInspector()
	if in == nil {
		s.refuseStorageOff(w)
		return
	}
	q := r.URL.Query()
	if q.Get("repo") == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "name a repo to explain (repo=ns/name)")
		return
	}
	repos, ok := s.storageRepos(r.Context(), w, q.Get("repo"))
	if !ok {
		return
	}
	verbose := q.Get("verbose") == "1" || q.Get("verbose") == "true"
	e, err := in.StorageExplain(r.Context(), repos[0], gitserver.StorageExplainRequest{Verbose: verbose})
	if err != nil {
		writeStorageViewErr(r.Context(), w, "storage_explain", err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

// AdminStorageReport is the storage's status of every registered repo,
// for the admin console's /admin/storage page; Mode "off" on a server
// without the storage view.
func (s *Server) AdminStorageReport(ctx context.Context) (*gitserver.StorageReport, error) {
	if s.storage == nil {
		off := s.storageOffReport()
		return &off, nil
	}
	rows := s.repos.List(ctx)
	repos := make([]gitserver.RepoID, len(rows))
	for i, rec := range rows {
		repos[i] = rec.RepoID()
	}
	rep, err := s.storage.StorageStatus(ctx, repos)
	if err != nil {
		return nil, err
	}
	return &rep, nil
}

// AdminStorageExplain explains ns/name for the admin console's per-repo
// storage page. An unknown repo is adminstate.ErrRepoNotFound; on a
// server without the storage view it returns nil and no error.
func (s *Server) AdminStorageExplain(ctx context.Context, ns, name string, verbose bool) (*gitserver.StorageExplain, error) {
	in := s.storageInspector()
	if in == nil {
		return nil, nil
	}
	rec, found := s.repos.Get(ctx, ns, name)
	if !found {
		return nil, adminstate.ErrRepoNotFound
	}
	e, err := in.StorageExplain(ctx, rec.RepoID(), gitserver.StorageExplainRequest{Verbose: verbose})
	if err != nil {
		return nil, err
	}
	return &e, nil
}

// handleAdminStorageDoctor serves GET /api/v1/admin/storage/doctor: every
// invariant across every repo, with each problem and its fix.
func (s *Server) handleAdminStorageDoctor(w http.ResponseWriter, r *http.Request) {
	in := s.storageInspector()
	if in == nil {
		s.refuseStorageOff(w)
		return
	}
	repos, _ := s.storageRepos(r.Context(), w, "")
	d, err := in.StorageDoctor(r.Context(), repos)
	if err != nil {
		writeStorageViewErr(r.Context(), w, "storage_doctor", err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// handleAdminStorageHistory serves GET
// /api/v1/admin/storage/history?repo=ns/name[&since=...][&ref=...]: the
// repo's timeline of versions, plus the admin audit log's storage entries
// (pauses, resumes, copies asked for). since is RFC 3339 or a duration
// back from now ("24h").
func (s *Server) handleAdminStorageHistory(w http.ResponseWriter, r *http.Request) {
	in := s.storageInspector()
	if in == nil {
		s.refuseStorageOff(w)
		return
	}
	q := r.URL.Query()
	qual := q.Get("repo")
	if qual == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "name a repo (repo=ns/name)")
		return
	}
	since, err := parseSince(q.Get("since"), time.Now())
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "since must be RFC 3339 or a duration such as 24h")
		return
	}
	repos, ok := s.storageRepos(r.Context(), w, qual)
	if !ok {
		return
	}
	h, err := in.StorageHistory(r.Context(), repos[0], gitserver.StorageHistoryRequest{Since: since, Ref: q.Get("ref")})
	if err != nil {
		writeStorageViewErr(r.Context(), w, "storage_history", err)
		return
	}
	if q.Get("ref") == "" {
		h.Events = append(h.Events, s.storageAuditEvents(r.Context(), qual, since)...)
		slices.SortStableFunc(h.Events, func(a, b gitserver.StorageEvent) int { return b.At.Compare(a.At) })
		h.Notes = append(h.Notes, "Pauses and resumes, and copies asked for, come from the admin audit log.")
	}
	writeJSON(w, http.StatusOK, h)
}

// parseSince reads a since parameter: "" is no bound, else RFC 3339 or a
// duration back from now.
func parseSince(v string, now time.Time) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return time.Time{}, err
	}
	return now.Add(-d), nil
}

// storageAuditEvents lists the audit log's storage entries for the repo
// (copies asked for) and for the delete pause, newest first.
func (s *Server) storageAuditEvents(ctx context.Context, qual string, since time.Time) []gitserver.StorageEvent {
	q := s.adminQueries()
	if q == nil {
		return nil
	}
	var out []gitserver.StorageEvent
	for _, target := range []string{qual, "deletes"} {
		entries, err := adminstate.ListAudit(ctx, q, adminstate.AuditFilter{Target: target, Limit: 200})
		if err != nil {
			log.WarnContext(ctx, "storage history: read the audit log", "err", err)
			continue
		}
		for _, a := range entries {
			if !strings.HasPrefix(a.Action, "storage.") {
				continue
			}
			at, _ := time.Parse(time.RFC3339, a.CreatedAt)
			if !since.IsZero() && at.Before(since) {
				continue
			}
			kind := strings.TrimPrefix(a.Action, "storage.")
			switch kind {
			case "pause_deletes":
				kind = "pause"
			case "resume_deletes":
				kind = "resume"
			}
			detail := a.Action + " by " + a.Actor
			if a.Args != "" {
				detail += " " + a.Args
			}
			out = append(out, gitserver.StorageEvent{At: at, Kind: kind, Detail: detail, Source: "admin audit log"})
		}
	}
	return out
}
