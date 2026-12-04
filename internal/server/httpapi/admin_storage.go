package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/health"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// The storage core's admin surface (backs `gsadmin storage`;
// docs/operations/storage.md): the core's view of the truth. The
// git side does the work (gitserver.Storage); these handlers name repos
// the way the rest of the admin API does, by ns/name.

// WithStorage wires the storage core's operator view. Without it (a test
// server) the status reports the storage off and the other storage
// endpoints refuse.
func (s *Server) WithStorage(st gitserver.Storage) { s.storage = st }

// WithReviewDataProblem records the review data setting the server cannot
// use (reviewdatanode.Output.Problem): the server_health event raises
// config_error with it and the admin console shows it.
func (s *Server) WithReviewDataProblem(problem string) { s.reviewDataProblem = problem }

// WithReviewCatchupGauge sets how the server_health emitter counts the
// branches whose catch-up keeps failing (the review_catchup_failing
// alarm); nil, with no review database wired, leaves the count out of
// the event.
func (s *Server) WithReviewCatchupGauge(count func(ctx context.Context) (int, error)) {
	s.reviewCatchupFailing = count
}

// WithReviewRoundTrip sets how the server_health emitter times a round
// trip to the review data's Postgres (review_pg_rtt_ms); nil, with no
// review database wired, leaves it out of the event.
func (s *Server) WithReviewRoundTrip(rtt func(ctx context.Context) (time.Duration, error)) {
	s.reviewRoundTrip = rtt
}

// WithStorageCache sets how the health snapshot reads the storage core's
// repo caches (storagecore.Core.CacheHealth); nil without the core, which
// leaves the storage_cache_* properties out.
func (s *Server) WithStorageCache(read func() health.StorageCache) { s.storageCache = read }

// WithStorageBucket sets how the health snapshot reads this server's
// traffic to the core's bucket (storagecore.Core.BucketHealth); nil
// without the core, or a read that answers false (a bucket that keeps no
// count), leaves the storage_bucket_class_* and _bytes_* properties out.
func (s *Server) WithStorageBucket(read func() (health.StorageBucket, bool)) {
	s.storageBucket = read
}

// refuseStorageOff answers a storage endpoint on a server without the
// storage view.
func (s *Server) refuseStorageOff(w http.ResponseWriter) {
	writeErr(w, http.StatusConflict, "storage_off", "this server has no storage view")
}

// storageOffReport is the status of a server without the storage view.
func (s *Server) storageOffReport() gitserver.StorageReport {
	return gitserver.StorageReport{Mode: "off"}
}

// handleAdminStorageStatus serves GET /api/v1/admin/storage[?repo=ns/name]:
// the storage's state and every registered repo's, or one repo's.
func (s *Server) handleAdminStorageStatus(w http.ResponseWriter, r *http.Request) {
	if s.storage == nil {
		writeJSON(w, http.StatusOK, s.storageOffReport())
		return
	}
	repos, ok := s.storageRepos(r.Context(), w, r.URL.Query().Get("repo"))
	if !ok {
		return
	}
	rep, err := s.storage.StorageStatus(r.Context(), repos)
	if err != nil {
		writeInternalErr(r.Context(), w, "storage_status", err)
		return
	}
	if r.URL.Query().Get("repo") != "" {
		// One repo asked for: leave out the storage-only ones.
		rep.Repos = rep.Repos[:min(len(rep.Repos), len(repos))]
	}
	writeJSON(w, http.StatusOK, rep)
}

// storageRequest is the body of the storage write endpoints.
type storageRequest struct {
	// Repo is "ns/name"; "" is every registered repo (check only).
	Repo string `json:"repo"`
	// Full asks the check for a full git fsck.
	Full bool `json:"full"`
}

func (s *Server) storageBody(w http.ResponseWriter, r *http.Request) (storageRequest, bool) {
	var req storageRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return req, false
	}
	if s.storage == nil {
		s.refuseStorageOff(w)
		return req, false
	}
	return req, true
}

// handleAdminStorageCheck serves POST /api/v1/admin/storage/check
// {"repo":"ns/name","full":false}: checks one repo, or every registered
// one, now, and returns their status. A full check of every repo that finishes counts as the
// daily full check's run when it covered every repo the storage holds.
func (s *Server) handleAdminStorageCheck(w http.ResponseWriter, r *http.Request) {
	req, ok := s.storageBody(w, r)
	if !ok {
		return
	}
	repos, ok := s.storageRepos(r.Context(), w, req.Repo)
	if !ok {
		return
	}
	out := make([]gitserver.StorageRepo, 0, len(repos))
	for _, repo := range repos {
		st, err := s.storage.StorageCheck(r.Context(), repo, req.Full)
		if err != nil {
			writeInternalErr(r.Context(), w, "storage_check", err)
			return
		}
		out = append(out, st)
	}
	if req.Full && req.Repo == "" {
		if _, err := s.storage.StorageCheckedAll(r.Context(), repos); err != nil {
			writeInternalErr(r.Context(), w, "storage_check", err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"repos": out})
}

// handleAdminStorageMaintain serves POST /api/v1/admin/storage/maintain:
// runs the storage core's maintenance jobs once (compaction, the orphan
// sweep, the tombstone cleanup and the purge).
func (s *Server) handleAdminStorageMaintain(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.storageBody(w, r); !ok {
		return
	}
	if err := s.storage.StorageMaintain(r.Context()); err != nil {
		writeInternalErr(r.Context(), w, "storage_maintain", err)
		return
	}
	s.recordAudit(r.Context(), "storage.maintain", "storage", "core", nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// The delete pause switch (design: "Deletion safety", layer 5). Pausing
// and resuming are audited; resuming is what an operator does after a
// look at the pending deletions (GET .../pending-deletes), which
// `gsadmin storage resume-deletes` prints and asks about first.

// pauseRequest is the body of POST /api/v1/admin/storage/pause-deletes.
type pauseRequest struct {
	Reason string `json:"reason"`
}

// handleAdminStoragePauseDeletes serves POST
// /api/v1/admin/storage/pause-deletes {"reason": "..."}: pauses every
// deleting job, unless a pause stands, and returns the pause that stands.
func (s *Server) handleAdminStoragePauseDeletes(w http.ResponseWriter, r *http.Request) {
	var req pauseRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	req.Reason = strings.TrimSpace(req.Reason)
	if req.Reason == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "say why deletes are paused (reason)")
		return
	}
	if s.storage == nil {
		s.refuseStorageOff(w)
		return
	}
	p, err := s.storage.StoragePauseDeletes(r.Context(), actorHandle(r.Context()), req.Reason)
	if err != nil {
		writeInternalErr(r.Context(), w, "storage_pause_deletes", err)
		return
	}
	s.recordAudit(r.Context(), "storage.pause_deletes", "storage", "deletes", map[string]any{"reason": req.Reason, "paused_by": p.By})
	writeJSON(w, http.StatusOK, p)
}

// handleAdminStorageResumeDeletes serves POST
// /api/v1/admin/storage/resume-deletes: clears the pause and returns the
// one it cleared.
func (s *Server) handleAdminStorageResumeDeletes(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.storageBody(w, r); !ok {
		return
	}
	was, err := s.storage.StorageResumeDeletes(r.Context())
	if err != nil {
		writeInternalErr(r.Context(), w, "storage_resume_deletes", err)
		return
	}
	s.recordAudit(r.Context(), "storage.resume_deletes", "storage", "deletes",
		map[string]any{"was_paused": was.Paused, "was_paused_by": was.By, "reason": was.Reason})
	writeJSON(w, http.StatusOK, was)
}

// handleAdminStoragePendingDeletes serves GET
// /api/v1/admin/storage/pending-deletes: what the deleting jobs would
// delete now, deletes allowed.
func (s *Server) handleAdminStoragePendingDeletes(w http.ResponseWriter, r *http.Request) {
	if s.storage == nil {
		s.refuseStorageOff(w)
		return
	}
	p, err := s.storage.StoragePendingDeletes(r.Context())
	if err != nil {
		writeInternalErr(r.Context(), w, "storage_pending_deletes", err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// handleAdminStorageBind serves POST /api/v1/admin/storage/bind
// {"adopt": "<marker id>", "force": false}: links the bucket to the
// storage's database,
// the one-time step per environment that lets the deleting jobs run
// (design: "Deletion safety"). It writes whichever of the bucket's marker
// and the storage_binding row is missing. It refuses with 409
// binding_mismatch when both exist and disagree, and with 409
// marker_exists when the bucket has a marker the database has no record
// of (or one a copy of it, or a link from before database identities,
// left), unless adopt names that marker's id, and with 409
// bucket_not_empty a bucket with files and no marker, unless force.
// Audited as storage.bind, or storage.bind.adopt when it adopted a marker.
func (s *Server) handleAdminStorageBind(w http.ResponseWriter, r *http.Request) {
	var req gitserver.StorageBindRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if s.storage == nil {
		s.refuseStorageOff(w)
		return
	}
	req.Adopt = strings.TrimSpace(req.Adopt)
	b, err := s.storage.StorageBind(r.Context(), req)
	switch {
	case errors.Is(err, gitserver.ErrStorageBucketNotEmpty):
		writeErr(w, http.StatusConflict, "bucket_not_empty", err.Error()+
			". Check GITSTACK_OBJSTORE names this environment's own bucket; if it does, bind again with --force.")
		return
	case errors.Is(err, gitserver.ErrStorageBindConflict):
		writeErr(w, http.StatusConflict, "binding_mismatch", err.Error())
		return
	case errors.Is(err, gitserver.ErrStorageMarkerExists):
		writeErr(w, http.StatusConflict, "marker_exists", err.Error()+
			". If this database is meant to own the bucket, adopt the marker: gsadmin storage bind --adopt (it asks you to type the marker's id back), or --yes-adopt <id>. Otherwise point GITSTACK_DATABASE_URL and GITSTACK_OBJSTORE at this environment's own pair.")
		return
	case err != nil:
		writeInternalErr(r.Context(), w, "storage_bind", err)
		return
	}
	action := "storage.bind"
	if b.Adopted {
		action = "storage.bind.adopt"
	}
	s.recordAudit(r.Context(), action, "storage", "binding",
		map[string]any{"id": b.ID, "wrote_marker": b.WroteMarker, "created_row": b.CreatedRow, "adopted": b.Adopted,
			"identity": b.Identity, "force": req.Force})
	writeJSON(w, http.StatusOK, b)
}

// actorHandle is the signed-in user's handle, "" when none.
func actorHandle(ctx context.Context) string {
	if u, _ := ctx.Value(ctxKeyUser).(*users.User); u != nil {
		return u.Handle
	}
	return ""
}

// storageRepos resolves "ns/name" to its repo, or "" to every registered
// repo, writing the error response itself when it cannot.
func (s *Server) storageRepos(ctx context.Context, w http.ResponseWriter, qual string) ([]gitserver.RepoID, bool) {
	if qual == "" {
		rows := s.repos.List(ctx)
		out := make([]gitserver.RepoID, len(rows))
		for i, rec := range rows {
			out[i] = rec.RepoID()
		}
		return out, true
	}
	ns, name, ok := strings.Cut(qual, "/")
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad_request", "repo must be ns/name")
		return nil, false
	}
	rec, found := s.repos.Get(ctx, ns, name)
	if !found {
		writeErr(w, http.StatusNotFound, "repo_not_found", "no such repo")
		return nil, false
	}
	return []gitserver.RepoID{rec.RepoID()}, true
}
