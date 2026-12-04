package adminhealth

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var testNow = time.Date(2026, 9, 24, 15, 0, 0, 0, time.UTC)

// healthyStatus is a Status every check reads as OK; cases perturb one field.
func healthyStatus() *Status {
	return &Status{
		Users:             40,
		Repos:             12,
		DiskTotalBytes:    100 << 30,
		DiskFreeBytes:     38 << 30,
		DiskUsedPct:       62,
		GitActive:         2,
		ReconcileEnabled:  true,
		ReconcileLastRun:  testNow.Add(-4 * time.Minute),
		ReconcileDuration: 850 * time.Millisecond,
		GitHubRemaining:   4212,
		GitHubLimit:       5000,
		GitHubReset:       time.Date(2026, 9, 24, 16, 0, 0, 0, time.UTC),
	}
}

func checkByKey(t *testing.T, rep Report, key string) Check {
	t.Helper()
	for _, c := range rep.Checks {
		if c.Key == key {
			return c
		}
	}
	t.Fatalf("report has no %q check: %+v", key, rep.Checks)
	return Check{}
}

func hasCheck(rep Report, key string) bool {
	for _, c := range rep.Checks {
		if c.Key == key {
			return true
		}
	}
	return false
}

func TestStatusThresholds(t *testing.T) {
	tests := []struct {
		name   string
		key    string
		mutate func(s *Status)
		want   State
		value  string
	}{
		{"disk healthy", CheckStorage, func(s *Status) {}, OK, "38.0 GiB free"},
		{"a shared disk's percentage is not ours", CheckStorage, func(s *Status) { s.DiskUsedPct = 95 }, OK, "38.0 GiB free"},
		{"disk unread", CheckStorage, func(s *Status) { s.DiskTotalBytes, s.DiskFreeBytes = 0, 0 }, OK, "disk unread"},
		{"at twice the low-water mark", CheckStorage, func(s *Status) { s.DiskMinFreeBytes, s.DiskFreeBytes = 512<<20, 1<<30 }, OK, "1.0 GiB free"},
		{"under twice the low-water mark", CheckStorage, func(s *Status) { s.DiskMinFreeBytes, s.DiskFreeBytes = 512<<20, 1<<30-1 }, Fail, "1024.0 MiB free"},
		{"guard off fails under the floor", CheckStorage, func(s *Status) { s.DiskFreeBytes = 900 << 20 }, Fail, "900.0 MiB free"},
		{"read-only fails with room", CheckStorage, func(s *Status) { s.DiskReadOnly = true }, Fail, "38.0 GiB free"},
		{"caches have room to grow", CheckStorage, func(s *Status) { s.CacheBytes, s.CacheBudgetBytes = 350<<20, 3<<30 }, OK, "38.0 GiB free"},
		{"caches cannot grow to their budget", CheckStorage, func(s *Status) { s.CacheBytes, s.CacheBudgetBytes = 1<<30, 40<<30 }, Warn, "38.0 GiB free"},
		{"caches at their budget", CheckStorage, func(s *Status) { s.CacheBytes, s.CacheBudgetBytes = 3<<30, 3<<30 }, OK, "38.0 GiB free"},
		{"caches well past their budget", CheckStorage, func(s *Status) { s.CacheBytes, s.CacheBudgetBytes = 4<<30, 3<<30 }, Warn, "38.0 GiB free"},
		{"a full disk outranks the caches", CheckStorage, func(s *Status) { s.DiskFreeBytes, s.CacheBytes, s.CacheBudgetBytes = 512<<20, 4<<30, 3<<30 }, Fail, "512.0 MiB free"},

		{"git idle", CheckGit, func(s *Status) {}, OK, "2 active"},
		{"git queued", CheckGit, func(s *Status) { s.GitQueued = 1 }, Warn, "2 active"},

		{"queues empty", CheckQueues, func(s *Status) {}, OK, "0 pending"},
		{"webhook under warn", CheckQueues, func(s *Status) { s.WebhookQueueDepth = 24; s.MirrorQueueDepth = 24 }, OK, "48 pending"},
		{"webhook at warn", CheckQueues, func(s *Status) { s.WebhookQueueDepth = 25 }, Warn, "25 pending"},
		{"mirror at fail", CheckQueues, func(s *Status) { s.MirrorQueueDepth = 100 }, Fail, "100 pending"},
		{"worst queue wins", CheckQueues, func(s *Status) { s.WebhookQueueDepth = 30; s.MirrorQueueDepth = 120 }, Fail, "150 pending"},

		{"github healthy", CheckGitHub, func(s *Status) {}, OK, "4,212 left"},
		{"github at 20% is ok", CheckGitHub, func(s *Status) { s.GitHubRemaining = 1000 }, OK, "1,000 left"},
		{"github under 20%", CheckGitHub, func(s *Status) { s.GitHubRemaining = 999 }, Warn, "999 left"},
		{"github under 5%", CheckGitHub, func(s *Status) { s.GitHubRemaining = 249 }, Fail, "249 left"},
		{"github unknown", CheckGitHub, func(s *Status) { s.GitHubRemaining = -1; s.GitHubLimit = 0 }, OK, "unknown"},

		{"reconcile recent", CheckReconcile, func(s *Status) {}, OK, "4m ago"},
		{"reconcile errors", CheckReconcile, func(s *Status) { s.ReconcileErrors = 2 }, Warn, "4m ago"},
		{"reconcile stale", CheckReconcile, func(s *Status) { s.ReconcileLastRun = testNow.Add(-31 * time.Minute) }, Warn, "31m ago"},
		{"reconcile very stale", CheckReconcile, func(s *Status) { s.ReconcileLastRun = testNow.Add(-61 * time.Minute) }, Fail, "1h ago"},
		{"reconcile never ran", CheckReconcile, func(s *Status) { s.ReconcileLastRun = time.Time{} }, Fail, "never"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := healthyStatus()
			tt.mutate(s)
			rep := Rollup(Facts{Process: Process{Uptime: time.Hour}, Status: s}, testNow)
			c := checkByKey(t, rep, tt.key)
			if c.State != tt.want {
				t.Errorf("state = %v; want %v (check %+v)", c.State, tt.want, c)
			}
			if c.Value != tt.value {
				t.Errorf("value = %q; want %q", c.Value, tt.value)
			}
			if (c.State == OK) != (c.Attention == "") {
				t.Errorf("attention = %q; want a sentence exactly when not OK", c.Attention)
			}
		})
	}
}

func TestReconcileNeverRanWithinStartupGraceIsOK(t *testing.T) {
	s := healthyStatus()
	s.ReconcileLastRun = time.Time{}
	rep := Rollup(Facts{Process: Process{Uptime: time.Minute}, Status: s}, testNow)
	if c := checkByKey(t, rep, CheckReconcile); c.State != OK || c.Value != "pending" {
		t.Errorf("reconcile = %+v; want OK pending inside the startup grace", c)
	}
}

func TestReconcileOmittedWhenInboundUnwired(t *testing.T) {
	s := healthyStatus()
	s.ReconcileEnabled = false
	s.ReconcileLastRun = time.Time{}
	rep := Rollup(Facts{Process: Process{Uptime: 24 * time.Hour}, Status: s}, testNow)
	if hasCheck(rep, CheckReconcile) {
		t.Errorf("reconcile check present with GitHub inbound unwired: %+v", rep.Checks)
	}
}

func TestBillingThresholds(t *testing.T) {
	tests := []struct {
		name      string
		billing   Billing
		want      State
		value     string
		attention string
	}{
		{"none past due", Billing{Paying: 3}, OK, "0 past due", ""},
		{
			"one past due",
			Billing{Paying: 3, PastDue: []PastDue{{Namespace: "acme-co", GraceEnds: time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)}}},
			Warn, "1 past due",
			"acme-co is past due. Its grace period ends Oct 2, then the namespace goes read-only.",
		},
		{
			"several past due",
			Billing{Paying: 3, PastDue: []PastDue{
				{Namespace: "acme-co", GraceEnds: time.Date(2027, 1, 5, 0, 0, 0, 0, time.UTC)},
				{Namespace: "beta", GraceEnds: time.Date(2027, 1, 9, 0, 0, 0, 0, time.UTC)},
				{Namespace: "gamma", GraceEnds: time.Date(2027, 1, 12, 0, 0, 0, 0, time.UTC)},
			}},
			Warn, "3 past due",
			"acme-co and 2 more are past due. acme-co's grace period ends Jan 5, 2027, then the namespace goes read-only.",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := tt.billing
			rep := Rollup(Facts{Billing: &b}, testNow)
			c := checkByKey(t, rep, CheckBilling)
			if c.State != tt.want || c.Value != tt.value || c.Attention != tt.attention {
				t.Errorf("billing = %+v; want state %v value %q attention %q", c, tt.want, tt.value, tt.attention)
			}
			if tt.want != OK && c.Href != "/acme-co" {
				t.Errorf("billing href = %q; want the first past-due namespace", c.Href)
			}
		})
	}
}

func TestSignupThresholds(t *testing.T) {
	tests := []struct {
		name   string
		signup Signup
		want   State
		detail string
	}{
		{"no cap", Signup{Mode: "open", Users: 900}, OK, "no cap"},
		{"under 90%", Signup{Mode: "open", Users: 44, Cap: 50}, OK, "44 of 50 cap"},
		{"at 90%", Signup{Mode: "open", Users: 45, Cap: 50}, Warn, "45 of 50 cap"},
		{"at cap", Signup{Mode: "allowlist", Users: 50, Cap: 50}, Warn, "50 of 50 cap"},
		{"count unknown", Signup{Mode: "closed", Users: -1, Cap: 50}, OK, "cap 50"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sg := tt.signup
			rep := Rollup(Facts{Signup: &sg}, testNow)
			c := checkByKey(t, rep, CheckSignups)
			if c.State != tt.want || c.Detail != tt.detail || c.Value != sg.Mode {
				t.Errorf("signups = %+v; want state %v detail %q value %q", c, tt.want, tt.detail, sg.Mode)
			}
		})
	}
}

// TestSignupUsesStatusCountWhenGateCounterUnwired pins the fallback: an
// unavailable gate counter (-1) reads the status report's user count.
func TestSignupUsesStatusCountWhenGateCounterUnwired(t *testing.T) {
	s := healthyStatus()
	s.Users = 48
	rep := Rollup(Facts{Status: s, Signup: &Signup{Mode: "open", Users: -1, Cap: 50}}, testNow)
	if c := checkByKey(t, rep, CheckSignups); c.State != Warn || c.Detail != "48 of 50 cap" {
		t.Errorf("signups = %+v; want WARN from the status count", c)
	}
}

func TestRollupOmitsUnreadableReports(t *testing.T) {
	rep := Rollup(Facts{Process: Process{Revision: "abc123def456", Uptime: 76 * time.Hour, Goroutines: 42}}, testNow)
	if len(rep.Checks) != 1 || rep.Checks[0].Key != CheckServer {
		t.Fatalf("checks = %+v; want only the server check with every report missing", rep.Checks)
	}
	c := rep.Checks[0]
	if c.State != OK || c.Value != "up 3d 4h" || c.Detail != "rev abc123def456, 42 goroutines" {
		t.Errorf("server check = %+v", c)
	}
	if rep.Overall != OK || rep.Healthy() != 1 || rep.Headline() != "All systems normal" {
		t.Errorf("overall = %v healthy = %d headline = %q", rep.Overall, rep.Healthy(), rep.Headline())
	}
}

func TestRollupAllChecksHealthy(t *testing.T) {
	rep := Rollup(Facts{
		Process: Process{Uptime: time.Hour},
		Status:  healthyStatus(),
		Billing: &Billing{Paying: 2},
		Signup:  &Signup{Mode: "open", Users: 40},
	}, testNow)
	if len(rep.Checks) != 8 || rep.Healthy() != 8 || rep.Overall != OK {
		t.Fatalf("checks = %d healthy = %d overall = %v; want 8/8 OK", len(rep.Checks), rep.Healthy(), rep.Overall)
	}
	if got := rep.Attention(); len(got) != 0 {
		t.Errorf("attention = %+v; want none", got)
	}
}

// TestRollupOverallAndAttentionOrder pins that the overall state is the
// worst check and that FAIL items lead the attention list.
func TestRollupOverallAndAttentionOrder(t *testing.T) {
	s := healthyStatus()
	s.GitQueued = 3          // WARN, earlier in check order
	s.MirrorQueueDepth = 140 // FAIL, later in check order
	s.GitHubRemaining = 900  // WARN
	rep := Rollup(Facts{Process: Process{Uptime: time.Hour}, Status: s}, testNow)
	if rep.Overall != Fail {
		t.Errorf("overall = %v; want FAIL", rep.Overall)
	}
	att := rep.Attention()
	if len(att) != 3 || att[0].Key != CheckQueues || att[1].Key != CheckGit || att[2].Key != CheckGitHub {
		t.Fatalf("attention order = %+v; want queues (FAIL) then git, github", att)
	}
	if rep.Headline() != "3 things need a look" {
		t.Errorf("headline = %q", rep.Headline())
	}
	if !strings.Contains(att[0].Attention, "mirror queue") {
		t.Errorf("queues attention = %q; want it to name the mirror queue", att[0].Attention)
	}
}

func TestHeadlineSingular(t *testing.T) {
	s := healthyStatus()
	s.GitQueued = 1
	rep := Rollup(Facts{Status: s}, testNow)
	if got := rep.Headline(); got != "1 thing needs a look" {
		t.Errorf("headline = %q", got)
	}
}

// A read never loads: before the first load it is the roll-up of no facts,
// a fresh snapshot is returned as it is, and a missing or stale one starts
// one refresh in the background, however many reads see it, and the reads
// meanwhile return what there is.
func TestCacheGetRefreshesInTheBackground(t *testing.T) {
	var loads atomic.Int32
	release := make(chan struct{})
	c := NewCache(func(ctx context.Context) Facts {
		n := loads.Add(1)
		if n == 2 {
			<-release // the background refresh hangs until released
		}
		return Facts{Process: Process{Goroutines: int(n)}}
	})
	var mu sync.Mutex
	clock := testNow
	c.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clock
	}
	ended := make(chan struct{}, 4)
	c.refreshed = func() { ended <- struct{}{} }
	ctx := context.Background()

	if got := c.Get(ctx); len(got.Report.Checks) != 1 || got.Facts.Status != nil {
		t.Fatalf("Get before any load = %+v; want the empty roll-up", got)
	}
	<-ended
	if got := c.Get(ctx); got.Facts.Process.Goroutines != 1 || !got.Report.At.Equal(testNow) {
		t.Fatalf("Get after the first refresh = %+v; want load 1 stamped now", got)
	}
	if got := c.Get(ctx); loads.Load() != 1 || got.Facts.Process.Goroutines != 1 {
		t.Fatalf("a fresh Get loaded (%d loads)", loads.Load())
	}

	mu.Lock()
	clock = clock.Add(RefreshInterval)
	mu.Unlock()
	for range 3 {
		if got := c.Get(ctx); got.Facts.Process.Goroutines != 1 {
			t.Fatalf("Get during a refresh = load %d; want the last snapshot", got.Facts.Process.Goroutines)
		}
	}
	close(release)
	<-ended
	if n := loads.Load(); n != 2 {
		t.Fatalf("three stale reads made %d loads in all, want one refresh after the first load", n)
	}
	if got := c.Get(ctx); got.Facts.Process.Goroutines != 2 || !got.Report.At.Equal(testNow.Add(RefreshInterval)) {
		t.Fatalf("Get after the refresh = %+v; want load 2", got)
	}
	if got := c.Refresh(ctx); got.Facts.Process.Goroutines != 3 || loads.Load() != 3 {
		t.Fatalf("Refresh = load %d; want a load now", got.Facts.Process.Goroutines)
	}
}

// Prime loads at once, so the first read has the snapshot and starts
// nothing.
func TestCachePrime(t *testing.T) {
	var loads atomic.Int32
	c := NewCache(func(ctx context.Context) Facts {
		return Facts{Process: Process{Goroutines: int(loads.Add(1))}}
	})
	c.now = func() time.Time { return testNow }
	c.Prime(context.Background())
	if got := c.Get(context.Background()); got.Facts.Process.Goroutines != 1 || loads.Load() != 1 {
		t.Fatalf("Get after Prime = load %d after %d loads; want load 1 alone", got.Facts.Process.Goroutines, loads.Load())
	}
}

// Two loads at once keep the one that started later, whichever ends last.
func TestCacheKeepsTheLaterLoad(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	c := NewCache(func(ctx context.Context) Facts {
		n := calls.Add(1)
		if n == 1 {
			close(started)
			<-release // the first load ends after the second
		}
		return Facts{Process: Process{Goroutines: int(n)}}
	})
	clock := testNow
	c.now = func() time.Time { return clock }
	ctx := context.Background()
	done := make(chan struct{})
	go func() { c.Refresh(ctx); close(done) }()
	<-started
	clock = clock.Add(time.Minute)
	c.Refresh(ctx)
	close(release)
	<-done
	if got := c.Get(ctx); got.Facts.Process.Goroutines != 2 {
		t.Fatalf("kept load %d; want the later-started load 2", got.Facts.Process.Goroutines)
	}
}

func TestFormatHelpers(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 4212: "4,212", 1234567: "1,234,567", -4212: "-4,212"} {
		if got := FormatCount(n); got != want {
			t.Errorf("FormatCount(%d) = %q; want %q", n, got, want)
		}
	}
	for d, want := range map[time.Duration]string{
		12 * time.Second:                           "12s",
		4 * time.Minute:                            "4m",
		2*time.Hour + 15*time.Minute:               "2h 15m",
		3*24*time.Hour + 4*time.Hour + time.Hour/2: "3d 4h",
	} {
		if got := FormatUptime(d); got != want {
			t.Errorf("FormatUptime(%v) = %q; want %q", d, got, want)
		}
	}
	if got := FormatAgo(testNow.Add(-2*time.Second), testNow); got != "just now" {
		t.Errorf("FormatAgo(2s) = %q", got)
	}
	if got := FormatBytes(74 << 30); got != "74.0 GiB" {
		t.Errorf("FormatBytes = %q", got)
	}
}

// A review data setting the server cannot use adds a failing check whose
// sentence names it; with none, there is no such check.
func TestReviewDataCheck(t *testing.T) {
	if hasCheck(Rollup(Facts{Status: healthyStatus()}, testNow), CheckReviewData) {
		t.Fatal("a review data check with no problem")
	}
	s := healthyStatus()
	s.ReviewDataConfigError = "GITSTACK_DATABASE_URL is not set"
	rep := Rollup(Facts{Status: s}, testNow)
	c := checkByKey(t, rep, CheckReviewData)
	if c.State != Fail || !strings.Contains(c.Attention, "Review data is refused on every repo: GITSTACK_DATABASE_URL is not set") || rep.Overall != Fail {
		t.Fatalf("check = %+v overall %v", c, rep.Overall)
	}
	// Every operator reads it, so it names the variable and no platform.
	if !strings.HasSuffix(c.Attention, "Fix GITSTACK_DATABASE_URL where the server's environment is set, then restart the server.") ||
		strings.Contains(c.Attention, "Railway") {
		t.Errorf("attention %q; want the fix named without a platform", c.Attention)
	}
}

// Branches whose catch-up keeps failing add a warning to the review data
// check that says how many and the command; a setting in error still wins.
func TestReviewCatchupCheck(t *testing.T) {
	s := healthyStatus()
	s.ReviewCatchupFailing = 2
	rep := Rollup(Facts{Status: s}, testNow)
	c := checkByKey(t, rep, CheckReviewData)
	if c.State != Warn || c.Value != "2 failing" || !strings.HasPrefix(c.Attention, "2 branches need gsadmin reviews skip-push") || rep.Overall != Warn {
		t.Fatalf("check = %+v overall %v", c, rep.Overall)
	}
	if strings.ContainsRune(c.Attention, '—') {
		t.Error("the sentence has an em dash")
	}
	s.ReviewCatchupFailing = 1
	if c := checkByKey(t, Rollup(Facts{Status: s}, testNow), CheckReviewData); !strings.HasPrefix(c.Attention, "1 branch needs") {
		t.Errorf("one branch: %q", c.Attention)
	}
	s.ReviewDataConfigError = "GITSTACK_DATABASE_URL is not a postgres:// URL"
	if c := checkByKey(t, Rollup(Facts{Status: s}, testNow), CheckReviewData); c.State != Fail {
		t.Errorf("a setting in error and failing branches: %+v; want the setting's failure", c)
	}
}

// Repos and accounts in a namespace the server now reserves add a warning
// that names them and says how they are degraded; with none, no check.
func TestReservedNamespacesCheck(t *testing.T) {
	if hasCheck(Rollup(Facts{Status: healthyStatus()}, testNow), CheckReservedNamespaces) {
		t.Fatal("a reserved namespace check with none held")
	}
	s := healthyStatus()
	s.ReservedNamespaces = []string{"auth/panel", "@hooks"}
	rep := Rollup(Facts{Status: s}, testNow)
	c := checkByKey(t, rep, CheckReservedNamespaces)
	if c.State != Warn || rep.Overall != Warn || c.Value != "2 names" ||
		!strings.Contains(c.Attention, "auth/panel, @hooks") || !strings.Contains(c.Attention, "404") {
		t.Fatalf("check = %+v overall %v", c, rep.Overall)
	}
	if strings.ContainsRune(c.Attention, '—') {
		t.Error("the sentence has an em dash")
	}
}

// A proxy that relays the traffic while none of it can be trusted adds a
// warning that names the settings to fix; with the settings right, none.
func TestClientIPCheck(t *testing.T) {
	if hasCheck(Rollup(Facts{Status: healthyStatus()}, testNow), CheckClientIP) {
		t.Fatal("a client IP check with the proxy settings right")
	}
	s := healthyStatus()
	s.ProxyMisconfigured = "Requests reach the server through a proxy it does not trust."
	rep := Rollup(Facts{Status: s}, testNow)
	c := checkByKey(t, rep, CheckClientIP)
	if c.State != Warn || rep.Overall != Warn || c.Attention != s.ProxyMisconfigured {
		t.Fatalf("check = %+v overall %v", c, rep.Overall)
	}
}
