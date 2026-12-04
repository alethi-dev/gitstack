package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/account/syncmeter"
	"github.com/alethi-dev/gitstack/internal/server/analytics"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// testClock is the injected clock for every sync-quota test. Time only moves
// when a test moves it, so nothing here sleeps or races the wall clock.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func newTestClock(s string) *testClock {
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return &testClock{t: ts}
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) set(s string) {
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = ts
}

// newSyncQuotaTestServer builds a plan-enforcing server owning one real bare
// repo at alice/demo, with a sync meter on an injected clock.
func newSyncQuotaTestServer(t *testing.T, clk *testClock) (*Server, *httptest.Server) {
	t.Helper()
	alice, admin := aliceUser(), adminUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, admin}, nil)
	if err := repotest.CreateWithOptions(srv.cfg.RepoRoot, "alice", "demo", repo.CreateOptions{Seed: true}); err != nil {
		t.Fatalf("create demo bare repo: %v", err)
	}
	if err := srv.repos.Create(context.Background(), registry.Repo{
		ID:        repotest.ID("alice", "demo"),
		Namespace: "alice", Name: "demo", OwnerULID: alice.ULID,
		CreatedAt: "t", Visibility: registry.VisibilityPrivate,
	}); err != nil {
		t.Fatalf("register demo repo: %v", err)
	}
	srv.cfg.PublicURL = "https://gitstack.example"
	enforcePlans(t, srv)
	srv.WithSyncMeter(syncmeter.NewWithClock(srv.sqlDB, clk.now))
	return srv, ts
}

// spend drives ns's meter to n PUSH operations for the meter's current month.
// Push, because that is the traffic the ceiling is published in; spendKind
// covers the mirror half where a test cares about the split.
func spend(t *testing.T, srv *Server, ns string, n int) {
	t.Helper()
	spendKind(t, srv, ns, syncmeter.KindPush, n)
}

// spendKind is spend for one explicit kind.
func spendKind(t *testing.T, srv *Server, ns string, kind syncmeter.Kind, n int) {
	t.Helper()
	if err := srv.syncMeter.Add(context.Background(), ns, kind, n); err != nil {
		t.Fatalf("seed sync usage: %v", err)
	}
}

// advertise issues the receive-pack (push) or upload-pack (fetch) capability
// advertisement as tok, returning status and body.
func advertise(t *testing.T, ts *httptest.Server, service, tok string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", ts.URL+"/alice/demo.git/info/refs?service="+service, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

// TestPushOverMonthlySyncQuotaIsThrottled is the headline enforcement claim.
func TestPushOverMonthlySyncQuotaIsThrottled(t *testing.T) {
	t.Parallel()
	clk := newTestClock("2026-07-10T12:00:00Z")
	srv, ts := newSyncQuotaTestServer(t, clk)
	spend(t, srv, "alice", plans.For(plans.TierFree).MonthlySyncOps)

	status, body := advertise(t, ts, "git-receive-pack", aliceToken)
	if status != http.StatusForbidden {
		t.Fatalf("status = %d; want 403. body=%s", status, body)
	}
	if !strings.Contains(body, "monthly sync-operation allowance") {
		t.Errorf("body = %q; want the sync-allowance message", body)
	}
	if !strings.Contains(body, "email dev@alethi.dev") {
		t.Errorf("body = %q; want the fair-use contact remedy", body)
	}
	if got := srv.syncMeter.ThrottledTotal(); got != 1 {
		t.Errorf("ThrottledTotal = %d, want 1", got)
	}
	// A refused push must not itself consume quota.
	if used, _ := srv.syncMeter.Used(context.Background(), "alice"); used != plans.For(plans.TierFree).MonthlySyncOps {
		t.Errorf("usage after a refused push = %d; a throttled op must not be metered", used)
	}
}

// TestReceivePackRPCOverSyncQuotaIsThrottled covers the client that reuses a
// connection and reaches the RPC without a fresh advertise.
func TestReceivePackRPCOverSyncQuotaIsThrottled(t *testing.T) {
	t.Parallel()
	clk := newTestClock("2026-07-10T12:00:00Z")
	srv, ts := newSyncQuotaTestServer(t, clk)
	spend(t, srv, "alice", plans.For(plans.TierFree).MonthlySyncOps)

	req, _ := http.NewRequest("POST", ts.URL+"/alice/demo.git/git-receive-pack", strings.NewReader(""))
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d; want 403. body=%s", res.StatusCode, body)
	}
	if !strings.Contains(string(body), "monthly sync-operation allowance") {
		t.Errorf("body = %q; want the sync-allowance message", body)
	}
}

// TestReadsAreNeverGatedBySyncQuota is the promise on /docs/limits that the
// cap throttles sync operations only. An over-quota namespace must still be
// cloneable and fetchable -- source is never held hostage.
func TestReadsAreNeverGatedBySyncQuota(t *testing.T) {
	t.Parallel()
	clk := newTestClock("2026-07-10T12:00:00Z")
	srv, ts := newSyncQuotaTestServer(t, clk)
	// Far past the ceiling, so this cannot pass by being marginally under.
	spend(t, srv, "alice", plans.For(plans.TierFree).MonthlySyncOps*10)

	status, body := advertise(t, ts, "git-upload-pack", aliceToken)
	if status != http.StatusOK {
		t.Fatalf("upload-pack advertise status = %d; want 200. reads must never be gated. body=%s", status, body)
	}
	if !strings.Contains(body, "git-upload-pack") {
		t.Errorf("upload-pack advertise body = %q; want a real capability advertisement", body)
	}
	if got := srv.syncMeter.ThrottledTotal(); got != 0 {
		t.Errorf("ThrottledTotal = %d; a read must never count as throttled", got)
	}
}

// TestSyncQuotaRollsOverWithTheMonthBucket pins reset-by-key: no sweeper runs,
// so an over-quota namespace must recover purely by the calendar moving.
func TestSyncQuotaRollsOverWithTheMonthBucket(t *testing.T) {
	t.Parallel()
	clk := newTestClock("2026-07-31T23:59:59Z")
	srv, ts := newSyncQuotaTestServer(t, clk)
	spend(t, srv, "alice", plans.For(plans.TierFree).MonthlySyncOps)

	if status, _ := advertise(t, ts, "git-receive-pack", aliceToken); status != http.StatusForbidden {
		t.Fatalf("July status = %d; want 403 (namespace is at its ceiling)", status)
	}

	// One second later it is a new month and a new bucket.
	clk.set("2026-08-01T00:00:00Z")
	status, body := advertise(t, ts, "git-receive-pack", aliceToken)
	if status != http.StatusOK {
		t.Fatalf("August status = %d; want 200 after the month bucket rolled. body=%s", status, body)
	}
}

// TestSiteAdminBypassesSyncQuota: staff are the universal bypass for every
// plan gate, exactly as they are for the read-only gate.
func TestSiteAdminBypassesSyncQuota(t *testing.T) {
	t.Parallel()
	clk := newTestClock("2026-07-10T12:00:00Z")
	srv, ts := newSyncQuotaTestServer(t, clk)
	spend(t, srv, "alice", plans.For(plans.TierFree).MonthlySyncOps*10)

	if status, body := advertise(t, ts, "git-receive-pack", adminToken); status != http.StatusOK {
		t.Fatalf("admin status = %d; want 200 (site admins bypass every plan gate). body=%s", status, body)
	}
}

// TestSyncQuotaInertWithoutPlanEnforce is the ships-false guarantee: with
// GITSTACK_PLAN_ENFORCE unset, an over-quota namespace behaves exactly as it
// did before this gate existed.
func TestSyncQuotaInertWithoutPlanEnforce(t *testing.T) {
	t.Parallel()
	clk := newTestClock("2026-07-10T12:00:00Z")
	srv, ts := newSyncQuotaTestServer(t, clk)
	srv.cfg.Plans.Enforce = false
	spend(t, srv, "alice", plans.For(plans.TierFree).MonthlySyncOps*10)

	if status, body := advertise(t, ts, "git-receive-pack", aliceToken); status != http.StatusOK {
		t.Fatalf("status = %d; want 200 with enforcement off. body=%s", status, body)
	}
	if got := srv.syncMeter.ThrottledTotal(); got != 0 {
		t.Errorf("ThrottledTotal = %d; nothing may be refused with enforcement off", got)
	}
}

// TestProGetsTheHigherSyncBudget: usage that blocks a Free namespace must not
// block the same namespace on Pro.
func TestProGetsTheHigherSyncBudget(t *testing.T) {
	t.Parallel()
	clk := newTestClock("2026-07-10T12:00:00Z")
	srv, ts := newSyncQuotaTestServer(t, clk)
	spend(t, srv, "alice", plans.For(plans.TierFree).MonthlySyncOps+1)

	if status, _ := advertise(t, ts, "git-receive-pack", aliceToken); status != http.StatusForbidden {
		t.Fatalf("free status = %d; want 403 above the free ceiling", status)
	}

	if err := srv.plans.Set(context.Background(), "alice", plans.TierPro); err != nil {
		t.Fatalf("set pro: %v", err)
	}
	if status, body := advertise(t, ts, "git-receive-pack", aliceToken); status != http.StatusOK {
		t.Fatalf("pro status = %d; want 200 well under the pro ceiling. body=%s", status, body)
	}

	// And Pro is a real ceiling, not "unlimited by another name".
	spend(t, srv, "alice", plans.For(plans.TierPro).MonthlySyncOps)
	if status, _ := advertise(t, ts, "git-receive-pack", aliceToken); status != http.StatusForbidden {
		t.Fatalf("pro status above its own ceiling = %d; want 403", status)
	}
}

// TestSyncQuotaIsPerNamespace: one namespace exhausting its allowance must not
// throttle another.
func TestSyncQuotaIsPerNamespace(t *testing.T) {
	t.Parallel()
	clk := newTestClock("2026-07-10T12:00:00Z")
	srv, ts := newSyncQuotaTestServer(t, clk)
	spend(t, srv, "bob", plans.For(plans.TierFree).MonthlySyncOps*10)

	if status, body := advertise(t, ts, "git-receive-pack", aliceToken); status != http.StatusOK {
		t.Fatalf("alice status = %d; want 200 (bob's usage is not alice's). body=%s", status, body)
	}
	used, err := srv.syncMeter.Used(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if used != 0 {
		t.Errorf("alice usage = %d; want 0, buckets are per namespace", used)
	}
}

// TestSyncQuotaFailsOpenOnStoreError: a metering read failure must never be
// the reason a namespace loses writes, matching NamespaceWritable's posture.
func TestSyncQuotaFailsOpenOnStoreError(t *testing.T) {
	t.Parallel()
	clk := newTestClock("2026-07-10T12:00:00Z")
	srv, ts := newSyncQuotaTestServer(t, clk)
	spend(t, srv, "alice", plans.For(plans.TierFree).MonthlySyncOps)
	if status, _ := advertise(t, ts, "git-receive-pack", aliceToken); status != http.StatusForbidden {
		t.Fatalf("precondition: want 403 while the store is readable")
	}

	// Closing the handle makes every subsequent meter read fail.
	if err := srv.sqlDB.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	if got := srv.syncQuotaExceeded(context.Background(), "alice"); got {
		t.Error("syncQuotaExceeded = true on a store error; the gate must fail OPEN")
	}
}

// TestSyncQuotaTripsOnTheCombinedKindSum pins the POLICY half of the kind
// split: recording pushes and mirror events in separate rows changed what the
// server can SEE, not what it charges. The ceiling still sums both, so a
// namespace whose month is mostly inbound GitHub traffic is throttled exactly
// as one that pushed the same number of times.
func TestSyncQuotaTripsOnTheCombinedKindSum(t *testing.T) {
	t.Parallel()
	clk := newTestClock("2026-07-10T12:00:00Z")
	srv, ts := newSyncQuotaTestServer(t, clk)
	ceiling := plans.For(plans.TierFree).MonthlySyncOps

	// Neither kind alone reaches the ceiling.
	spendKind(t, srv, "alice", syncmeter.KindPush, ceiling/2)
	spendKind(t, srv, "alice", syncmeter.KindMirror, ceiling/2-1)
	if status, body := advertise(t, ts, "git-receive-pack", aliceToken); status != http.StatusOK {
		t.Fatalf("status = %d; want 200, the combined sum is still under the ceiling. body=%s", status, body)
	}

	// One more of either kind crosses it.
	spendKind(t, srv, "alice", syncmeter.KindMirror, 1)
	if status, _ := advertise(t, ts, "git-receive-pack", aliceToken); status != http.StatusForbidden {
		t.Fatalf("status = %d; want 403 once push + mirror reach the ceiling", status)
	}

	// And the split is readable, which is the whole reason the column exists.
	if got, _ := srv.syncMeter.UsedByKind(context.Background(), "alice", syncmeter.KindPush); got != ceiling/2 {
		t.Errorf("push share = %d, want %d", got, ceiling/2)
	}
	if got, _ := srv.syncMeter.UsedByKind(context.Background(), "alice", syncmeter.KindMirror); got != ceiling/2 {
		t.Errorf("mirror share = %d, want %d", got, ceiling/2)
	}
}

// TestSyncQuotaRejectionEmitsAnalyticsEvent: an aggregate uint64 cannot answer
// WHICH namespaces hit the ceiling, and that is the question the enforce flip
// turns on. Mirrors the read-only gate's plan_readonly_rejection event.
func TestSyncQuotaRejectionEmitsAnalyticsEvent(t *testing.T) {
	t.Parallel()
	clk := newTestClock("2026-07-10T12:00:00Z")
	srv, ts := newSyncQuotaTestServer(t, clk)
	rec := captureAnalytics(t, srv)
	spend(t, srv, "alice", plans.For(plans.TierFree).MonthlySyncOps)

	if status, _ := advertise(t, ts, "git-receive-pack", aliceToken); status != http.StatusForbidden {
		t.Fatalf("precondition: want the push refused")
	}

	events := rec.flush(t)
	if len(events) != 1 {
		t.Fatalf("captured %d events, want exactly 1: %+v", len(events), events)
	}
	if events[0].name != "sync_quota_rejection" {
		t.Errorf("event = %q, want sync_quota_rejection", events[0].name)
	}
	// Distinct id is the pushing user's ULID, not the namespace handle,
	// whenever the request carries an authenticated user.
	alice, ok := srv.users.ByHandle(context.Background(), "alice")
	if !ok {
		t.Fatal("alice missing from the user store")
	}
	if events[0].distinctID != alice.ULID {
		t.Errorf("distinct id = %q, want alice's ULID %q", events[0].distinctID, alice.ULID)
	}
	if got := events[0].props["namespace_kind"]; got != "user" {
		t.Errorf("namespace_kind = %v, want user", got)
	}
}

// TestSyncQuotaRejectionEmitsOneEventPerAttempt: the advertise and the RPC
// re-check are mutually exclusive per push attempt (the git CLI aborts at the
// 403 advertise; a client that skips advertise hits only the RPC), so a client
// that does both must still produce one event per attempt, not two.
func TestSyncQuotaRejectionEmitsOneEventPerAttempt(t *testing.T) {
	t.Parallel()
	clk := newTestClock("2026-07-10T12:00:00Z")
	srv, ts := newSyncQuotaTestServer(t, clk)
	rec := captureAnalytics(t, srv)
	spend(t, srv, "alice", plans.For(plans.TierFree).MonthlySyncOps)

	if status, _ := advertise(t, ts, "git-receive-pack", aliceToken); status != http.StatusForbidden {
		t.Fatalf("advertise: want 403")
	}
	req, _ := http.NewRequest("POST", ts.URL+"/alice/demo.git/git-receive-pack", strings.NewReader(""))
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	io.Copy(io.Discard, res.Body) //nolint:errcheck
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("rpc: want 403, got %d", res.StatusCode)
	}

	events := rec.flush(t)
	// Two attempts here (one advertise, one RPC), because a test can do what a
	// real client does not. One event each is the claim: neither refusal site
	// double-counts its own attempt.
	if len(events) != 2 {
		t.Fatalf("captured %d events across two refused attempts, want 2: %+v", len(events), events)
	}
	for i, e := range events {
		if e.name != "sync_quota_rejection" {
			t.Errorf("event %d = %q, want sync_quota_rejection", i, e.name)
		}
	}
}

// capturedEvent is one PostHog event as it left the server.
type capturedEvent struct {
	name       string
	distinctID string
	props      map[string]any
}

// analyticsRecorder collects the batches the PostHog SDK posts.
type analyticsRecorder struct {
	mu     sync.Mutex
	events []capturedEvent
	client *analytics.Client
}

// captureAnalytics points srv's analytics client at a local recorder, so a
// test can assert on the product events a refusal emits. The SDK batches, so
// events only arrive after flush.
func captureAnalytics(t *testing.T, srv *Server) *analyticsRecorder {
	t.Helper()
	rec := &analyticsRecorder{}
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Batch []struct {
				Event      string         `json:"event"`
				DistinctID string         `json:"distinct_id"`
				Properties map[string]any `json:"properties"`
			} `json:"batch"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode analytics batch: %v", err)
		}
		rec.mu.Lock()
		defer rec.mu.Unlock()
		for _, e := range body.Batch {
			rec.events = append(rec.events, capturedEvent{
				name: e.Event, distinctID: e.DistinctID, props: e.Properties,
			})
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(sink.Close)

	rec.client = analytics.New("phc_test", sink.URL)
	srv.analytics = rec.client
	return rec
}

// flush closes the SDK's queue (a synchronous final flush) and returns every
// event the server emitted since captureAnalytics.
func (a *analyticsRecorder) flush(t *testing.T) []capturedEvent {
	t.Helper()
	if err := a.client.Close(); err != nil {
		t.Fatalf("flush analytics: %v", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]capturedEvent(nil), a.events...)
}

// TestCollectHealthCarriesSyncCounters: the counters have to reach the
// server_health snapshot, since seeing the real usage distribution is the
// whole reason they ship before the enforce flip. The recorded count is
// carried SPLIT BY KIND as well as totalled, so a period dominated by inbound
// mirror traffic does not read as push traffic.
func TestCollectHealthCarriesSyncCounters(t *testing.T) {
	t.Parallel()
	clk := newTestClock("2026-07-10T12:00:00Z")
	srv, ts := newSyncQuotaTestServer(t, clk)
	ceiling := plans.For(plans.TierFree).MonthlySyncOps
	spendKind(t, srv, "alice", syncmeter.KindMirror, ceiling-4)
	spendKind(t, srv, "alice", syncmeter.KindPush, 4)
	if status, _ := advertise(t, ts, "git-receive-pack", aliceToken); status != http.StatusForbidden {
		t.Fatalf("precondition: want the push refused, got %d", status)
	}

	snap := srv.collectHealth(context.Background())
	if snap.SyncOpsRecordedTotal != uint64(ceiling) {
		t.Errorf("SyncOpsRecordedTotal = %d, want %d", snap.SyncOpsRecordedTotal, ceiling)
	}
	if snap.SyncOpsRecordedMirrorTotal != uint64(ceiling-4) {
		t.Errorf("SyncOpsRecordedMirrorTotal = %d, want %d", snap.SyncOpsRecordedMirrorTotal, ceiling-4)
	}
	if snap.SyncOpsRecordedPushTotal != 4 {
		t.Errorf("SyncOpsRecordedPushTotal = %d, want 4", snap.SyncOpsRecordedPushTotal)
	}
	if snap.SyncOpsThrottledTotal != 1 {
		t.Errorf("SyncOpsThrottledTotal = %d, want 1", snap.SyncOpsThrottledTotal)
	}
}

// TestCollectHealthPushShareIsZeroInProduction pins the caveat the doc comment
// on health_collect.go states: this node meters mirror events only, because
// pushes are metered on the pre-receive hook socket node, which emits no
// server_health. A non-zero push figure from a real deploy would mean a push
// meter had crept back onto the HTTP node.
func TestCollectHealthPushShareIsZeroInProduction(t *testing.T) {
	t.Parallel()
	clk := newTestClock("2026-07-10T12:00:00Z")
	srv, _ := newSyncQuotaTestServer(t, clk)
	srv.recordSyncOps(context.Background(), "alice", syncmeter.KindMirror, 1)

	snap := srv.collectHealth(context.Background())
	if snap.SyncOpsRecordedMirrorTotal != 1 {
		t.Errorf("SyncOpsRecordedMirrorTotal = %d, want 1", snap.SyncOpsRecordedMirrorTotal)
	}
	if snap.SyncOpsRecordedPushTotal != 0 {
		t.Errorf("SyncOpsRecordedPushTotal = %d, want 0; this node must not meter pushes",
			snap.SyncOpsRecordedPushTotal)
	}
}
