package usageping

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/errcount"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// The collector's limits on the maps (GitStack's fields in the collector's
// design doc): keys past them are summed under Other.
const (
	MaxClientVersions = 32
	MaxJobErrors      = 16
	// Other is the key the rest of a capped map goes under.
	Other = "other"
)

// activityWindow is how far back the 7-day fields look.
const activityWindow = 7 * 24 * time.Hour

var (
	// releaseVersion is a gs release's version as gs reports it (0.12.4,
	// 0.13.0-rc.1), the only client_versions key besides Other the
	// collector takes. Any other version a device reported (a fork's, a
	// custom build's) counts under Other, so nothing a client makes up
	// reaches the ping.
	releaseVersion = regexp.MustCompile(`^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}(-[0-9A-Za-z.]{1,16})?$`)
	// jobName is a background job's name as the collector takes it.
	jobName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
)

// Readers gathers the groups past users and repos from the server's
// databases. Each read is one query, run once a day by the pass that
// sends, or when the admin page shows the payload.
type Readers struct {
	// DB is the app database's read pool. Review data and the ref store
	// share its database.
	DB *sql.DB
	// ObjStore is GITSTACK_OBJSTORE (config.StorageConfig.ObjStore).
	ObjStore string
	// ReviewActivity counts reviews created and landed since a time
	// (reviewdatanode.Output.ReviewActivity); nil leaves the activity
	// group out.
	ReviewActivity func(ctx context.Context, since time.Time) (reviewdb.ReviewActivity, error)
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

func (r Readers) now() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

// Clients reads each device seen in the last 7 days by the gs version its
// last API call reported (devices.last_client_version, which the API
// writes only when the version changes).
func (r Readers) Clients(ctx context.Context) (Clients, error) {
	rows, err := db.New(r.DB).CountClientVersionsSince(ctx, r.now().Add(-activityWindow).Format(time.RFC3339))
	if err != nil {
		return Clients{}, fmt.Errorf("client versions: %w", err)
	}
	counts := map[string]int64{}
	for _, row := range rows {
		v := row.Version
		if !releaseVersion.MatchString(v) {
			v = Other
		}
		counts[v] += row.Devices
	}
	return Clients{ClientVersions: capped(counts, MaxClientVersions)}, nil
}

// Errors reads the errors the servers counted in the last 24 hours
// (errcount).
func (r Readers) Errors(ctx context.Context) (Errors, error) {
	rows, err := db.New(r.DB).SumErrorCountsSince(ctx, errcount.Window(r.now()))
	if err != nil {
		return Errors{}, fmt.Errorf("error counts: %w", err)
	}
	e := Errors{JobErrors: map[string]int64{}}
	for _, row := range rows {
		switch errcount.Kind(row.Kind) {
		case errcount.HTTP5xx:
			e.HTTP5xx += row.Errors
		case errcount.Panic:
			e.Panics += row.Errors
		case errcount.EmailFailed:
			e.EmailFailures += row.Errors
		case errcount.MirrorPushFailed:
			e.MirrorPushFailures += row.Errors
		case errcount.JobError:
			name := row.Name
			if !jobName.MatchString(name) {
				name = Other
			}
			e.JobErrors[name] += row.Errors
		}
	}
	e.JobErrors = capped(e.JobErrors, MaxJobErrors)
	return e, nil
}

// Environment reads the platform, the Postgres version, the storage kind
// and the servers running: the sessions of the database named
// db.AppNameListener, one each server's live-update listener holds.
func (r Readers) Environment(ctx context.Context) (Environment, error) {
	q := db.New(r.DB)
	major, err := q.PostgresMajorVersion(ctx)
	if err != nil {
		return Environment{}, fmt.Errorf("postgres version: %w", err)
	}
	var servers int64
	if err := r.DB.QueryRowContext(ctx,
		`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND application_name = $1`,
		db.AppNameListener).Scan(&servers); err != nil {
		return Environment{}, fmt.Errorf("servers: %w", err)
	}
	return Environment{
		OSArch:        runtime.GOOS + "/" + runtime.GOARCH,
		PostgresMajor: strconv.FormatInt(major, 10),
		Storage:       StorageKind(r.ObjStore),
		Servers:       servers,
	}, nil
}

// Activity reads the last 7 days: users seen on a device or signing in on
// the web (as the admin overview counts active users), the pushes the contribution chart
// counted, and the reviews created and landed.
func (r Readers) Activity(ctx context.Context) (Activity, error) {
	if r.ReviewActivity == nil {
		return Activity{}, fmt.Errorf("no review data")
	}
	since := r.now().Add(-activityWindow)
	q := db.New(r.DB)
	active, err := q.CountActiveUsersSince(ctx, since.Format(time.RFC3339))
	if err != nil {
		return Activity{}, fmt.Errorf("active users: %w", err)
	}
	// The chart's days are each user's own: from the UTC day 7 days ago
	// on, give or take a day for a user's time zone.
	pushes, err := q.SumPushesSince(ctx, since.Format(time.DateOnly))
	if err != nil {
		return Activity{}, fmt.Errorf("pushes: %w", err)
	}
	reviews, err := r.ReviewActivity(ctx, since)
	if err != nil {
		return Activity{}, fmt.Errorf("reviews: %w", err)
	}
	return Activity{ActiveUsers: active, Pushes: pushes, ReviewsCreated: reviews.Created, ReviewsLanded: reviews.Landed}, nil
}

// Upgrade reads the three migration sets' versions from goose's tables,
// and the days since the app tables were first migrated: goose's first
// row, written on the server's first boot on this database.
func (r Readers) Upgrade(ctx context.Context) (Upgrade, error) {
	var versions [3]int64
	for i, table := range []string{db.MigrationTable, reviewdb.MigrationTable, refstore.MigrationTable} {
		v, err := gooseVersion(ctx, r.DB, table)
		if err != nil {
			return Upgrade{}, err
		}
		versions[i] = v
	}
	var first time.Time
	if err := r.DB.QueryRowContext(ctx,
		// goose writes tstamp in the session's time zone, as this read
		// takes it back.
		`SELECT min(tstamp)::timestamptz FROM `+db.MigrationTable).Scan(&first); err != nil {
		return Upgrade{}, fmt.Errorf("first boot: %w", err)
	}
	days := max(int64(r.now().Sub(first)/(24*time.Hour)), 0)
	return Upgrade{
		SchemaVersion:      fmt.Sprintf("%d.%d.%d", versions[0], versions[1], versions[2]),
		DaysSinceFirstBoot: days,
	}, nil
}

// gooseVersion is the newest migration applied in goose's table, 0 when
// the table is not there.
func gooseVersion(ctx context.Context, sqlDB *sql.DB, table string) (int64, error) {
	var exists bool
	if err := sqlDB.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil {
		return 0, fmt.Errorf("schema version: %w", err)
	}
	if !exists {
		return 0, nil
	}
	var v int64
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT coalesce(max(version_id), 0) FROM `+table+` WHERE is_applied`).Scan(&v); err != nil {
		return 0, fmt.Errorf("schema version of %s: %w", table, err)
	}
	return v, nil
}

// StorageKind names where a GITSTACK_OBJSTORE value keeps packs, and
// nothing more of it: "disk" for a folder (file://), "s3" for a bucket
// (s3://), "" otherwise (the server refuses to start on anything else).
func StorageKind(objStore string) string {
	u, err := url.Parse(objStore)
	if err != nil {
		return ""
	}
	switch u.Scheme {
	case "file":
		return "disk"
	case "s3":
		return "s3"
	}
	return ""
}

// capped keeps the max-1 largest keys of counts (ties by key) and sums the
// rest under Other, or returns counts as it is when it fits. Other, when
// counts already has it, is one of the rest.
func capped(counts map[string]int64, maxKeys int) map[string]int64 {
	if len(counts) <= maxKeys {
		return counts
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		if k != Other {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b string) int {
		return cmp.Or(cmp.Compare(counts[b], counts[a]), cmp.Compare(a, b))
	})
	out := make(map[string]int64, maxKeys)
	for i, k := range keys {
		if i < maxKeys-1 {
			out[k] = counts[k]
		} else {
			out[Other] += counts[k]
		}
	}
	out[Other] += counts[Other]
	return out
}
