package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// The status table names every repo with its state and times, and lists
// under it why each one that is not matching is not; a repo known by id
// only is shown by its id. The pause, an unlinked bucket and deletes off
// each get a line of their own.
func TestRenderStorageReport(t *testing.T) {
	now := time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)
	rep := &gitserver.StorageReport{
		Mode: "core", Ready: true, Linked: true, DeletesOn: true,
		Repos: []gitserver.StorageRepo{
			{Repo: gitserver.RepoIDFor("01J", "dev", "site"), State: gitserver.StorageMatching, Refs: 9, Version: 4,
				LastCheck: now.Add(-time.Minute)},
			{Repo: gitserver.RepoIDFor("01K", "dev", "api"), State: gitserver.StorageMismatched, Reason: "connectivity check: missing object",
				CheckError: "connectivity check: missing object"},
			{Repo: gitserver.RepoID{ID: "01M"}, State: gitserver.StorageDeleted, Reason: "marked deleted in the truth"},
		},
		Core: &gitserver.StorageCoreState{Holder: "host-d1"},
	}
	var b bytes.Buffer
	renderStorageReport(&b, rep, now)
	out := b.String()
	for _, want := range []string{
		"dev/site", "matching", "1m0s ago", "never",
		"dev/api (mismatched): connectivity check: missing object",
		"01M (deleted): marked deleted in the truth",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "failing check: connectivity check") {
		t.Errorf("the check error is printed twice:\n%s", out)
	}
	if n := notMatching(rep.Repos); n != 1 {
		t.Errorf("notMatching = %d; want 1 (deleted repos do not count)", n)
	}

	b.Reset()
	rep.DeletesPause = &gitserver.StoragePause{Paused: true, At: now.Add(-time.Minute), By: "ops",
		Reason: "restoring Postgres"}
	renderStorageReport(&b, rep, now)
	if !strings.Contains(b.String(), "\nDELETES PAUSED since 1m0s ago by ops: restoring Postgres\n") {
		t.Errorf("the pause has no line of its own:\n%s", b.String())
	}

	b.Reset()
	rep.DeletesPause, rep.Linked, rep.LinkError = nil, false, "repocache: not linked: run gsadmin storage bind"
	renderStorageReport(&b, rep, now)
	if !strings.Contains(b.String(), "\nNOT LINKED: every delete is refused until `gsadmin storage bind`") {
		t.Errorf("an unlinked bucket has no line of its own:\n%s", b.String())
	}

	b.Reset()
	rep.DeletesOn = false
	renderStorageReport(&b, rep, now)
	if !strings.Contains(b.String(), "\ndeletes off (this deployment)") {
		t.Errorf("deletes off has no line of its own:\n%s", b.String())
	}

	b.Reset()
	renderPending(&b, &gitserver.StoragePending{Sweep: []string{"repos/r/packs/a.pack", "repos/r/packs/a.idx"},
		Tombstones: []string{"r/old"}, Purge: map[string]int{"gone": 4}, Files: 8})
	for _, want := range []string{"pending deletions: 8 files", "orphan sweep: 2 files", "    repos/r/packs/a.pack",
		"tombstone cleanup: 1 replaced packs", "purge: 1 repos", "    gone (4 files)"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("pending lacks %q:\n%s", want, b.String())
		}
	}

	b.Reset()
	renderStorageReport(&b, &gitserver.StorageReport{Mode: "off"}, now)
	if !strings.Contains(b.String(), "storage: off") {
		t.Errorf("off report: %s", b.String())
	}
	// A core report from a server before the core's view says so.
	b.Reset()
	renderStorageReport(&b, &gitserver.StorageReport{Mode: "core"}, now)
	if out := b.String(); !strings.Contains(out, "storage core: on: Postgres and the bucket are the truth") ||
		!strings.Contains(out, "do not read the core") {
		t.Errorf("core report: %s", out)
	}
}

// The status reads the core's view: its holder, leases, replays, caches
// and scheduled runs, then the repos with the pushes waiting for their
// replay.
func TestRenderStorageCoreReport(t *testing.T) {
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	rep := &gitserver.StorageReport{
		Mode: "core", Ready: true, Linked: true, DeletesOn: true,
		Repos: []gitserver.StorageRepo{
			{Repo: gitserver.RepoIDFor("01J", "dev", "site"), State: gitserver.StorageMatching, Refs: 9, Version: 4,
				LastCheck: now.Add(-time.Minute), LastFullCheck: now.Add(-time.Hour)},
			{Repo: gitserver.RepoIDFor("01K", "dev", "api"), State: gitserver.StorageMismatched, Refs: 3, Version: 8,
				Reason: "connectivity check: objstore: not found", CheckError: "connectivity check: objstore: not found"},
			{Repo: gitserver.RepoIDFor("01L", "dev", "web"), State: gitserver.StorageBehind, PendingPushes: 2,
				Reason: "2 pushes wait for their replay (their post-receive work never ran), the oldest since 2026-11-08T11:40:00Z"},
		},
		Core: &gitserver.StorageCoreState{Holder: "host-d1", LeasesHeld: 2, LeasesOurs: 1, LeasesExpired: 1,
			Replays: gitserver.StorageReplays{Waiting: 2, Repos: 1, Oldest: now.Add(-20 * time.Minute)},
			Cache:   gitserver.StorageCache{Bytes: 3 << 20, Budget: 1 << 30, Repos: 2, Evictions: 1, EvictedBytes: 1 << 20},
			Schedules: []gitserver.StorageSchedule{{Job: "audit", LastRun: now.Add(-2 * time.Hour)}, {Job: "full_check"},
				{Job: "orphan_sweep", LastRun: now.Add(-time.Hour)}}},
	}
	var b bytes.Buffer
	renderStorageReport(&b, rep, now)
	out := b.String()
	for _, want := range []string{
		"storage core: on: Postgres and the bucket are the truth",
		"this server writes as host-d1; leases held 2 (1 this server's), 1 expired",
		"replays: 2 pushes of 1 repo wait for their replay (their post-receive work never ran), the oldest since 20m0s ago",
		"caches: 3.0 MB in 2 repos, of a 1.0 GB budget; 1 evicted (1.0 MB) since the server started",
		"last runs: audit 2h0m0s ago, full check never, orphan sweep 1h0m0s ago",
		"WAITING REPLAY", "0 pushes", "2 pushes",
		"dev/api (mismatched): connectivity check: objstore: not found",
		"dev/web (behind): 2 pushes wait for their replay",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("core status lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "do not read the core") {
		t.Errorf("the core's status says it is not read:\n%s", out)
	}
	if n := notMatching(rep.Repos); n != 2 {
		t.Errorf("notMatching = %d; want 2", n)
	}
	// One push in one repo reads in the singular.
	b.Reset()
	rep.Core.Replays.Waiting, rep.Repos[2].PendingPushes, rep.Core.Cache.Repos = 1, 1, 1
	renderStorageReport(&b, rep, now)
	for _, want := range []string{"replays: 1 push of 1 repo waits for its replay (its post-receive work never ran), made 20m0s ago",
		"in 1 repo, of a", "1 push "} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("core status lacks %q:\n%s", want, b.String())
		}
	}
}
