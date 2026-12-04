package httpapi

import (
	"cmp"
	"context"
	"database/sql"
	"os"
	"runtime"
	"time"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/health"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
)

// collectHealth reads a point-in-time snapshot of server-internal health. It is
// best-effort: every source is nil-guarded and a failed read leaves its field
// zero rather than failing the whole snapshot, so it is safe to call on the 60s
// emitter path without one bad read killing the metric. It deliberately does no
// entity-count queries (repos/users/sessions are product state, not server
// health, and would put full-table reads on the single write connection every
// tick); the admin endpoint fetches those separately. The snapshot carries no
// sink of its own; callers decide where it goes.
func (s *Server) collectHealth(ctx context.Context) health.Snapshot {
	snap := health.Snapshot{
		CollectedAt:         time.Now(),
		Environment:         os.Getenv("RAILWAY_ENVIRONMENT_NAME"),
		Host:                healthHost(),
		Build:               buildinfo.Version,
		UptimeSeconds:       int64(time.Since(s.startedAt).Seconds()),
		Goroutines:          runtime.NumGoroutine(),
		GitHubRateRemaining: -1, // -1 until a GitHub response is observed (#200)
	}

	// GitHub API budget, from the provider's last-seen rate-limit reading.
	// Stays -1 (unknown) until the app has made a request.
	if s.ghAppProvider != nil {
		if rl := s.ghAppProvider.RateLimitSnapshot(0); rl.Seen {
			snap.GitHubRateRemaining = rl.Remaining
		}
	}

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	snap.HeapAllocBytes = mem.HeapAlloc
	snap.HeapSysBytes = mem.HeapSys
	snap.NumGC = mem.NumGC

	// The disk the repo caches are on (decision 5 of
	// docs/design/2026-11-15-no-volume.md): every write runs there, so a
	// full disk refuses every push.
	disk := existingDir(s.cfg.Storage.CoreFolder())
	if total, free, err := health.DiskUsage(disk); err == nil {
		snap.DiskTotalBytes = total
		snap.DiskFreeBytes = free
	}
	if total, free, err := health.InodeUsage(disk); err == nil {
		snap.DiskInodesTotal = total
		snap.DiskInodesFree = free
	}
	// That disk's block I/O (#306): two small procfs/cgroupfs reads, no
	// DB work.
	vio := health.ReadVolumeIO(disk)
	snap.VolumeReadOpsTotal = vio.ReadOps
	snap.VolumeWriteOpsTotal = vio.WriteOps
	snap.VolumeIOSource = vio.Source
	// The app database: its pools' use, and its size, one query on the
	// read pool.
	snap.AppDBSizeBytes = -1
	snap.AppPool = poolStat(s.sqlDB)
	snap.AppReadPool = poolStat(s.readDB)
	if sizer := cmp.Or(s.readDB, s.sqlDB); sizer != nil {
		if n, err := db.New(sizer).DatabaseSize(ctx); err == nil {
			snap.AppDBSizeBytes = n
		}
	}

	// Git subprocess governor.
	gm := s.gitGov.metrics()
	snap.GitActive = gm.Active
	snap.GitQueued = gm.Queued
	snap.GitRejectedTotal = gm.Rejected
	snap.GitCompletedTotal = gm.Completed
	snap.GitCompletedMSTotal = gm.TotalDurationMS
	// Git CPU (#306): every child this process reaps is git, so the
	// children's rusage is git's CPU, the scheduled gc included (see
	// health.ChildCPU). One getrusage call.
	if cpu, err := health.ChildCPU(); err == nil {
		snap.GitCPUMSTotal = uint64(cpu.Milliseconds())
	}

	// Repo create/import admission pool (#199).
	cim := s.createImportGov.metrics()
	snap.CreateImportActive = cim.Active
	snap.CreateImportQueued = cim.Queued
	snap.CreateImportRejectedTotal = cim.Rejected
	snap.CreateImportCompletedTotal = cim.Completed
	snap.CreateImportCompletedMSTotal = cim.TotalDurationMS

	// Pending sign-in state. A store shared by every server counts the
	// whole deployment's entries, so each server reports the same number;
	// a count that cannot be read is left at zero.
	if s.ghStates != nil {
		if n, err := s.ghStates.Len(ctx); err == nil {
			snap.OAuthPending = n
		}
		snap.SignInEvictedTotal += s.ghStates.Evicted()
	}
	if s.signups != nil {
		snap.SignInEvictedTotal += s.signups.Evicted()
	}
	if s.passkeys != nil {
		snap.SignInEvictedTotal += s.passkeys.Evicted()
	}
	if s.oidc != nil {
		snap.SignInEvictedTotal += s.oidc.pending.Evicted()
	}
	if s.ghAppStates != nil {
		if n, err := s.ghAppStates.Len(ctx); err == nil {
			snap.GHAppPending = n
		}
	}
	if s.cliHandshakes != nil {
		if n, err := s.cliHandshakes.Len(ctx); err == nil {
			snap.CLIPending = n
		}
		snap.SignInEvictedTotal += s.cliHandshakes.Evicted()
	}

	// Work queues.
	if s.webhookQueue != nil {
		if n, err := s.webhookQueue.CountPending(ctx); err == nil {
			snap.WebhookQueueDepth = n
		}
	}
	snap.MirrorQueueDepth = s.mirror.Depth() // nil-safe

	// Auth admission.
	snap.AuthRateLimitedTotal = s.cliBeginLimiter.Rejected() +
		s.cliClaimLimiter.Rejected() + s.oauthStartLimiter.Rejected() +
		s.oauthCallbackLimiter.Rejected() + s.signupCheckLimiter.Rejected() +
		s.recoveryCodeIPLimiter.Rejected() + s.recoveryCodeHandleLimiter.Rejected()
	snap.APIRateLimitedTotal = s.apiLimiter.Rejected()
	snap.SignupThrottledTotal = s.signupThrottle.Rejected() // nil-safe

	// The cache of app entities, which the hook node shares: process-wide.
	cs := s.entityCache.Stats() // nil-safe
	snap.EntityCacheHitsTotal, snap.EntityCacheMissesTotal = cs.Hits, cs.Misses
	snap.EntityCacheInvalidationsTotal, snap.EntityCacheEvictionsTotal = cs.Invalidations, cs.Evictions
	snap.EntityCacheEntries = cs.Entries

	// The live-update events sent to the other servers: the bus is
	// process-wide, so these count the hook node's publishes too.
	es := s.bus.BridgeStats() // nil-safe
	snap.EventsDroppedTotal, snap.EventsOversizedTotal = es.Dropped, es.Oversized

	// The background jobs' passes: an in-memory record, no query.
	if r, ok := s.jobs.(jobs.Reporter); ok {
		lv := r.Liveness()
		snap.Jobs = &health.Jobs{Total: lv.Jobs, Running: lv.Running,
			LongestSeconds: int64(lv.Longest.Seconds()), Stuck: lv.Stuck, PanicsTotal: lv.PanicsTotal}
	}

	// The storage core's repo caches: in-memory counters, no walk.
	if s.storageCache != nil {
		c := s.storageCache()
		snap.StorageCache = &c
	}
	// The bucket's traffic: in-memory counters too.
	if s.storageBucket != nil {
		if b, ok := s.storageBucket(); ok {
			snap.StorageBucket = &b
		}
	}

	// Sync metering (#216). Process-local counters, nil-safe: no query runs
	// here, so the 60s tick stays free of DB work.
	//
	// NOTE this node's recorded count is PARTIAL. Pushes are metered on
	// the pre-receive hook socket node (which emits no server_health), so
	// SyncOpsRecordedTotal here counts inbound mirror events only. The
	// persisted sync_usage table is the authoritative per-namespace count;
	// this metric is a rate signal for the mirror share. The THROTTLE
	// counter below is complete: refusals happen only in this node's git
	// transport.
	//
	// The push half of the split is therefore always 0 here, and is emitted
	// anyway: a field that is present and zero says "this node meters no
	// pushes", where an absent field would leave a reader guessing.
	snap.SyncOpsRecordedTotal = s.syncMeter.RecordedTotal()
	snap.SyncOpsRecordedPushTotal = s.syncMeter.RecordedPushTotal()
	snap.SyncOpsRecordedMirrorTotal = s.syncMeter.RecordedMirrorTotal()
	snap.SyncOpsThrottledTotal = s.syncMeter.ThrottledTotal()

	// Reconcile backstop: how many terminal checks the poll has landed that the
	// webhook path missed. Nil-safe through the poller (BackfillTotal returns 0
	// when no counter is wired).
	if s.ghPoller != nil {
		snap.CheckBackfillTotal = s.ghPoller.BackfillTotal()
	}

	return snap
}

// healthHost names this server process for server_health: its Railway
// replica, else the machine's hostname.
func healthHost() string {
	if id := os.Getenv("RAILWAY_REPLICA_ID"); id != "" {
		return id
	}
	h, _ := os.Hostname()
	return h
}

// poolStat is an app pool's use for the health snapshot; zero for none.
func poolStat(sqlDB *sql.DB) health.PoolStat {
	if sqlDB == nil {
		return health.PoolStat{}
	}
	st, ok := db.Stats(sqlDB)
	if !ok {
		return health.PoolStat{}
	}
	return health.PoolStat{InUse: st.InUse, Acquires: st.Acquires, Queued: st.Queued, QueuedMS: st.QueuedMS, QueueTimeouts: st.QueueTimeouts}
}
