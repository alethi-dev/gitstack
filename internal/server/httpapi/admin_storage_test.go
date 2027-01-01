package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/health"
)

// fakeStorage answers the storage operations and records what it was asked.
type fakeStorage struct {
	mu     sync.Mutex
	checks []string
	// checkedAll counts the full checks of every repo recorded.
	checkedAll int
	pause      gitserver.StoragePause
	// explained and histories are the read-only views' requests.
	explained []gitserver.StorageExplainRequest
	histories []gitserver.StorageHistoryRequest
	// slow makes explain time out.
	slow bool
	// bound is the binding id once bound; conflict makes a bind refuse;
	// marker is a marker the database has no row for, which only a bind
	// adopting it by its id gets past.
	bound    string
	conflict bool
	marker   string
	// nonEmpty is a bucket with files and no marker, which only a forced
	// bind links.
	nonEmpty bool
	// health is what StorageHealth reports.
	health health.Storage
}

func (f *fakeStorage) StorageStatus(_ context.Context, repos []gitserver.RepoID) (gitserver.StorageReport, error) {
	rep := gitserver.StorageReport{Mode: "core", Ready: true, Core: &gitserver.StorageCoreState{Holder: "h"}}
	for _, r := range repos {
		rep.Repos = append(rep.Repos, gitserver.StorageRepo{Repo: r, State: gitserver.StorageMatching})
	}
	// A repo only the storage holds, which a one-repo status leaves out.
	rep.Repos = append(rep.Repos, gitserver.StorageRepo{Repo: gitserver.RepoID{ID: "gone"}, State: gitserver.StorageDeleted})
	return rep, nil
}

func (f *fakeStorage) StorageHealth(context.Context) health.Storage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.health
}

func (f *fakeStorage) StorageCheck(_ context.Context, repo gitserver.RepoID, full bool) (gitserver.StorageRepo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	kind := "connectivity"
	if full {
		kind = "full"
	}
	f.checks = append(f.checks, repo.String()+" "+kind)
	return gitserver.StorageRepo{Repo: repo, State: gitserver.StorageMatching}, nil
}

func (f *fakeStorage) StorageCheckedAll(_ context.Context, checked []gitserver.RepoID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checkedAll++
	return len(checked) > 0, nil
}

func (f *fakeStorage) StorageMaintain(context.Context) error { return nil }

func (f *fakeStorage) StoragePauseDeletes(_ context.Context, by, reason string) (gitserver.StoragePause, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.pause.Paused {
		f.pause = gitserver.StoragePause{Paused: true, By: by, Reason: reason, At: time.Now()}
	}
	return f.pause, nil
}

func (f *fakeStorage) StorageResumeDeletes(context.Context) (gitserver.StoragePause, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	was := f.pause
	f.pause = gitserver.StoragePause{}
	return was, nil
}

func (f *fakeStorage) StoragePendingDeletes(context.Context) (gitserver.StoragePending, error) {
	return gitserver.StoragePending{Sweep: []string{"repos/x/packs/a.pack"}, Purge: map[string]int{"y": 2}, Files: 3}, nil
}

func (f *fakeStorage) StorageBind(_ context.Context, req gitserver.StorageBindRequest) (gitserver.StorageBinding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	adopt := req.Adopt
	if f.nonEmpty && !req.Force {
		return gitserver.StorageBinding{}, fmt.Errorf("%w: repos/ is not empty", gitserver.ErrStorageBucketNotEmpty)
	}
	if f.conflict {
		return gitserver.StorageBinding{}, fmt.Errorf("%w: marker a, database b", gitserver.ErrStorageBindConflict)
	}
	if f.marker != "" && f.bound == "" {
		if adopt != f.marker {
			return gitserver.StorageBinding{}, fmt.Errorf("%w: the bucket's marker says %s", gitserver.ErrStorageMarkerExists, f.marker)
		}
		f.bound = f.marker
		return gitserver.StorageBinding{ID: f.bound, CreatedRow: true, Adopted: true}, nil
	}
	if f.bound != "" {
		return gitserver.StorageBinding{ID: f.bound}, nil
	}
	f.bound = "id-1"
	return gitserver.StorageBinding{ID: f.bound, WroteMarker: true, CreatedRow: true}, nil
}

func decodeInto(t *testing.T, res *http.Response, out any) {
	t.Helper()
	defer res.Body.Close()
	if err := json.NewDecoder(res.Body).Decode(out); err != nil {
		t.Fatal(err)
	}
}

// With no storage view (a test server) the status says off and the
// writes refuse with storage_off.
func TestAdminStorageOff(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	var rep gitserver.StorageReport
	res := doAuthGET(t, ts, "/api/v1/admin/storage", adminToken)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", res.StatusCode)
	}
	decodeInto(t, res, &rep)
	if rep.Mode != "off" || len(rep.Repos) != 0 {
		t.Fatalf("off report: %+v", rep)
	}
	for _, p := range []string{"/api/v1/admin/storage/check", "/api/v1/admin/storage/maintain",
		"/api/v1/admin/storage/pause-deletes", "/api/v1/admin/storage/resume-deletes"} {
		res := doAuthPOST(t, ts, p, `{"repo":"acme/api","reason":"why"}`, adminToken)
		body := readJSON(t, res)
		if res.StatusCode != http.StatusConflict || !strings.Contains(fmt.Sprint(body), "storage_off") {
			t.Errorf("%s with no storage view = %d %v; want 409 storage_off", p, res.StatusCode, body)
		}
	}
}

// Repos are named by ns/name: the status lists every registered repo
// plus the storage-only ones, or the one asked for; check reaches the git
// side with the repo's id.
func TestAdminStorageOn(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	fake := &fakeStorage{}
	srv.WithStorage(fake)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	var rep gitserver.StorageReport
	decodeInto(t, doAuthGET(t, ts, "/api/v1/admin/storage", adminToken), &rep)
	if len(rep.Repos) != 2 || rep.Repos[0].Repo.String() != "acme/api" {
		t.Fatalf("status of all: %+v", rep)
	}
	decodeInto(t, doAuthGET(t, ts, "/api/v1/admin/storage?repo=acme/api", adminToken), &rep)
	if len(rep.Repos) != 1 || rep.Repos[0].Repo.ID == "" {
		t.Fatalf("status of one: %+v", rep)
	}
	if res := doAuthGET(t, ts, "/api/v1/admin/storage?repo=acme/nope", adminToken); res.StatusCode != http.StatusNotFound {
		t.Fatalf("status of an unknown repo = %d", res.StatusCode)
	}

	res := doAuthPOST(t, ts, "/api/v1/admin/storage/check", `{"full":true}`, adminToken)
	var checked struct {
		Repos []gitserver.StorageRepo `json:"repos"`
	}
	decodeInto(t, res, &checked)
	if len(checked.Repos) != 1 || len(fake.checks) != 1 || fake.checks[0] != "acme/api full" || fake.checkedAll != 1 {
		t.Fatalf("check of all: %+v, checks %v, recorded %d", checked, fake.checks, fake.checkedAll)
	}
	// Only a full check of every repo counts as the daily one's run.
	for _, body := range []string{`{}`, `{"repo":"acme/api","full":true}`} {
		decodeInto(t, doAuthPOST(t, ts, "/api/v1/admin/storage/check", body, adminToken), &checked)
	}
	if fake.checkedAll != 1 {
		t.Fatalf("a connectivity check or a one-repo check recorded the full check's run (%d)", fake.checkedAll)
	}
	if res := doAuthPOST(t, ts, "/api/v1/admin/storage/maintain", ``, adminToken); res.StatusCode != http.StatusOK {
		t.Fatalf("maintain = %d", res.StatusCode)
	}
}

// Every storage route refuses a signed-in user who is not a site admin,
// and an anonymous caller.
func TestAdminStorageRefusesNonAdmins(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	srv.WithStorage(&fakeStorage{})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	for _, rt := range []struct{ method, path string }{
		{"GET", "/api/v1/admin/storage"},
		{"POST", "/api/v1/admin/storage/check"},
		{"POST", "/api/v1/admin/storage/maintain"},
		{"POST", "/api/v1/admin/storage/pause-deletes"},
		{"POST", "/api/v1/admin/storage/resume-deletes"},
		{"GET", "/api/v1/admin/storage/pending-deletes"},
		{"POST", "/api/v1/admin/storage/bind"},
		{"GET", "/api/v1/admin/storage/explain?repo=acme/api"},
		{"GET", "/api/v1/admin/storage/doctor"},
		{"GET", "/api/v1/admin/storage/history?repo=acme/api"},
		{"GET", "/api/v1/admin/rewrites?repo=acme/api"},
		{"POST", "/api/v1/admin/rewrites/undo"},
		{"POST", "/api/v1/admin/rewrites/skip"},
		{"POST", "/api/v1/admin/rewrites/recover"},
	} {
		res := doAuthReq(t, ts, rt.method, rt.path, `{"repo":"acme/api"}`, bobToken)
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Errorf("%s %s as a non-admin = %d; want 403", rt.method, rt.path, res.StatusCode)
		}
		res = doAuthReq(t, ts, rt.method, rt.path, `{"repo":"acme/api"}`, "")
		res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized && res.StatusCode != http.StatusForbidden {
			t.Errorf("%s %s anonymous = %d; want 401 or 403", rt.method, rt.path, res.StatusCode)
		}
	}
}

// The pause: it needs a reason, names the admin who set it, and a second
// pause keeps the first; the pending deletions are listed; the resume
// returns what it cleared. Pause and resume are audited, and every one of
// these routes refuses non-admins (TestAdminStorageRefusesNonAdmins).
func TestAdminStoragePauseDeletes(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	fake := &fakeStorage{}
	srv.WithStorage(fake)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	if res := doAuthPOST(t, ts, "/api/v1/admin/storage/pause-deletes", `{"reason":"  "}`, adminToken); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("pause with no reason = %d", res.StatusCode)
	}
	var p gitserver.StoragePause
	decodeInto(t, doAuthPOST(t, ts, "/api/v1/admin/storage/pause-deletes", `{"reason":"restoring Postgres"}`, adminToken), &p)
	if !p.Paused || p.By != "root" || p.Reason != "restoring Postgres" {
		t.Fatalf("pause: %+v", p)
	}
	decodeInto(t, doAuthPOST(t, ts, "/api/v1/admin/storage/pause-deletes", `{"reason":"again"}`, adminToken), &p)
	if p.Reason != "restoring Postgres" {
		t.Fatalf("a second pause replaced the first: %+v", p)
	}
	var pending gitserver.StoragePending
	decodeInto(t, doAuthGET(t, ts, "/api/v1/admin/storage/pending-deletes", adminToken), &pending)
	if pending.Files != 3 || len(pending.Sweep) != 1 || pending.Purge["y"] != 2 {
		t.Fatalf("pending: %+v", pending)
	}
	var was gitserver.StoragePause
	decodeInto(t, doAuthPOST(t, ts, "/api/v1/admin/storage/resume-deletes", ``, adminToken), &was)
	if !was.Paused || was.Reason != "restoring Postgres" || fake.pause.Paused {
		t.Fatalf("resume: %+v, now %+v", was, fake.pause)
	}
	pauses := auditArgsFor(t, srv, "storage.pause_deletes")
	resumes := auditArgsFor(t, srv, "storage.resume_deletes")
	if len(pauses) != 2 || !strings.Contains(pauses[0], "restoring Postgres") || len(resumes) != 1 || !strings.Contains(resumes[0], `"was_paused":true`) {
		t.Fatalf("audit: pauses %v, resumes %v", pauses, resumes)
	}
}

// The bind links the pair once (a second bind is a no-op), refuses a
// conflict with 409 binding_mismatch, and is audited.
func TestAdminStorageBind(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	fake := &fakeStorage{}
	srv.WithStorage(fake)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	var b gitserver.StorageBinding
	decodeInto(t, doAuthPOST(t, ts, "/api/v1/admin/storage/bind", ``, adminToken), &b)
	if b.ID != "id-1" || !b.WroteMarker || !b.CreatedRow {
		t.Fatalf("bind: %+v", b)
	}
	var again gitserver.StorageBinding
	decodeInto(t, doAuthPOST(t, ts, "/api/v1/admin/storage/bind", ``, adminToken), &again)
	if again.ID != "id-1" || again.WroteMarker || again.CreatedRow {
		t.Fatalf("a second bind: %+v", again)
	}
	fake.mu.Lock()
	fake.conflict = true
	fake.mu.Unlock()
	res := doAuthPOST(t, ts, "/api/v1/admin/storage/bind", ``, adminToken)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusConflict || !strings.Contains(string(body), "binding_mismatch") {
		t.Fatalf("a conflicting bind = %d %s", res.StatusCode, body)
	}
	binds := auditArgsFor(t, srv, "storage.bind")
	if len(binds) != 2 || !strings.Contains(binds[0], `"wrote_marker":true`) {
		t.Fatalf("audit: %v", binds)
	}

	// A marker this database has no row for: refused with both ways out
	// named, until a bind adopts it by its id; that is audited apart.
	fake.mu.Lock()
	fake.conflict, fake.bound, fake.marker = false, "", "m-7"
	fake.mu.Unlock()
	for _, body := range []string{``, `{"adopt":"m-6"}`} {
		res := doAuthPOST(t, ts, "/api/v1/admin/storage/bind", body, adminToken)
		msg, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusConflict || !strings.Contains(string(msg), "marker_exists") || !strings.Contains(string(msg), "--adopt") {
			t.Fatalf("bind %q at a marker with no row = %d %s", body, res.StatusCode, msg)
		}
	}
	var adopted gitserver.StorageBinding
	decodeInto(t, doAuthPOST(t, ts, "/api/v1/admin/storage/bind", `{"adopt":"m-7"}`, adminToken), &adopted)
	if adopted.ID != "m-7" || !adopted.Adopted {
		t.Fatalf("adopting bind: %+v", adopted)
	}
	if adopts := auditArgsFor(t, srv, "storage.bind.adopt"); len(adopts) != 1 || !strings.Contains(adopts[0], `"id":"m-7"`) {
		t.Fatalf("adopt audit: %v", adopts)
	}
	if binds := auditArgsFor(t, srv, "storage.bind"); len(binds) != 2 {
		t.Fatalf("the adopt was audited as a plain bind: %v", binds)
	}

	// A bucket with files and no marker: refused until forced.
	fake.mu.Lock()
	fake.bound, fake.marker, fake.nonEmpty = "", "", true
	fake.mu.Unlock()
	res = doAuthPOST(t, ts, "/api/v1/admin/storage/bind", ``, adminToken)
	msg, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusConflict || !strings.Contains(string(msg), "bucket_not_empty") || !strings.Contains(string(msg), "--force") {
		t.Fatalf("bind into a bucket with files = %d %s", res.StatusCode, msg)
	}
	var forced gitserver.StorageBinding
	decodeInto(t, doAuthPOST(t, ts, "/api/v1/admin/storage/bind", `{"force":true}`, adminToken), &forced)
	if forced.ID == "" {
		t.Fatalf("forced bind: %+v", forced)
	}

	off, _ := newAdminStateSrv(t)
	ts2 := httptest.NewServer(off.Handler())
	t.Cleanup(ts2.Close)
	if res := doAuthPOST(t, ts2, "/api/v1/admin/storage/bind", ``, adminToken); res.StatusCode != http.StatusConflict {
		t.Fatalf("bind with the shadow off = %d", res.StatusCode)
	}
}
