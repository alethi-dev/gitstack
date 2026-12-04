// Package health collects a point-in-time reading of the gitstack server's
// internal state (disk, git-subprocess governor, app database pools, in-memory
// queues and pending-state maps, and process/runtime gauges) into a plain
// Snapshot. The collector is deliberately free of any sink: callers decide
// where a Snapshot goes. The first consumer is the PostHog emitter, which
// turns each Snapshot into an event via Properties; the admin-status endpoint
// reads the same Snapshot.
package health

import (
	"math"
	"slices"
	"strings"
	"time"
)

// Snapshot is one reading of server-internal health. Counter fields named
// *Total are cumulative since process start; the emitter diffs consecutive
// snapshots (DeltaFrom) to chart per-interval rates.
type Snapshot struct {
	// CollectedAt is when the snapshot was read. DeltaFrom divides by the gap
	// between two snapshots to turn counter deltas into per-second rates.
	CollectedAt time.Time

	// Environment is the deployment's environment name
	// (RAILWAY_ENVIRONMENT_NAME, "production" in prod; "" locally), and
	// Host this server process's replica (RAILWAY_REPLICA_ID, else the
	// hostname), so alerts can keep to production and tell servers apart.
	Environment string
	Host        string
	// Build is the server's build (buildinfo.Version: the build ID in
	// production, "dev" locally), so a change in any reading can be tied
	// to the deploy that brought it.
	Build string

	// Jobs is this process's background jobs; nil without a runner that
	// reports them, and then the event carries no jobs_* properties.
	Jobs *Jobs

	// Process / Go runtime.
	UptimeSeconds  int64
	Goroutines     int
	HeapAllocBytes uint64
	HeapSysBytes   uint64
	NumGC          uint32

	// The disk the storage core's repo caches are on
	// (config.StorageConfig.CoreFolder), where every write runs. Before the
	// core was the only storage these read the data volume's disk.
	DiskTotalBytes  uint64
	DiskFreeBytes   uint64
	DiskInodesTotal uint64
	DiskInodesFree  uint64

	// The app database on Postgres: its size on disk (pg_database_size,
	// which counts review data and the storage tables beside the app
	// tables; -1 when it could not be read) and its two pools' use
	// (docs/design/2026-10-30-app-tables-to-postgres.md). The acquire
	// and wait counts are cumulative; a rising wait count means statements
	// queue for a connection.
	AppDBSizeBytes int64
	AppPool        PoolStat
	AppReadPool    PoolStat

	// Block I/O of the device under the cache disk (#306), cumulative
	// since the device appeared. The names are from when it was the data
	// volume's, which Railway capped at 3,000 read and 3,000 write IOPS.
	// VolumeIOSource is one of the IOSource* constants; IOSourceNone (or
	// empty) means unknown.
	VolumeReadOpsTotal  uint64 // cumulative
	VolumeWriteOpsTotal uint64 // cumulative
	VolumeIOSource      string

	// Git subprocess governor.
	GitActive           int
	GitQueued           int
	GitRejectedTotal    uint64 // cumulative
	GitCompletedTotal   uint64 // cumulative
	GitCompletedMSTotal uint64 // cumulative subprocess wall-clock
	// GitCPUMSTotal is the user+sys CPU of every exited git subprocess and
	// its helpers, the scheduled gc included (#306, ChildCPU). Its rate,
	// git_cpu_cores, is the trigger for moving git onto its own servers.
	GitCPUMSTotal uint64 // cumulative

	// Repo create/import admission pool (#199).
	CreateImportActive           int
	CreateImportQueued           int
	CreateImportRejectedTotal    uint64 // cumulative
	CreateImportCompletedTotal   uint64 // cumulative
	CreateImportCompletedMSTotal uint64 // cumulative operation wall-clock

	// In-memory pending-state maps.
	OAuthPending int
	GHAppPending int
	CLIPending   int
	// SignInEvictedTotal counts sign-in states, pending signups and gs
	// login handshakes their per-client cap removed: one client key
	// started more than its share at once. A rising delta while sign-ins
	// fail means many people share one key: a flood, or a proxy whose
	// client IP is not being resolved (GITSTACK_TRUSTED_PROXIES, the
	// Cloudflare origin secret).
	SignInEvictedTotal uint64 // cumulative

	// Durable/in-memory work queues.
	WebhookQueueDepth int
	MirrorQueueDepth  int

	// Auth admission.
	AuthRateLimitedTotal uint64 // cumulative
	// APIRateLimitedTotal counts JSON API requests refused by the
	// per-account token-credential rate limiter (#216,
	// plans.Entitlements.APIRequestsPerMinute). Necessarily 0 while
	// GITSTACK_PLAN_ENFORCE is off; a rising delta after the flip means a
	// real account is hitting its published rate.
	APIRateLimitedTotal uint64 // cumulative
	// SignupThrottledTotal counts new-account admissions refused by the
	// open-mode account-creation velocity cap (#201). A rising delta is
	// the signup-flood signal.
	SignupThrottledTotal uint64 // cumulative

	// Sync metering (#216). Both cumulative since process start; the
	// PERSISTED monthly counts live in sync_usage and are deliberately not
	// read here, because collectHealth must not put a table scan on the
	// single write connection every tick.
	//
	// SyncOpsRecordedTotal is how many sync operations (inbound mirror events
	// on this node; pushes are metered on the hook node) this process
	// metered. Its per-interval delta is the real sync-operation rate -- the
	// distribution that has to be seen before GITSTACK_PLAN_ENFORCE is
	// flipped on.
	//
	// The name is deliberately unchanged despite the narrower scope: renaming
	// a health field churns the PostHog property key and breaks continuity
	// with the server_health series already flowing.
	SyncOpsRecordedTotal uint64 // cumulative
	// SyncOpsRecordedPushTotal and SyncOpsRecordedMirrorTotal split
	// SyncOpsRecordedTotal by the kind recorded in sync_usage, so the
	// pre-flip distribution is not one undifferentiated number: push traffic
	// is user-initiated and throttleable, mirror traffic is neither. Each
	// node populates only the half it meters, so on the HTTP node the push
	// figure is always 0.
	SyncOpsRecordedPushTotal   uint64 // cumulative
	SyncOpsRecordedMirrorTotal uint64 // cumulative
	// SyncOpsThrottledTotal is how many pushes were refused for being over
	// the monthly ceiling. It is necessarily 0 while enforcement is off, so a
	// non-zero delta after the flip is the signal that a real namespace hit
	// the published limit.
	SyncOpsThrottledTotal uint64 // cumulative

	// Reconcile backstop: cumulative count of terminal check results the poll
	// landed because the webhook path had not (the local gh_checks row was
	// absent or still non-terminal). Its per-interval delta is the webhook-miss
	// rate for check_run deliveries.
	CheckBackfillTotal uint64 // cumulative

	// GitHub API budget; -1 when unknown (never observed a response yet).
	GitHubRateRemaining int

	// The cache of app entities (internal/server/entitycache), shared by
	// every request of the process; all 0 while it is off
	// (GITSTACK_ENTITY_CACHE=off). Hits are lookups it answered with no
	// read, misses the ones it read and kept; a lookup outside a request
	// is neither. Invalidations count the clears (a table's, on a write,
	// or everything), evictions the values dropped for its size cap.
	EntityCacheHitsTotal          uint64 // cumulative
	EntityCacheMissesTotal        uint64 // cumulative
	EntityCacheInvalidationsTotal uint64 // cumulative
	EntityCacheEvictionsTotal     uint64 // cumulative
	EntityCacheEntries            int

	// The live-update events this server sent the other servers over
	// Postgres (events.Bridge). Dropped counts the ones that never went
	// out (the send queue was full, or the NOTIFY failed), whose
	// subscribers on the other servers were told to refresh instead;
	// Oversized the ones too large for a NOTIFY, sent as a refresh of
	// their topics. A rising dropped delta means the database is slow to
	// take them or this server publishes more than it can send.
	EventsDroppedTotal   uint64 // cumulative
	EventsOversizedTotal uint64 // cumulative

	// Storage is the storage core's reading; nil on a server with no
	// storage view (tests), and then the event carries no storage_*
	// properties.
	Storage *Storage
	// StorageCache is the storage core's repo caches on this server's
	// disk; nil without the core, and then the event carries no
	// storage_cache_* properties.
	StorageCache *StorageCache
	// StorageBucket is this server's traffic to the core's bucket; nil
	// without the core or with a bucket that keeps none (a folder), and
	// then the event carries no storage_bucket_class_* or _bytes_*
	// properties.
	StorageBucket *StorageBucket
	// ReviewDataConfigError is a review data setting the server cannot
	// use, GITSTACK_DATABASE_URL missing or malformed
	// (reviewdatanode.Output.Problem): review data is refused on every
	// repo until it is fixed. It raises the same config_error
	// alarm, so the storage alert catches a setting changed on the
	// dashboard that check-config never saw. "" otherwise.
	ReviewDataConfigError string
	// ReviewCatchupFailing counts the branches whose review records could
	// not be caught up to their manifest three times in a row (the
	// review_catchup_failing alarm), across every repo; -1 when Postgres
	// could not be asked. Read only when review data is wired
	// (ReviewCatchupKnown).
	ReviewCatchupFailing int
	ReviewCatchupKnown   bool
	// ReviewRoundTrip is one round trip to the review data's Postgres on an
	// open connection: the least any query a request makes there costs.
	// Negative when Postgres could not be asked. Read only when review
	// data is wired (ReviewRoundTripKnown).
	ReviewRoundTrip      time.Duration
	ReviewRoundTripKnown bool
}

// UsedPct is the percentage of the cache disk in use, 0 when total is unknown.
func (s Snapshot) UsedPct() float64 {
	if s.DiskTotalBytes == 0 {
		return 0
	}
	used := s.DiskTotalBytes - s.DiskFreeBytes
	return float64(used) / float64(s.DiskTotalBytes) * 100
}

// InodesUsedPct is the percentage of the cache disk's inodes in use, 0 when
// the filesystem reports no inode count.
func (s Snapshot) InodesUsedPct() float64 {
	if s.DiskInodesTotal == 0 {
		return 0
	}
	used := s.DiskInodesTotal - s.DiskInodesFree
	return float64(used) / float64(s.DiskInodesTotal) * 100
}

// volumeIOKnown reports whether the snapshot read the volume's I/O counters.
func (s Snapshot) volumeIOKnown() bool {
	return s.VolumeIOSource != "" && s.VolumeIOSource != IOSourceNone
}

// Delta holds per-interval increments of the cumulative counters.
type Delta struct {
	// Seconds is the wall-clock gap between the two snapshots, 0 when
	// either lacks CollectedAt; rates derived from it then report -1.
	Seconds float64

	// VolumeIOKnown is false when either snapshot could not read the volume,
	// or the two read different sources, so the volume deltas mean nothing.
	VolumeIOKnown  bool
	VolumeReadOps  uint64
	VolumeWriteOps uint64

	GitCPUMS              uint64
	GitCompleted          uint64
	GitRejected           uint64
	CreateImportCompleted uint64
	CreateImportRejected  uint64
	AuthRateLimited       uint64
	APIRateLimited        uint64
	SignupThrottled       uint64
	SignInEvicted         uint64
	CheckBackfill         uint64
	SyncOpsRecorded       uint64
	SyncOpsRecordedPush   uint64
	SyncOpsRecordedMirror uint64
	SyncOpsThrottled      uint64

	EntityCacheHits          uint64
	EntityCacheMisses        uint64
	EntityCacheInvalidations uint64
	EntityCacheEvictions     uint64

	EventsDropped   uint64
	EventsOversized uint64

	// The storage core's evictions; 0 without the core.
	StorageCacheEvictions        uint64
	StorageCacheEvictedBytes     uint64
	StorageCacheColdFills        uint64
	StorageCacheRequestColdFills uint64

	// StorageBucket is the bucket traffic's increments; zero without it.
	StorageBucket StorageBucket

	// JobPanics is the job passes that panicked; 0 without the reading.
	JobPanics uint64
}

// DeltaFrom returns the counter increments from prev to s. A counter that went
// backwards (process restart reset it) clamps to 0 rather than underflowing.
func (s Snapshot) DeltaFrom(prev Snapshot) Delta {
	var secs float64
	if !s.CollectedAt.IsZero() && !prev.CollectedAt.IsZero() {
		secs = s.CollectedAt.Sub(prev.CollectedAt).Seconds()
	}
	ioKnown := s.volumeIOKnown() && s.VolumeIOSource == prev.VolumeIOSource
	var sc, psc StorageCache
	if s.StorageCache != nil {
		sc = *s.StorageCache
	}
	if prev.StorageCache != nil {
		psc = *prev.StorageCache
	}
	var sb, psb StorageBucket
	if s.StorageBucket != nil {
		sb = *s.StorageBucket
	}
	if prev.StorageBucket != nil {
		psb = *prev.StorageBucket
	}
	return Delta{
		Seconds:               secs,
		VolumeIOKnown:         ioKnown,
		VolumeReadOps:         monotonicDelta(s.VolumeReadOpsTotal, prev.VolumeReadOpsTotal),
		VolumeWriteOps:        monotonicDelta(s.VolumeWriteOpsTotal, prev.VolumeWriteOpsTotal),
		GitCPUMS:              monotonicDelta(s.GitCPUMSTotal, prev.GitCPUMSTotal),
		GitCompleted:          monotonicDelta(s.GitCompletedTotal, prev.GitCompletedTotal),
		GitRejected:           monotonicDelta(s.GitRejectedTotal, prev.GitRejectedTotal),
		CreateImportCompleted: monotonicDelta(s.CreateImportCompletedTotal, prev.CreateImportCompletedTotal),
		CreateImportRejected:  monotonicDelta(s.CreateImportRejectedTotal, prev.CreateImportRejectedTotal),
		AuthRateLimited:       monotonicDelta(s.AuthRateLimitedTotal, prev.AuthRateLimitedTotal),
		APIRateLimited:        monotonicDelta(s.APIRateLimitedTotal, prev.APIRateLimitedTotal),
		SignupThrottled:       monotonicDelta(s.SignupThrottledTotal, prev.SignupThrottledTotal),
		SignInEvicted:         monotonicDelta(s.SignInEvictedTotal, prev.SignInEvictedTotal),
		CheckBackfill:         monotonicDelta(s.CheckBackfillTotal, prev.CheckBackfillTotal),
		SyncOpsRecorded:       monotonicDelta(s.SyncOpsRecordedTotal, prev.SyncOpsRecordedTotal),
		SyncOpsRecordedPush:   monotonicDelta(s.SyncOpsRecordedPushTotal, prev.SyncOpsRecordedPushTotal),
		SyncOpsRecordedMirror: monotonicDelta(s.SyncOpsRecordedMirrorTotal, prev.SyncOpsRecordedMirrorTotal),
		SyncOpsThrottled:      monotonicDelta(s.SyncOpsThrottledTotal, prev.SyncOpsThrottledTotal),
		EntityCacheHits:       monotonicDelta(s.EntityCacheHitsTotal, prev.EntityCacheHitsTotal),
		EntityCacheMisses:     monotonicDelta(s.EntityCacheMissesTotal, prev.EntityCacheMissesTotal),
		EntityCacheInvalidations: monotonicDelta(s.EntityCacheInvalidationsTotal,
			prev.EntityCacheInvalidationsTotal),
		EntityCacheEvictions: monotonicDelta(s.EntityCacheEvictionsTotal, prev.EntityCacheEvictionsTotal),
		EventsDropped:        monotonicDelta(s.EventsDroppedTotal, prev.EventsDroppedTotal),
		EventsOversized:      monotonicDelta(s.EventsOversizedTotal, prev.EventsOversizedTotal),

		StorageCacheEvictions:        monotonicDelta(sc.EvictionsTotal, psc.EvictionsTotal),
		StorageCacheEvictedBytes:     monotonicDelta(sc.EvictedBytesTotal, psc.EvictedBytesTotal),
		StorageCacheColdFills:        monotonicDelta(sc.ColdFillsTotal, psc.ColdFillsTotal),
		StorageCacheRequestColdFills: monotonicDelta(sc.RequestColdFillsTotal, psc.RequestColdFillsTotal),
		StorageBucket:                sb.bucketDelta(psb),
		JobPanics:                    monotonicDelta(jobPanics(s.Jobs), jobPanics(prev.Jobs)),
	}
}

// jobPanics is j's panic count, 0 without a reading.
func jobPanics(j *Jobs) uint64 {
	if j == nil {
		return 0
	}
	return j.PanicsTotal
}

func monotonicDelta(cur, prev uint64) uint64 {
	if cur < prev {
		return 0
	}
	return cur - prev
}

// perSecond turns an interval count into a rate rounded to two decimals, -1
// when the interval is unknown.
func perSecond(n uint64, secs float64) float64 {
	if secs <= 0 {
		return -1
	}
	return math.Round(float64(n)/secs*100) / 100
}

// cores turns CPU milliseconds over an interval into the average number of
// cores busy, rounded to two decimals, -1 when the interval is unknown.
func cores(cpuMS uint64, secs float64) float64 {
	if secs <= 0 {
		return -1
	}
	return math.Round(float64(cpuMS)/1000/secs*100) / 100
}

// volumeIOProperties renders the volume I/O counters, deltas and IOPS. Every
// figure is -1 when the counters are unknown, so a threshold alert on the
// IOPS can never fire on a missing reading and a chart shows the gap.
func (s Snapshot) volumeIOProperties(d Delta) map[string]any {
	p := map[string]any{"volume_io_source": IOSourceNone}
	for _, k := range []string{
		"volume_read_ops_total", "volume_read_ops_delta", "volume_read_iops",
		"volume_write_ops_total", "volume_write_ops_delta", "volume_write_iops",
	} {
		p[k] = -1
	}
	if !s.volumeIOKnown() {
		return p
	}
	p["volume_io_source"] = s.VolumeIOSource
	p["volume_read_ops_total"] = s.VolumeReadOpsTotal
	p["volume_write_ops_total"] = s.VolumeWriteOpsTotal
	if d.VolumeIOKnown {
		p["volume_read_ops_delta"] = d.VolumeReadOps
		p["volume_write_ops_delta"] = d.VolumeWriteOps
		p["volume_read_iops"] = perSecond(d.VolumeReadOps, d.Seconds)
		p["volume_write_iops"] = perSecond(d.VolumeWriteOps, d.Seconds)
	}
	return p
}

// Properties renders the snapshot plus its per-interval deltas as PostHog event
// properties. $process_person_profile is false so the synthetic server
// distinct_id never materializes as a person and pollutes product analytics.
func (s Snapshot) Properties(d Delta) map[string]any {
	p := map[string]any{
		"$process_person_profile": false,

		"environment": s.Environment,
		"host":        s.Host,
		"build":       s.Build,

		"uptime_seconds":   s.UptimeSeconds,
		"goroutines":       s.Goroutines,
		"heap_alloc_bytes": s.HeapAllocBytes,
		"heap_sys_bytes":   s.HeapSysBytes,
		"num_gc":           s.NumGC,

		"disk_total_bytes":  s.DiskTotalBytes,
		"disk_free_bytes":   s.DiskFreeBytes,
		"disk_used_pct":     s.UsedPct(),
		"disk_used_bytes":   s.DiskTotalBytes - min(s.DiskFreeBytes, s.DiskTotalBytes),
		"app_db_size_bytes": s.AppDBSizeBytes,

		"disk_inodes_total":    s.DiskInodesTotal,
		"disk_inodes_free":     s.DiskInodesFree,
		"disk_inodes_used_pct": s.InodesUsedPct(),

		"app_pool_in_use":                   s.AppPool.InUse,
		"app_pool_acquire_total":            s.AppPool.Acquires,
		"app_pool_queued_total":             s.AppPool.Queued,
		"app_pool_queued_ms_total":          s.AppPool.QueuedMS,
		"app_pool_queue_timeout_total":      s.AppPool.QueueTimeouts,
		"app_read_pool_in_use":              s.AppReadPool.InUse,
		"app_read_pool_acquire_total":       s.AppReadPool.Acquires,
		"app_read_pool_queued_total":        s.AppReadPool.Queued,
		"app_read_pool_queued_ms_total":     s.AppReadPool.QueuedMS,
		"app_read_pool_queue_timeout_total": s.AppReadPool.QueueTimeouts,

		"git_active":                      s.GitActive,
		"git_queued":                      s.GitQueued,
		"git_rejected_total":              s.GitRejectedTotal,
		"git_rejected_delta":              d.GitRejected,
		"git_completed_total":             s.GitCompletedTotal,
		"git_completed_delta":             d.GitCompleted,
		"git_completed_duration_ms_total": s.GitCompletedMSTotal,
		"git_cpu_ms_total":                s.GitCPUMSTotal,
		"git_cpu_ms_delta":                d.GitCPUMS,
		"git_cpu_cores":                   cores(d.GitCPUMS, d.Seconds),

		"create_import_active":                      s.CreateImportActive,
		"create_import_queued":                      s.CreateImportQueued,
		"create_import_rejected_total":              s.CreateImportRejectedTotal,
		"create_import_rejected_delta":              d.CreateImportRejected,
		"create_import_completed_total":             s.CreateImportCompletedTotal,
		"create_import_completed_delta":             d.CreateImportCompleted,
		"create_import_completed_duration_ms_total": s.CreateImportCompletedMSTotal,

		"oauth_pending": s.OAuthPending,
		"ghapp_pending": s.GHAppPending,
		"cli_pending":   s.CLIPending,

		"webhook_queue_depth": s.WebhookQueueDepth,
		"mirror_queue_depth":  s.MirrorQueueDepth,

		"auth_rate_limited_total": s.AuthRateLimitedTotal,
		"auth_rate_limited_delta": d.AuthRateLimited,

		"api_rate_limited_total": s.APIRateLimitedTotal,
		"api_rate_limited_delta": d.APIRateLimited,

		"signup_throttled_total": s.SignupThrottledTotal,
		"signup_throttled_delta": d.SignupThrottled,

		"signin_evicted_total": s.SignInEvictedTotal,
		"signin_evicted_delta": d.SignInEvicted,

		"check_backfill_total": s.CheckBackfillTotal,
		"check_backfill_delta": d.CheckBackfill,

		"sync_ops_recorded_total":        s.SyncOpsRecordedTotal,
		"sync_ops_recorded_delta":        d.SyncOpsRecorded,
		"sync_ops_recorded_push_total":   s.SyncOpsRecordedPushTotal,
		"sync_ops_recorded_push_delta":   d.SyncOpsRecordedPush,
		"sync_ops_recorded_mirror_total": s.SyncOpsRecordedMirrorTotal,
		"sync_ops_recorded_mirror_delta": d.SyncOpsRecordedMirror,
		"sync_ops_throttled_total":       s.SyncOpsThrottledTotal,
		"sync_ops_throttled_delta":       d.SyncOpsThrottled,

		"github_rate_remaining": s.GitHubRateRemaining,

		"entity_cache_hits_delta":          d.EntityCacheHits,
		"entity_cache_misses_delta":        d.EntityCacheMisses,
		"entity_cache_invalidations_delta": d.EntityCacheInvalidations,
		"entity_cache_evictions_delta":     d.EntityCacheEvictions,
		"entity_cache_entries":             s.EntityCacheEntries,

		"events_dropped_total":   s.EventsDroppedTotal,
		"events_dropped_delta":   d.EventsDropped,
		"events_oversized_total": s.EventsOversizedTotal,
		"events_oversized_delta": d.EventsOversized,
	}
	for k, v := range s.volumeIOProperties(d) {
		p[k] = v
	}
	if s.Storage != nil {
		for k, v := range s.Storage.storageProperties() {
			p[k] = v
		}
	}
	if s.StorageCache != nil {
		for k, v := range s.StorageCache.cacheProperties(d) {
			p[k] = v
		}
	}
	if s.StorageBucket != nil {
		for k, v := range s.StorageBucket.bucketProperties(d) {
			p[k] = v
		}
	}
	if s.Jobs != nil {
		for k, v := range s.Jobs.jobsProperties(d) {
			p[k] = v
		}
	}
	if s.ReviewDataConfigError != "" {
		p["review_data_config_error"] = s.ReviewDataConfigError
		addStorageAlarm(p, AlarmConfigError)
	}
	if s.ReviewCatchupKnown {
		p["review_catchup_failing"] = s.ReviewCatchupFailing
		if s.ReviewCatchupFailing > 0 {
			addStorageAlarm(p, AlarmReviewCatchupFailing)
		}
	}
	if s.ReviewRoundTripKnown {
		ms := -1.0
		if s.ReviewRoundTrip >= 0 {
			ms = float64(s.ReviewRoundTrip) / float64(time.Millisecond)
		}
		p["review_pg_rtt_ms"] = ms
	}
	return p
}

// addStorageAlarm adds name to the storage_alarm list in p (once) and
// recounts storage_alarms.
func addStorageAlarm(p map[string]any, name string) {
	var alarms []string
	if cur, _ := p["storage_alarm"].(string); cur != "" {
		alarms = strings.Split(cur, ",")
	}
	if !slices.Contains(alarms, name) {
		alarms = append(alarms, name)
	}
	p["storage_alarm"] = strings.Join(alarms, ",")
	p["storage_alarms"] = len(alarms)
}

// PoolStat is one app database pool's use: connections lent out now, and
// since the pool opened, how many times one was taken, how many of those
// found every connection lent out and queued for one (for how long in
// all), and how many of the queued gave up at their deadline.
type PoolStat struct {
	InUse         int32
	Acquires      int64
	Queued        int64
	QueuedMS      int64
	QueueTimeouts int64
}
