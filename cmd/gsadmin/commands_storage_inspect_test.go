package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gsadmin/adminclient"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

func wantAll(t *testing.T, what, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("%s lacks %q:\n%s", what, want, out)
		}
	}
}

// explain prints the state and why, then one line per part (checks,
// lease, packs, replays, deletes), and each problem with the command to
// run and the guide section; -v adds the tables behind it.
func TestRenderExplain(t *testing.T) {
	now := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)
	repo := gitserver.RepoIDFor("01J", "dev", "site")
	e := &gitserver.StorageExplain{
		Mode: "core", Ready: true, Stored: true, DefaultBranch: "main",
		Status: gitserver.StorageRepo{Repo: repo, State: gitserver.StorageMismatched, Reason: "connectivity check: missing object",
			CheckError: "connectivity check: missing object", Refs: 9, Version: 4},
		Checks:  gitserver.StorageCheckRecord{Generation: 1, HasPassed: true, PassedVersion: 4, PassedAt: now.Add(-2 * time.Minute)},
		Lease:   &gitserver.StorageLease{Holder: "host-1", Epoch: 7, Expires: now.Add(-time.Minute), Ours: false},
		Packs:   gitserver.StoragePackCounts{Live: 2, LiveBytes: 2048, Files: 5, Unrecorded: []string{"repos/01J/packs/x.pack"}},
		Pause:   &gitserver.StoragePause{Paused: true, At: now.Add(-time.Hour), By: "ops", Reason: "drill"},
		Replays: []gitserver.StoragePendingPush{{ID: "01P", Created: now.Add(-time.Minute), Refs: []string{"refs/heads/main 111 -> 222"}}},
		Problems: []gitserver.StorageProblem{{Severity: "fail", Code: "check_failed", Repo: repo, What: "The connectivity check failed.",
			Fix: "gsadmin storage check dev/site", Guide: "docs/guides/cloud-storage/README.md#an-integrity-check-failed"}},
	}
	var b bytes.Buffer
	renderExplain(&b, e, now)
	wantAll(t, "explain", b.String(),
		"dev/site (01J): MISMATCHED", "why: connectivity check: missing object",
		"version 4, default branch main; 9 refs in the truth",
		"15-minute check: passed 2m0s ago (version 4); full check: never passed; failed checks ever: 1",
		"lease: held by host-1 (another server), epoch 7, EXPIRED 1m0s ago",
		"packs: 2 live (2.0 KB), 0 replaced (0 B); 5 bucket files, 1 unrecorded; 0 unfinished uploads",
		"replays: 1 push waits for its replay (its post-receive work never ran)", "01P, made 1m0s ago: refs/heads/main 111 -> 222",
		"deletes: PAUSED since 1h0m0s ago by ops: drill",
		"FAIL  dev/site: The connectivity check failed.", "run:  gsadmin storage check dev/site",
		"read: docs/guides/cloud-storage/README.md#an-integrity-check-failed")
	if strings.Contains(b.String(), "REFS (") {
		t.Errorf("explain without -v printed the detail:\n%s", b.String())
	}

	e.Detail = &gitserver.StorageExplainDetail{
		Refs:  []gitserver.StorageRefRow{{Name: "refs/heads/main", Target: "0123456789abcdef", Version: 4}, {Name: "refs/heads/old", Version: 3}},
		Packs: []gitserver.StoragePackRow{{File: strings.Repeat("a", 40) + "-01JULID", Seq: 4, Bytes: 100, Objects: 3, ReplacedBy: strings.Repeat("b", 40) + "-01KULID", ReplacedSwap: 2}},
		Files: []gitserver.StorageBucketFile{{Key: "repos/01J/packs/x.pack", Size: 10, Account: gitserver.FileUnrecorded}},
	}
	b.Reset()
	renderExplain(&b, e, now)
	wantAll(t, "explain -v", b.String(),
		"REFS (2)", "refs/heads/old", "(tombstone)", "PACK ROWS (1)", "bbbbbbbbbbbb-01KULID", "BUCKET FILES (1)", "UNRECORDED",
		"generation 1; passed_version 4, passed_swaps 0", "full_swaps NULL")
	if n := failing(e.Problems); n != 1 {
		t.Errorf("failing = %d", n)
	}
}

// doctor prints a verdict, each check, and each problem with its fix.
func TestRenderDoctor(t *testing.T) {
	var b bytes.Buffer
	renderDoctor(&b, &gitserver.StorageDoctor{Mode: "core", Ready: true,
		Checks: []gitserver.StorageDoctorCheck{{Name: "postgres reachable", OK: true, Detail: "answers"}, {Name: "deletes allowed", OK: false, Detail: "paused by ops: drill"}},
		Problems: []gitserver.StorageProblem{{Severity: "warn", Code: "deletes_paused", What: "Deletes are paused.", Fix: "gsadmin storage resume-deletes",
			Guide: "docs/guides/cloud-storage/README.md#deletes-are-paused"}}})
	wantAll(t, "doctor", b.String(), "storage doctor: NOT HEALTHY; 2 checks, 1 failed, 1 problems",
		"ok    postgres reachable  answers", "FAIL  deletes allowed     paused by ops: drill",
		"WARN  Deletes are paused.", "run:  gsadmin storage resume-deletes")
	b.Reset()
	renderDoctor(&b, &gitserver.StorageDoctor{Mode: "core", Ready: true, Checks: []gitserver.StorageDoctorCheck{{Name: "x", OK: true}}})
	wantAll(t, "healthy doctor", b.String(), "storage doctor: healthy; 1 checks, 0 failed, 0 problems")
}

// history prints each version with the refs it set and when, then the
// events and what it cannot show.
func TestRenderHistory(t *testing.T) {
	now := time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)
	at := now.Add(-time.Hour)
	var b bytes.Buffer
	renderHistory(&b, &gitserver.StorageHistory{Repo: gitserver.RepoIDFor("01J", "dev", "site"), Version: 5,
		Versions: []gitserver.StorageVersion{
			{Version: 5, At: at, Checked: true, Moves: []gitserver.StorageRefMove{
				{Ref: "refs/heads/main", New: "2222222222222222", At: at},
				{Ref: "refs/heads/gone", At: at},
			}, Packs: []gitserver.StoragePackRow{{File: strings.Repeat("c", 40) + "-01X", Objects: 4, Bytes: 4096}}},
		},
		Events: []gitserver.StorageEvent{{At: at, Kind: "pause", Detail: "deletes paused by ops", Source: "storage_guard"}},
		Notes:  []string{"No move has an old value or a writer."}}, now)
	wantAll(t, "history", b.String(), "dev/site (01J): version 5", "version 5", "[last passing check]",
		"refs/heads/main", "222222222222", "refs/heads/gone", "deleted",
		"pack cccccccccccc-01X: 4 objects, 4.0 KB", "events:", "pause", "(storage_guard)",
		"what this cannot show:", "  - No move has an old value or a writer.")
}

// A server older than the views answers a bare 404; an unknown repo's
// 404 carries its code and stays as it is.
func TestInspectHint(t *testing.T) {
	old := inspectHint(&adminclient.APIError{Status: 404})
	if old == nil || !strings.Contains(old.Error(), "from before them") {
		t.Fatalf("old server: %v", old)
	}
	repo := &adminclient.APIError{Status: 404, Code: "repo_not_found", Message: "no such repo"}
	if got := inspectHint(repo); got != error(repo) {
		t.Fatalf("unknown repo: %v", got)
	}
	if got := inspectHint(&adminclient.APIError{Status: 409, Code: "storage_off"}); got == nil || !strings.Contains(got.Error(), "no storage view") {
		t.Fatalf("storage off: %v", got)
	}
}
