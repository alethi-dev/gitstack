package usageping

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/errcount"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb"
)

// gatherNow is the readers' clock in these tests.
var gatherNow = time.Date(2026, 11, 22, 12, 30, 0, 0, time.UTC)

func readers(t *testing.T) Readers {
	t.Helper()
	return Readers{
		DB:       dbtest.Open(t),
		ObjStore: "s3://acme-packs/gitstack/",
		ReviewActivity: func(_ context.Context, since time.Time) (reviewdb.ReviewActivity, error) {
			if !since.Equal(gatherNow.Add(-7 * 24 * time.Hour)) {
				return reviewdb.ReviewActivity{}, fmt.Errorf("since = %v", since)
			}
			return reviewdb.ReviewActivity{Created: 12, Landed: 9}, nil
		},
		Now: func() time.Time { return gatherNow },
	}
}

func exec(t *testing.T, r Readers, query string, args ...any) {
	t.Helper()
	if _, err := r.DB.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// Devices seen in the last 7 days count by the version they last
// reported; one never seen lately, or that never reported one, does not.
// A version that is not a gs release's goes under other, and past 32
// versions the least used go there too.
func TestReadersClients(t *testing.T) {
	r := readers(t)
	device := func(id, seen, version string) {
		exec(t, r, `INSERT INTO devices (ulid, user_ulid, last_seen_at, last_client_version) VALUES ($1, 'u1', $2, $3)`, id, seen, version)
	}
	recent := gatherNow.Add(-2 * 24 * time.Hour).Format(time.RFC3339)
	device("d1", recent, "0.13.0")
	device("d2", recent, "0.13.0")
	device("d3", recent, "0.12.4")
	device("d4", recent, "0.13.0-rc.1")
	device("d5", recent, "my-laptop-build")
	device("d6", gatherNow.Add(-8*24*time.Hour).Format(time.RFC3339), "0.11.0") // seen 8 days ago
	device("d7", recent, "")                                                    // never reported one
	got, err := r.Clients(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int64{"0.13.0": 2, "0.12.4": 1, "0.13.0-rc.1": 1, Other: 1}
	if !reflect.DeepEqual(got.ClientVersions, want) {
		t.Errorf("client versions = %v, want %v", got.ClientVersions, want)
	}

	for i := range 40 {
		device(fmt.Sprintf("x%02d", i), recent, fmt.Sprintf("0.1.%d", i))
	}
	got, err = r.Clients(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.ClientVersions) != MaxClientVersions || got.ClientVersions["0.13.0"] != 2 {
		t.Errorf("capped client versions = %v", got.ClientVersions)
	}
	var total int64
	for _, n := range got.ClientVersions {
		total += n
	}
	if total != 45 {
		t.Errorf("capped client versions sum to %d devices, want all 45", total)
	}

	// No devices: an empty map, not null.
	r = readers(t)
	got, err = r.Clients(t.Context())
	if err != nil || got.ClientVersions == nil || len(got.ClientVersions) != 0 {
		t.Errorf("no devices: %v, %v", got.ClientVersions, err)
	}
}

// The errors are every server's counts of the current hour and the 24
// before it, by kind, with each job's error lines under its name.
func TestReadersErrors(t *testing.T) {
	r := readers(t)
	hour := gatherNow.Truncate(time.Hour)
	for _, c := range []struct {
		ago        time.Duration
		kind, name string
		n          int
	}{
		{0, "http_5xx", "", 2},
		{3 * time.Hour, "http_5xx", "", 1},
		{24 * time.Hour, "panic", "", 1},
		{25 * time.Hour, "http_5xx", "", 100}, // before the window
		{time.Hour, "email_failed", "", 4},
		{time.Hour, "mirror_push_failed", "", 5},
		{time.Hour, "job_error", "email-outbox", 2},
		{2 * time.Hour, "job_error", "email-outbox", 1},
		{time.Hour, "job_error", "Not A Job", 7},
	} {
		exec(t, r, `INSERT INTO error_counts (hour, kind, name, count) VALUES ($1, $2, $3, $4)`, hour.Add(-c.ago), c.kind, c.name, c.n)
	}
	got, err := r.Errors(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := Errors{HTTP5xx: 3, Panics: 1, EmailFailures: 4, MirrorPushFailures: 5, JobErrors: map[string]int64{"email-outbox": 3, Other: 7}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("errors = %+v, want %+v", got, want)
	}
}

// The servers are the database's sessions named as a server's live-update
// listener names its own.
func TestReadersEnvironment(t *testing.T) {
	r := readers(t)
	got, err := r.Environment(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.OSArch != runtime.GOOS+"/"+runtime.GOARCH || got.Storage != "s3" || got.Servers != 0 || got.PostgresMajor == "" {
		t.Errorf("environment = %+v", got)
	}
	var major int
	if err := r.DB.QueryRowContext(t.Context(), `SELECT current_setting('server_version_num')::int / 10000`).Scan(&major); err != nil {
		t.Fatal(err)
	}
	if got.PostgresMajor != fmt.Sprint(major) {
		t.Errorf("postgres_major = %q, want %d", got.PostgresMajor, major)
	}

	for range 2 {
		conn, err := r.DB.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if _, err := conn.ExecContext(t.Context(), `SELECT set_config('application_name', $1, false)`, db.AppNameListener); err != nil {
			t.Fatal(err)
		}
	}
	if got, err = r.Environment(t.Context()); err != nil || got.Servers != 2 {
		t.Errorf("servers with two listeners = %d, %v", got.Servers, err)
	}
}

func TestStorageKind(t *testing.T) {
	for in, want := range map[string]string{
		"file:///var/lib/gitstack/objects": "disk",
		"s3://bucket/prefix/":              "s3",
		"s3://bucket":                      "s3",
		"":                                 "",
		"gs://bucket":                      "",
	} {
		if got := StorageKind(in); got != want {
			t.Errorf("StorageKind(%q) = %q, want %q", in, got, want)
		}
	}
}

// Activity: users with a device seen in the 7 days, the chart's pushes
// from the day 7 days ago on, and the review data's counts.
func TestReadersActivity(t *testing.T) {
	r := readers(t)
	exec(t, r, `INSERT INTO users (ulid, handle) VALUES ('u1', 'ada'), ('u2', 'bo'), ('u3', 'cy')`)
	exec(t, r, `INSERT INTO devices (ulid, user_ulid, last_seen_at) VALUES
		('d1', 'u1', $1), ('d2', 'u1', $1), ('d3', 'u2', $1), ('d4', 'u3', $2)`,
		gatherNow.Add(-time.Hour).Format(time.RFC3339), gatherNow.Add(-8*24*time.Hour).Format(time.RFC3339))
	exec(t, r, `INSERT INTO user_activity_days (user_ulid, day, repo_id, pushes) VALUES
		('u1', '2026-11-22', 'r1', 3), ('u1', '2026-11-15', 'r1', 2), ('u2', '2026-11-14', 'r1', 50), ('u2', '2026-11-20', 'r2', 4)`)
	got, err := r.Activity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := (Activity{ActiveUsers: 2, Pushes: 9, ReviewsCreated: 12, ReviewsLanded: 9}); got != want {
		t.Errorf("activity = %+v, want %+v", got, want)
	}
}

// The schema version is the three migration sets' newest, a set with no
// table yet reads 0, and the days count from the app tables' first
// migration.
func TestReadersUpgrade(t *testing.T) {
	r := readers(t)
	var appVersion int64
	if err := r.DB.QueryRowContext(t.Context(), `SELECT max(version_id) FROM `+db.MigrationTable).Scan(&appVersion); err != nil {
		t.Fatal(err)
	}
	exec(t, r, `UPDATE `+db.MigrationTable+` SET tstamp = ($1::timestamptz)::timestamp`, gatherNow.Add(-(30*24*time.Hour + time.Hour)))
	got, err := r.Upgrade(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := (Upgrade{SchemaVersion: fmt.Sprintf("%d.0.0", appVersion), DaysSinceFirstBoot: 30}); got != want {
		t.Errorf("upgrade = %+v, want %+v", got, want)
	}
	exec(t, r, `CREATE TABLE `+reviewdb.MigrationTable+` (id serial, version_id bigint NOT NULL, is_applied boolean NOT NULL, tstamp timestamp DEFAULT now())`)
	exec(t, r, `INSERT INTO `+reviewdb.MigrationTable+` (version_id, is_applied) VALUES (0, true), (5, true), (6, false)`)
	if got, err = r.Upgrade(t.Context()); err != nil || got.SchemaVersion != fmt.Sprintf("%d.5.0", appVersion) {
		t.Errorf("upgrade with review data at 5 = %+v, %v", got, err)
	}
}

// A count made in memory reaches the database on Flush, kept when the
// database cannot take it, and the readers find it.
func TestErrorCountsFlushAndRead(t *testing.T) {
	r := readers(t)
	restore := errcount.SetClock(func() time.Time { return gatherNow })
	t.Cleanup(restore)
	errcount.Add(errcount.HTTP5xx)
	errcount.Add(errcount.HTTP5xx)
	errcount.AddJob("usage-ping")

	closed := dbtest.Open(t)
	_ = closed.Close()
	if err := errcount.Flush(t.Context(), closed); err == nil {
		t.Fatal("Flush to a closed database succeeded")
	}
	if err := errcount.Flush(t.Context(), r.DB); err != nil {
		t.Fatal(err)
	}
	errcount.Add(errcount.HTTP5xx) // a second server's, or a later minute's
	if err := errcount.Flush(t.Context(), r.DB); err != nil {
		t.Fatal(err)
	}
	got, err := r.Errors(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.HTTP5xx != 3 || !maps.Equal(got.JobErrors, map[string]int64{"usage-ping": 1}) {
		t.Errorf("errors = %+v", got)
	}
}

func TestCapped(t *testing.T) {
	in := map[string]int64{"a": 5, "b": 4, "c": 4, "d": 1, Other: 2}
	if got, want := capped(in, 3), map[string]int64{"a": 5, "b": 4, Other: 7}; !maps.Equal(got, want) {
		t.Errorf("capped = %v, want %v", got, want)
	}
	if got := capped(in, 5); !maps.Equal(got, in) {
		t.Errorf("a map that fits = %v", got)
	}
}
