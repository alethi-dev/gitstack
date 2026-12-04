package health

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// healthyStorage is a reading of the storage with nothing wrong.
func healthyStorage() Storage {
	return Storage{}
}

// Each alarm fires on its own condition, the time-based ones only past
// their threshold, and an unknown (-1) reading fires nothing.
func TestStorageAlarms(t *testing.T) {
	secs := func(d time.Duration) int64 { return int64(d / time.Second) }
	cases := []struct {
		name string
		edit func(*Storage)
		want []string
	}{
		{"healthy", func(*Storage) {}, nil},
		{"down briefly", func(s *Storage) { s.Down, s.DownSeconds, s.DownReadings = 1, 240, StorageDownReadings-1 }, nil},
		{"down", func(s *Storage) { s.Down, s.DownSeconds, s.DownReadings = 1, 300, StorageDownReadings }, []string{AlarmStorageDown}},
		{"flapping, up now", func(s *Storage) { s.DownReadings = StorageDownReadings + 2 }, []string{AlarmStorageDown}},
		{"not linked", func(s *Storage) { s.NotLinked = 1 }, []string{AlarmNotLinked}},
		{"mismatch", func(s *Storage) { s.MismatchedRepos = 2 }, []string{AlarmMismatch}},
		{"paused today", func(s *Storage) { s.DeletesPaused, s.DeletesPausedSeconds = 1, 3600 }, nil},
		{"paused for a day", func(s *Storage) { s.DeletesPaused, s.DeletesPausedSeconds = 1, secs(StoragePauseAlarm) }, []string{AlarmDeletesPaused}},
		{"checked yesterday", func(s *Storage) { s.CheckOldestSeconds = secs(30 * time.Hour) }, nil},
		{"checks stale", func(s *Storage) { s.CheckOldestSeconds = secs(StorageCheckAlarm) }, []string{AlarmChecksStale}},
		{"replay waiting", func(s *Storage) { s.ReplaysWaiting, s.ReplayOldestSeconds = 1, 120 }, nil},
		{"replays stuck", func(s *Storage) { s.ReplaysWaiting, s.ReplayOldestSeconds = 2, secs(StorageReplayAlarm) }, []string{AlarmReplaysStuck}},
		{"unknown", func(s *Storage) {
			s.Down, s.DownSeconds, s.DownReadings = 1, 10, 1
			s.PostgresDown, s.BucketDown, s.NotLinked, s.DeletesPaused, s.DeletesPausedSeconds = -1, -1, -1, -1, -1
			s.MismatchedRepos, s.CheckOldestSeconds = -1, -1
			s.ReplaysWaiting, s.ReplayRepos, s.ReplayOldestSeconds, s.LeasesHeld = -1, -1, -1, -1
		}, nil},
		{"several", func(s *Storage) { s.NotLinked, s.MismatchedRepos = 1, 1 }, []string{AlarmNotLinked, AlarmMismatch}},
	}
	for _, c := range cases {
		s := healthyStorage()
		c.edit(&s)
		got := s.Alarms()
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: alarms %v, want %v", c.name, got, c.want)
		}
		for _, a := range got {
			if !slices.Contains(StorageAlarms, a) {
				t.Errorf("%s: alarm %q is not in StorageAlarms", c.name, a)
			}
		}
	}
}

// Without the storage view the event carries no storage property. A
// reading carries the alarms, the storage down, the link, the pause, the
// checks, the replays and the leases, with storage_mode core. A check
// failure and a stuck replay raise their alarms.
func TestStorageProperties(t *testing.T) {
	off := Snapshot{}
	for k := range off.Properties(off.DeltaFrom(Snapshot{})) {
		if strings.HasPrefix(k, "storage_") {
			t.Errorf("no storage view, but the event has %s", k)
		}
	}

	secs := func(d time.Duration) int64 { return int64(d / time.Second) }
	cur := Snapshot{Environment: "production", Storage: &Storage{
		MismatchedRepos: 1, CheckOldestSeconds: 60, ReplaysWaiting: 3, ReplayRepos: 2,
		ReplayOldestSeconds: secs(StorageReplayAlarm), LeasesHeld: 1, PostgresDown: 0, BucketDown: 0,
		DeletesPaused: 1, DeletesPausedSeconds: 7,
	}}
	p := cur.Properties(cur.DeltaFrom(Snapshot{}))
	want := map[string]any{
		"environment":                    "production",
		"storage_mode":                   "core",
		"storage_alarms":                 2,
		"storage_alarm":                  "mismatch,replays_stuck",
		"storage_down":                   0,
		"storage_postgres_down":          0,
		"storage_bucket_down":            0,
		"storage_not_linked":             0,
		"storage_mismatched_repos":       1,
		"storage_check_oldest_seconds":   int64(60),
		"storage_replays_waiting":        3,
		"storage_replay_repos":           2,
		"storage_replay_oldest_seconds":  secs(StorageReplayAlarm),
		"storage_leases_held":            1,
		"storage_deletes_paused":         1,
		"storage_deletes_paused_seconds": int64(7),
	}
	for k, v := range want {
		if p[k] != v {
			t.Errorf("%s = %#v, want %#v", k, p[k], v)
		}
	}
}

// A review data setting the server cannot use raises config_error, with
// or without a storage reading, and names the variable in
// review_data_config_error; it joins the storage's alarm list.
func TestReviewDataConfigErrorProperties(t *testing.T) {
	const msg = "GITSTACK_DATABASE_URL is not set"
	for _, tc := range []struct {
		name   string
		s      Snapshot
		alarm  string
		alarms int
	}{
		{name: "no storage reading", s: Snapshot{ReviewDataConfigError: msg}, alarm: AlarmConfigError, alarms: 1},
		{name: "a storage alarm", s: Snapshot{Storage: &Storage{MismatchedRepos: 1}, ReviewDataConfigError: msg},
			alarm: AlarmMismatch + "," + AlarmConfigError, alarms: 2},
	} {
		p := tc.s.Properties(tc.s.DeltaFrom(Snapshot{}))
		if p["storage_alarm"] != tc.alarm || p["storage_alarms"] != tc.alarms || p["review_data_config_error"] != msg {
			t.Errorf("%s: %v", tc.name, p)
		}
	}
	if p := (Snapshot{}).Properties(Delta{}); p["review_data_config_error"] != nil || p["storage_alarm"] != nil {
		t.Errorf("no problem, but the event has %v / %v", p["review_data_config_error"], p["storage_alarm"])
	}
}

// A branch whose catch-up keeps failing raises review_catchup_failing,
// with or without a storage reading; the count is reported whenever it was read,
// and an unknown count (-1) raises nothing of its own.
func TestReviewCatchupFailingProperties(t *testing.T) {
	for _, tc := range []struct {
		name   string
		s      Snapshot
		alarm  any
		alarms any
		count  any
	}{
		{name: "git mode", s: Snapshot{}, alarm: nil, alarms: nil, count: nil},
		{name: "none failing", s: Snapshot{ReviewCatchupKnown: true}, alarm: nil, alarms: nil, count: 0},
		{name: "unknown", s: Snapshot{ReviewCatchupKnown: true, ReviewCatchupFailing: -1}, alarm: nil, alarms: nil, count: -1},
		{name: "failing, no storage reading", s: Snapshot{ReviewCatchupKnown: true, ReviewCatchupFailing: 2},
			alarm: AlarmReviewCatchupFailing, alarms: 1, count: 2},
		{name: "failing, with a storage alarm", s: Snapshot{Storage: &Storage{MismatchedRepos: 1}, ReviewCatchupKnown: true, ReviewCatchupFailing: 1},
			alarm: AlarmMismatch + "," + AlarmReviewCatchupFailing, alarms: 2, count: 1},
	} {
		p := tc.s.Properties(tc.s.DeltaFrom(Snapshot{}))
		if p["storage_alarm"] != tc.alarm || p["storage_alarms"] != tc.alarms || p["review_catchup_failing"] != tc.count {
			t.Errorf("%s: alarm %v (%v), count %v", tc.name, p["storage_alarm"], p["storage_alarms"], p["review_catchup_failing"])
		}
	}
}

// review_pg_rtt_ms is in the event only with review data in Postgres, in
// milliseconds, and -1 when Postgres could not be asked.
func TestReviewRoundTripProperty(t *testing.T) {
	for _, tc := range []struct {
		name string
		s    Snapshot
		want any
	}{
		{name: "git mode", s: Snapshot{}, want: nil},
		{name: "measured", s: Snapshot{ReviewRoundTripKnown: true, ReviewRoundTrip: 1500 * time.Microsecond}, want: 1.5},
		{name: "unknown", s: Snapshot{ReviewRoundTripKnown: true, ReviewRoundTrip: -1}, want: -1.0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := tc.s.Properties(tc.s.DeltaFrom(Snapshot{}))["review_pg_rtt_ms"]
			if tc.want == nil {
				if ok {
					t.Fatalf("review_pg_rtt_ms = %v, want it left out", got)
				}
				return
			}
			if got != tc.want {
				t.Fatalf("review_pg_rtt_ms = %v, want %v", got, tc.want)
			}
		})
	}
}
