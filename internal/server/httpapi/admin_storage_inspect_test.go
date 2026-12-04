package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// The fake's read-only half records what it was asked.

func (f *fakeStorage) StorageExplain(_ context.Context, repo gitserver.RepoID, req gitserver.StorageExplainRequest) (gitserver.StorageExplain, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.explained = append(f.explained, req)
	if f.slow {
		return gitserver.StorageExplain{}, fmt.Errorf("%w: explain stopped after 30s", gitserver.ErrStorageTimedOut)
	}
	e := gitserver.StorageExplain{Ready: true, Status: gitserver.StorageRepo{Repo: repo, State: gitserver.StorageMismatched}}
	e.Problems = []gitserver.StorageProblem{{Severity: gitserver.ProblemFail, Code: "refs_differ", Repo: repo, What: "1 refs differ", Fix: "gsadmin storage copy " + repo.String()}}
	if req.Verbose {
		e.Detail = &gitserver.StorageExplainDetail{Refs: []gitserver.StorageRefRow{{Name: "refs/heads/main", Version: 1}}}
	}
	return e, nil
}

func (f *fakeStorage) StorageDoctor(_ context.Context, repos []gitserver.RepoID) (gitserver.StorageDoctor, error) {
	d := gitserver.StorageDoctor{Mode: "shadow", Ready: true, Problems: []gitserver.StorageProblem{}}
	for _, r := range repos {
		d.Checks = append(d.Checks, gitserver.StorageDoctorCheck{Name: r.String(), OK: true})
	}
	return d, nil
}

func (f *fakeStorage) StorageHistory(_ context.Context, repo gitserver.RepoID, req gitserver.StorageHistoryRequest) (gitserver.StorageHistory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.histories = append(f.histories, req)
	return gitserver.StorageHistory{Repo: repo, Version: 3, Versions: []gitserver.StorageVersion{{Version: 3}}}, nil
}

// auditCount counts every admin_audit row.
func auditCount(t *testing.T, s *Server) int {
	t.Helper()
	var n int
	if err := s.sqlDB.QueryRow("SELECT count(*) FROM admin_audit").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// explain, doctor and history reach the git side's read-only views with
// the repo named by ns/name, pass their options through, and write no
// audit row: they change nothing.
func TestAdminStorageInspect(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	fake := &fakeStorage{}
	srv.WithStorage(fake)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	before := auditCount(t, srv)

	var e gitserver.StorageExplain
	decodeInto(t, doAuthGET(t, ts, "/api/v1/admin/storage/explain?repo=acme/api", adminToken), &e)
	if e.Status.Repo.String() != "acme/api" || e.Status.Repo.ID == "" || len(e.Problems) != 1 || e.Detail != nil {
		t.Fatalf("explain: %+v", e)
	}
	decodeInto(t, doAuthGET(t, ts, "/api/v1/admin/storage/explain?repo=acme/api&verbose=1", adminToken), &e)
	if e.Detail == nil || len(fake.explained) != 2 || !fake.explained[1].Verbose {
		t.Fatalf("explain -v: %+v, asked %+v", e, fake.explained)
	}
	for _, p := range []string{"/api/v1/admin/storage/explain", "/api/v1/admin/storage/history"} {
		if res := doAuthGET(t, ts, p, adminToken); res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s with no repo = %d; want 400", p, res.StatusCode)
		}
		if res := doAuthGET(t, ts, p+"?repo=acme/nope", adminToken); res.StatusCode != http.StatusNotFound {
			t.Errorf("%s of an unknown repo = %d; want 404", p, res.StatusCode)
		}
	}

	var d gitserver.StorageDoctor
	decodeInto(t, doAuthGET(t, ts, "/api/v1/admin/storage/doctor", adminToken), &d)
	if !d.Ready || len(d.Checks) != 1 || d.Checks[0].Name != "acme/api" {
		t.Fatalf("doctor: %+v", d)
	}

	var h gitserver.StorageHistory
	decodeInto(t, doAuthGET(t, ts, "/api/v1/admin/storage/history?repo=acme/api&since=24h&ref=main", adminToken), &h)
	if h.Version != 3 || len(fake.histories) != 1 || fake.histories[0].Ref != "main" {
		t.Fatalf("history: %+v, asked %+v", h, fake.histories)
	}
	if got := time.Since(fake.histories[0].Since); got < 23*time.Hour || got > 25*time.Hour {
		t.Fatalf("since=24h asked from %s ago", got)
	}
	fake.mu.Lock()
	fake.slow = true
	fake.mu.Unlock()
	res := doAuthGET(t, ts, "/api/v1/admin/storage/explain?repo=acme/api", adminToken)
	body := readJSON(t, res)
	if envelope, _ := body["error"].(map[string]any); res.StatusCode != http.StatusGatewayTimeout || envelope["code"] != "timed_out" {
		t.Fatalf("a timed-out explain = %d %v; want 504 timed_out", res.StatusCode, body)
	}
	if res := doAuthGET(t, ts, "/api/v1/admin/storage/history?repo=acme/api&since=yesterday", adminToken); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("a bad since = %d; want 400", res.StatusCode)
	}
	if after := auditCount(t, srv); after != before {
		t.Fatalf("the read-only views wrote %d audit rows", after-before)
	}
}

// With the shadow off, the read-only views refuse with storage_off.
func TestAdminStorageInspectOff(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	for _, p := range []string{"/api/v1/admin/storage/explain?repo=acme/api", "/api/v1/admin/storage/doctor", "/api/v1/admin/storage/history?repo=acme/api"} {
		res := doAuthGET(t, ts, p, adminToken)
		body := readJSON(t, res)
		envelope, _ := body["error"].(map[string]any)
		if res.StatusCode != http.StatusConflict || envelope["code"] != "storage_off" {
			t.Errorf("%s with the shadow off = %d %v; want 409 storage_off", p, res.StatusCode, body)
		}
	}
}

func TestParseSince(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"":                     {},
		"2h":                   now.Add(-2 * time.Hour),
		"2026-10-17T00:00:00Z": time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC),
	} {
		got, err := parseSince(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := parseSince("soon", now); err == nil {
		t.Error("parseSince(soon) did not fail")
	}
}
