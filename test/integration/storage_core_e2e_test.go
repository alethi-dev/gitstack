//go:build integration && storagee2e

package integration_test

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
)

// TestStorageCoreE2E is the storage core's end-to-end run
// (docs/design/2026-10-17-cloud-storage.md, step 6, the flip;
// docs/design/2026-11-15-no-volume.md; docs/operations/storage.md,
// "The storage core"). `mage storage e2e` runs it; the plain integration
// suite does not (build tag storagee2e).
//
// It starts a server on the core, the only storage, with repos, reviews,
// lands and an import. It drives every kind of write and checks after
// each that the truth (Postgres's ref rows and the bucket) holds it and
// that a repo rebuilt from the truth alone matches what the server
// serves. It wipes the caches, checks that no volume job runs and that
// nothing is written to the volume's folders, evicts the caches under a
// tiny budget, kills the server mid-push and mid-land, takes the bucket
// away, races conflicting pushes, and runs a second server over the same
// truth.
//
// Under the core the admin storage views read the truth (the core's
// view, storageview.Open): the run checks that `gsadmin storage status`,
// `check`, `explain` and `doctor` answer for every repo, that a pack
// taken from the bucket fails the check and raises the mismatch alarm in
// the server_health event (sent to a fake PostHog), and that
// `gitstack-server reviews raise-counters`, run with the server stopped,
// reads the truth and not the volume. Elsewhere it reads the truth with
// refstore directly and finds repo ids with `gitstack-server dev
// repo-path`.
func TestStorageCoreE2E(t *testing.T) {
	e := newStorageE2E(t)
	ctx := context.Background()

	// ---- Data to start from.
	e.step("core: repos, a reviewed and partly landed stack, an import")
	alpha := e.createRepo("alpha")
	beta := e.createRepo("beta")
	// retired is deleted below.
	retired := e.createRepo("retired")
	clone := e.clone(alpha)
	e.git(clone, "checkout", "-q", "-b", "feat")
	for i := 1; i <= 3; i++ {
		e.commit(clone, fmt.Sprintf("r%d.txt", i), fmt.Sprintf("r%d\n", i), fmt.Sprintf("R%d commit", i))
	}
	r1 := e.reviewCreate(clone, "HEAD~3..HEAD~2", "R1")
	e.reviewCreate(clone, "HEAD~2..HEAD~1", "R2")
	r3 := e.reviewCreate(clone, "HEAD~1..HEAD", "R3")
	e.gs(clone, "push")
	e.gs(clone, "submit", r1, "--squash")
	e.api("POST", "/repos/owner/alpha/reviews/"+r3+"/submit", map[string]any{
		"ops": []map[string]any{{"op": "comment_created", "body": "looks right", "anchor": map[string]any{"kind": "review"}}},
	}, nil)
	betaClone := e.clone(beta)
	e.git(betaClone, "checkout", "-q", "-b", "plain")
	e.commit(betaClone, "plain.txt", "plain\n", "a plain branch")
	e.gs(betaClone, "push")
	e.fakeGitHubRepo("ghorg", "imported")
	var imp struct {
		CloneURL string `json:"clone_url"`
	}
	e.api("POST", "/repos/import/github", map[string]any{"github_owner": "ghorg", "github_repo": "imported"}, &imp)
	imported := e.repoFromCloneURL(imp.CloneURL)

	repos := []gitserver.RepoID{alpha, beta, retired, imported}
	for _, repo := range repos {
		e.verifyTruth(repo)
	}
	r3Diff := e.gs(clone, "review", "diff", r3)
	e.logf("%d repos: the truth holds each as the server serves it", len(repos))

	// ---- Every kind of write under the core.
	e.step("core: push to an existing branch")
	e.git(betaClone, "checkout", "-q", "plain")
	e.commit(betaClone, "plain2.txt", "plain 2\n", "a second commit on plain")
	e.gs(betaClone, "push")
	e.wantRef(beta, "refs/heads/plain", e.head(betaClone))

	e.step("core: a new branch")
	e.git(betaClone, "checkout", "-q", "-b", "topic")
	e.commit(betaClone, "topic.txt", "topic\n", "a topic branch")
	e.git(betaClone, "push", "-q", "origin", "topic")
	e.wantRef(beta, "refs/heads/topic", e.head(betaClone))

	e.step("core: a force push")
	e.git(betaClone, "commit", "-q", "--amend", "-m", "the topic branch, rewritten")
	e.git(betaClone, "push", "-q", "--force", "origin", "topic")
	e.wantRef(beta, "refs/heads/topic", e.head(betaClone))

	e.step("core: a branch delete")
	e.git(betaClone, "push", "-q", "origin", "--delete", "topic")
	e.wantRef(beta, "refs/heads/topic", "")

	e.step("core: gs review push, amend and stack")
	stack := e.clone(alpha)
	e.git(stack, "checkout", "-q", "-b", "core-stack")
	for i := 1; i <= 3; i++ {
		e.commit(stack, fmt.Sprintf("core%d.txt", i), fmt.Sprintf("core %d\n", i), fmt.Sprintf("core commit %d", i))
	}
	c1 := e.reviewCreate(stack, "HEAD~3..HEAD~2", "core 1")
	c2 := e.reviewCreate(stack, "HEAD~2..HEAD~1", "core 2")
	c3 := e.reviewCreate(stack, "HEAD~1..HEAD", "core 3")
	e.gs(stack, "push")
	e.wantRef(alpha, "refs/heads/core-stack", e.head(stack))
	e.wantRef(alpha, "refs/gitstack/reviews/"+c3+"/patchsets/1", e.head(stack))
	e.gs(stack, "checkout", c1)
	writeFile(t, stack, "core1.txt", "core 1 amended\n")
	e.gs(stack, "add", "core1.txt")
	e.gs(stack, "amend", "-m", "core commit 1, amended")
	e.gs(stack, "push")
	e.gs(stack, "top")
	e.wantRef(alpha, "refs/heads/core-stack", e.head(stack))
	e.wantRefSet(alpha, "refs/gitstack/reviews/"+c1+"/patchsets/2")

	e.step("core: land the bottom review, then a stacked land of the rest")
	mainBefore := e.ref(alpha, "refs/heads/main")
	e.gs(stack, "submit", c1, "--squash")
	e.wantReview(alpha, c1, "landed")
	if e.ref(alpha, "refs/heads/main") == mainBefore {
		t.Fatalf("main did not move with %s's land", c1)
	}
	e.verifyTruth(alpha)
	e.gs(stack, "submit", c3)
	e.wantReview(alpha, c2, "landed")
	e.wantReview(alpha, c3, "landed")
	e.verifyTruth(alpha)
	e.logf("main %s after the stacked land of %s and %s", e.ref(alpha, "refs/heads/main"), c2, c3)

	e.step("core: create a repo")
	gamma := e.createRepo("gamma")
	e.wantRefSet(gamma, "refs/heads/main")

	e.step("core: import a repo, then pull a new commit from GitHub")
	gh := e.fakeGitHubRepo("ghorg", "imported2")
	e.api("POST", "/repos/import/github", map[string]any{"github_owner": "ghorg", "github_repo": "imported2"}, &imp)
	imported2 := e.repoFromCloneURL(imp.CloneURL)
	e.verifyTruth(imported2)
	newTip := e.fakeGitHubCommit(gh, "pulled.txt")
	e.api("POST", "/repos/"+imported2.String()+"/pull", map[string]any{}, nil)
	e.wantRef(imported2, "refs/heads/main", newTip)

	e.step("core: delete a repo")
	doomed := e.createRepo("doomed")
	e.verifyTruth(doomed)
	e.api("DELETE", "/repos/"+doomed.String(), nil, nil)
	if st, err := e.truth().State(ctx, doomed.ID); err != nil || !st.Deleted {
		t.Fatalf("%s after its delete: %+v %v", doomed, st, err)
	}
	if out, err := e.tryGit("", "ls-remote", e.url+"/"+doomed.String()+".git"); err == nil {
		t.Fatalf("ls-remote of the deleted %s worked:\n%s", doomed, out)
	}
	e.logf("%s is marked deleted in the truth and reads as not found", doomed)
	e.api("DELETE", "/repos/"+retired.String(), nil, nil)
	if st, err := e.truth().State(ctx, retired.ID); err != nil || !st.Deleted {
		t.Fatalf("%s after its delete: %+v %v", retired, st, err)
	}
	e.logf("%s is deleted in the truth", retired)

	// ---- The volume and the caches are disposable.
	e.step("core: wipe every cache while the server is stopped")
	live := []gitserver.RepoID{alpha, beta, imported, gamma, imported2}
	snaps := map[string]coreSnapshot{}
	for _, repo := range live {
		snaps[repo.ID] = e.snapshot(repo, e.cacheDir(repo))
	}
	e.kill()
	if err := os.RemoveAll(filepath.Join(e.scratch, "core", "cache")); err != nil {
		t.Fatal(err)
	}
	e.start()
	for _, repo := range live {
		e.sameSnapshot(repo, snaps[repo.ID], e.snapshot(repo, e.cacheDir(repo)))
	}
	if got := e.gs(clone, "review", "diff", r3); got != r3Diff {
		t.Fatalf("R3's diff after the wipe differs:\n%s\nwas\n%s", got, r3Diff)
	}
	fresh := e.clone(alpha)
	e.git(fresh, "checkout", "-q", "-b", "after-wipe")
	e.commit(fresh, "wipe.txt", "after the wipe\n", "a push after the wipe")
	e.gs(fresh, "push")
	e.wantRef(alpha, "refs/heads/after-wipe", e.head(fresh))
	for _, repo := range live {
		if _, err := os.Stat(e.volumeDir(repo)); !os.IsNotExist(err) {
			t.Fatalf("the core made %s's volume folder: %v", repo, err)
		}
	}
	e.logf("every repo reads as before from the truth alone and takes pushes, and none has a volume folder")

	// ---- No volume job runs, and the caches are evicted and refilled.
	e.step("core: no volume job runs; nothing warns of repos with no volume folder")
	for _, l := range strings.Split(e.proc.log.all(), "\n") {
		for _, job := range []string{"repo layout migration", "scheduled gc", "scratch sweep", "hook backfill"} {
			if strings.Contains(l, job) {
				t.Fatalf("a volume job ran under the core (%q):\n%s", job, l)
			}
		}
	}
	e.logf("no repo has a volume folder, and no volume job ran or warned")

	// ---- The admin storage views, the health reading and the repair read the truth.
	e.step("core: gsadmin storage status, check, explain and doctor read the truth")
	coreRep := e.status()
	if coreRep.Mode != "core" || !coreRep.Ready || coreRep.Core == nil || coreRep.Core.Holder == "" {
		t.Fatalf("the core's status: %+v", coreRep)
	}
	for _, repo := range live {
		st := coreRepoStatus(t, coreRep, repo)
		if st.State != gitserver.StorageMatching || st.Refs != len(e.rows(repo)) || st.Version == 0 {
			t.Fatalf("%s under the core: %+v (the truth has %d refs)", repo, st, len(e.rows(repo)))
		}
	}
	adminOut := e.gsadmin("storage", "status")
	for _, want := range []string{"storage core: on", "WAITING REPLAY", alpha.String(), "replays: no push waits for its replay"} {
		if !strings.Contains(adminOut, want) {
			t.Fatalf("gsadmin storage status under the core lacks %q:\n%s", want, adminOut)
		}
	}
	e.logf("%s", adminOut)
	adminOut = e.gsadmin("storage", "check")
	if strings.Count(adminOut, "matching") < len(live) {
		t.Fatalf("gsadmin storage check under the core:\n%s", adminOut)
	}
	e.gsadmin("storage", "check", "--full", alpha.String())
	if out := e.gsadmin("storage", "explain", alpha.String()); !strings.Contains(out, "refs in the truth") || !strings.Contains(out, "MATCHING") {
		t.Fatalf("gsadmin storage explain under the core:\n%s", out)
	}
	doctor, _ := e.tryGsadmin("storage", "doctor")
	if !strings.Contains(doctor, "pending pushes replayed") || strings.Contains(doctor, "no failing copies") {
		t.Fatalf("gsadmin storage doctor under the core:\n%s", doctor)
	}
	e.logf("status, check, explain and doctor answer for every repo from the truth")

	e.step("core: a pack gone from the bucket fails the check and raises the mismatch alarm in server_health")
	ph := startFakePostHog(t)
	// Only a hosted server sends analytics; plan enforcement, which hosted
	// turns on, stays off as in mage's hosted sandbox.
	e.restart("GITSTACK_HOSTED=true", "GITSTACK_PLAN_ENFORCE=false",
		"GITSTACK_POSTHOG_API_KEY=phc_storage_e2e", "GITSTACK_POSTHOG_HOST="+ph.url())
	packs, err := e.truth().PackRows(ctx, beta.ID)
	if err != nil || len(packs) == 0 {
		t.Fatalf("beta's packs: %v %v", packs, err)
	}
	key := repocache.PackKey(beta.ID, packs[len(packs)-1].File, ".pack")
	bucket := e.bucket()
	saved := e.readObject(bucket, key)
	if err := bucket.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	adminOut, err = e.tryGsadmin("storage", "check", beta.String())
	if err == nil || !strings.Contains(adminOut, "mismatched") || !strings.Contains(adminOut, "connectivity check") {
		t.Fatalf("a check with %s gone: %v\n%s", key, err, adminOut)
	}
	e.logf("%s", adminOut)
	ev := ph.waitFor(t, "a server_health event with the mismatch alarm", 3*time.Minute, func(p map[string]any) bool {
		alarm, _ := p["storage_alarm"].(string)
		return p["storage_mode"] == "core" && slices.Contains(strings.Split(alarm, ","), "mismatch")
	})
	if ev["storage_mismatched_repos"] != float64(1) || ev["storage_replays_waiting"] != float64(0) || ev["storage_down"] != float64(0) {
		t.Fatalf("the server_health event: %v", ev)
	}
	if _, ok := ev["storage_queue_depth"]; ok {
		t.Fatalf("the core's event carries the shadow's queue: %v", ev)
	}
	e.logf("server_health: storage_alarm %q, storage_mismatched_repos %v", ev["storage_alarm"], ev["storage_mismatched_repos"])
	if err := bucket.Put(ctx, key, bytes.NewReader(saved), int64(len(saved)), objstore.SumOf(saved)); err != nil {
		t.Fatal(err)
	}
	e.gsadmin("storage", "check", beta.String())
	ph.waitFor(t, "a server_health event with the alarm cleared", 3*time.Minute, func(p map[string]any) bool {
		return p["storage_mode"] == "core" && p["storage_alarm"] == "" && p["storage_mismatched_repos"] == float64(0)
	})
	e.logf("with the pack put back the check passes and the next event carries no alarm")

	e.step("core: reviews raise-counters, with the server stopped, reads the truth and not the volume")
	e.kill()
	raise := exec.Command(binServer, "reviews", "raise-counters", "--all")
	raise.Env = append([]string{}, e.baseEnv...)
	raised, err := raise.CombinedOutput()
	if err != nil {
		t.Fatalf("reviews raise-counters under the core: %v\n%s", err, raised)
	}
	e.logf("%s", raised)
	for _, repo := range live {
		if !strings.Contains(string(raised), repo.String()+": counters raised to R") {
			t.Fatalf("raise-counters did not raise %s:\n%s", repo, raised)
		}
	}
	var next int
	if _, err := fmt.Sscanf(lineWith(string(raised), alpha.String()+": "), alpha.String()+": counters raised to R%d", &next); err != nil || next < reviewNumber(c3) {
		t.Fatalf("alpha's counter %d is not up to %s:\n%s", next, c3, raised)
	}
	if _, err := os.Stat(e.volumeDir(alpha)); !os.IsNotExist(err) {
		t.Fatalf("raise-counters made alpha's volume folder: %v", err)
	}
	e.start()
	e.waitLeaseFree(alpha)
	e.verifyTruth(alpha)
	e.logf("every live repo raised from the truth, alpha (no volume folder) up to %s, and its lease is free", c3)

	e.step("core: under a tiny cache budget, idle caches are evicted and reads and writes refill them from the truth")
	served := map[string]map[string]string{}
	for _, repo := range live {
		served[repo.ID] = e.lsRemote(e.url, repo)
	}
	e.restart("GITSTACK_STORAGE_CACHE_BUDGET=1KiB")
	e.waitLog(coreEvictedLine)
	e.waitFor("some caches evicted", time.Minute, func() bool { return len(e.cacheFolders()) < len(live) })
	// One of the repos created here (not an import, whose branches follow
	// GitHub), whose cache the budget evicted.
	var gone gitserver.RepoID
	e.waitFor("an evicted cache of beta, gamma or alpha", time.Minute, func() bool {
		for _, repo := range []gitserver.RepoID{beta, gamma, alpha} {
			if _, err := os.Stat(e.cacheDir(repo)); os.IsNotExist(err) {
				gone = repo
				return true
			}
		}
		return false
	})
	e.logf("the eviction pass at start left %d of %d caches; %s's is gone", len(e.cacheFolders()), len(live), gone)
	evictions, bigFills := e.logCount(coreEvictedLine), e.logCount(coreBigFillLine)
	for _, repo := range live {
		got := e.lsRemote(e.url, repo)
		if d := repocache.DiffRefs(served[repo.ID], got, "before", "now"); len(d) > 0 {
			t.Fatalf("%s reads differently after its eviction:\n  %s", repo, strings.Join(d, "\n  "))
		}
		rows := e.rows(repo)
		for name, oid := range got {
			if rows[name] != oid {
				t.Fatalf("%s: %s advertised %s, the truth has %q", repo, name, oid, rows[name])
			}
		}
	}
	refill := e.clone(gone)
	e.git(refill, "fsck", "--no-progress")
	e.git(refill, "checkout", "-q", "-b", "after-evict")
	e.commit(refill, "evict.txt", "after an eviction\n", "a push to an evicted repo")
	e.git(refill, "push", "-q", "origin", "after-evict")
	e.waitFor(gone.String()+" refs/heads/after-evict in the truth", 30*time.Second, func() bool {
		return e.ref(gone, "refs/heads/after-evict") == e.head(refill)
	})
	if got := e.lsRemote(e.url, gone)["refs/heads/after-evict"]; got != e.head(refill) {
		t.Fatalf("%s serves after-evict at %q, the push wrote %s", gone, got, e.head(refill))
	}
	// Each fill past the budget either made room (an eviction pass) or,
	// bigger than the whole 1 KiB budget, evicted nothing.
	if n, big := e.logCount(coreEvictedLine), e.logCount(coreBigFillLine); n <= evictions && big <= bigFills {
		t.Fatalf("no fill past the budget made room or said it is bigger than the budget (%d eviction lines, %d big fills)", n, big)
	}
	e.logf("every repo reads as before, and a clone and a push of the evicted %s refilled it from the truth (%d eviction passes, %d fills bigger than the budget)",
		gone, e.logCount(coreEvictedLine), e.logCount(coreBigFillLine))

	// ---- Crashes.
	e.step("core: kill the server mid-push, before the commit step commits")
	e.restart("GITSTACK_STORAGE_STALL_AFTER_UPLOAD=60s")
	crash := e.clone(beta)
	e.git(crash, "checkout", "-q", "-b", "crash")
	e.commit(crash, "crash.txt", "crash\n", "this push is killed")
	rowsBefore := e.rows(beta)
	push := e.background(crash, "git", "push", "-q", "origin", "crash")
	e.waitLogCount(coreStallLine, 1)
	e.kill()
	push.wait()
	if got := e.rows(beta); !sameRefs(got, rowsBefore) {
		t.Fatalf("the killed push moved refs: %v", repocache.DiffRefs(rowsBefore, got, "before", "after"))
	}
	e.start()
	e.waitLeaseFree(beta)
	e.verifyTruth(beta)
	e.git(crash, "push", "-q", "origin", "crash")
	e.wantRef(beta, "refs/heads/crash", e.head(crash))
	e.logf("the killed push moved no ref; the restarted server freed the lease and took the push again")

	e.step("core: kill the server mid-push, after receive-pack committed and before post-receive's writes")
	half := e.clone(alpha)
	e.git(half, "checkout", "-q", "-b", "half")
	e.git(half, "push", "-q", "origin", "half")
	e.commit(half, "half.txt", "half\n", "this push's post-receive is killed")
	hr := e.reviewCreateNoPush(half, "half")
	e.restart("GITSTACK_STORAGE_STALL_AFTER_UPLOAD=60s")
	push = e.background(half, binGS, "push")
	e.waitLogCount(coreStallLine, 1)
	// The first commit step is receive-pack's: let it commit, and kill the
	// server in the next one, post-receive's.
	e.waitLogCount(coreStallLine, 2)
	e.kill()
	push.wait()
	rows := e.rows(alpha)
	if rows["refs/heads/half"] != e.head(half) {
		t.Fatalf("receive-pack's transaction did not commit before the kill: refs/heads/half = %q", rows["refs/heads/half"])
	}
	st, err := e.truth().State(ctx, alpha.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !st.PendingPushes {
		t.Fatal("no pending push at the kill: the kill missed the window between receive-pack's commit and post-receive's work")
	}
	e.logf("killed after receive-pack committed: refs/heads/half %s, pending pushes %v, %s's pin %q",
		rows["refs/heads/half"], st.PendingPushes, hr, rows["refs/gitstack/reviews/"+hr+"/patchsets/1"])
	e.start()
	e.waitPendingDone(alpha)
	e.wantRef(alpha, "refs/gitstack/reviews/"+hr+"/patchsets/1", e.head(half))
	e.wantReview(alpha, hr, "open")
	e.logf("after the restart the pending push was replayed: %s has patchset 1", hr)

	e.step("core: kill the server mid-land before the truth took main; the land is discarded whole")
	land := e.clone(alpha)
	e.git(land, "checkout", "-q", "-b", "land-crash")
	e.commit(land, "l1.txt", "l1\n", "land crash 1")
	e.commit(land, "l2.txt", "l2\n", "land crash 2")
	l1 := e.reviewCreate(land, "HEAD~2..HEAD~1", "land crash 1")
	l2 := e.reviewCreate(land, "HEAD~1..HEAD", "land crash 2")
	e.gs(land, "push")
	e.restart("GITSTACK_STORAGE_STALL_AFTER_UPLOAD=60s")
	mainBefore = e.ref(alpha, "refs/heads/main")
	sub := e.background(land, binGS, "submit", l2, "--no-wait")
	e.waitLogCount(coreStallLine, 1)
	e.kill()
	sub.wait()
	e.logf("killed mid-land; gs said:\n%s", sub.output())
	mainAtKill := e.rows(alpha)["refs/heads/main"]
	if mainAtKill != mainBefore {
		t.Fatalf("the truth's main moved before the commit step committed: %s, was %s", mainAtKill, mainBefore)
	}
	e.start()
	e.waitLandSettled(alpha, []string{l1, l2}, mainBefore)
	for _, id := range []string{l1, l2} {
		if got := e.reviewStatus(alpha, id); got != "open" {
			t.Fatalf("%s is %s after a land killed before its commit; want it open", id, got)
		}
	}
	if got := e.ref(alpha, "refs/heads/main"); got != mainBefore {
		t.Fatalf("main moved after the restart: %s, was %s", got, mainBefore)
	}
	e.logf("the killed land was discarded whole: %s and %s open, main %s", l1, l2, mainBefore)
	e.gs(land, "submit", l2)
	e.wantReview(alpha, l1, "landed")
	e.wantReview(alpha, l2, "landed")
	e.verifyTruth(alpha)

	e.step("core: kill the server mid-land after the truth took main, then land recovery finishes the land")
	land = e.clone(alpha)
	e.git(land, "checkout", "-q", "-b", "land-crash-2")
	e.commit(land, "m1.txt", "m1\n", "land crash 3")
	e.commit(land, "m2.txt", "m2\n", "land crash 4")
	m1 := e.reviewCreate(land, "HEAD~2..HEAD~1", "land crash 3")
	m2 := e.reviewCreate(land, "HEAD~1..HEAD", "land crash 4")
	e.gs(land, "push")
	e.restart("GITSTACK_STORAGE_STALL_AFTER_COMMIT=60s")
	mainBefore = e.ref(alpha, "refs/heads/main")
	sub = e.background(land, binGS, "submit", m2, "--no-wait")
	// The land's commit step committed main in Postgres; git has not
	// moved the cache's main, and the land's records are not written.
	e.waitLogCount(coreCommitStallLine, 1)
	e.kill()
	sub.wait()
	mainAtKill = e.rows(alpha)["refs/heads/main"]
	if mainAtKill == mainBefore {
		t.Fatalf("the truth's main did not move before the kill (%s)", mainBefore)
	}
	e.logf("killed mid-land with the truth's main at %s (was %s); gs said:\n%s", mainAtKill, mainBefore, sub.output())
	e.start()
	e.waitLandSettled(alpha, []string{m1, m2}, mainBefore)
	e.wantReview(alpha, m1, "landed")
	e.wantReview(alpha, m2, "landed")
	if got := e.ref(alpha, "refs/heads/main"); got != mainAtKill {
		t.Fatalf("main after the recovery is %s, not the %s the truth took", got, mainAtKill)
	}
	e.verifyTruth(alpha)
	e.logf("land recovery finished the killed land: %s and %s landed, main %s", m1, m2, mainAtKill)

	// ---- The bucket goes away.
	e.step("core: stop MinIO; reads of cached repos work, writes fail cleanly")
	rowsBefore = e.rows(beta)
	e.minio.stop(t)
	if out, err := e.tryGit("", "ls-remote", e.url+"/"+beta.String()+".git"); err != nil {
		t.Fatalf("ls-remote of a cached repo with the bucket down: %v\n%s", err, out)
	}
	read := filepath.Join(e.home, "clones", "outage-read")
	start := time.Now()
	if out, err := e.tryGit("", "clone", "-q", e.url+"/"+beta.String()+".git", read); err != nil {
		t.Fatalf("clone of a cached repo with the bucket down: %v\n%s", err, out)
	}
	e.logf("a clone of the cached beta with the bucket down took %s", time.Since(start).Round(time.Millisecond))
	out := e.clone(beta)
	e.git(out, "checkout", "-q", "-b", "outage")
	e.commit(out, "outage.txt", "outage\n", "pushed while the bucket is down")
	start = time.Now()
	msg, err := e.tryGit(out, "push", "origin", "outage")
	if err == nil {
		t.Fatalf("a push with the bucket down worked:\n%s", msg)
	}
	e.logf("the push with the bucket down failed after %s, as it should:\n%s", time.Since(start).Round(time.Millisecond), msg)
	if !strings.Contains(msg, "upload") {
		t.Fatalf("the refused push's output does not say the upload failed:\n%s", msg)
	}
	if got := e.rows(beta); !sameRefs(got, rowsBefore) {
		t.Fatalf("the refused push moved refs: %v", repocache.DiffRefs(rowsBefore, got, "before", "after"))
	}
	e.minio.start(t)
	e.git(out, "push", "-q", "origin", "outage")
	e.wantRef(beta, "refs/heads/outage", e.head(out))
	e.logf("after MinIO came back the same push worked")

	// ---- Conflicting pushes.
	e.step("core: conflicting pushes on one server; the compare-and-swap refuses the loser")
	e.restart("GITSTACK_STORAGE_STALL_AFTER_UPLOAD=5s")
	winner := e.clone(beta)
	e.git(winner, "checkout", "-q", "-b", "race")
	e.git(winner, "push", "-q", "origin", "race")
	base := e.head(winner)
	loser := e.clone(beta)
	e.git(loser, "checkout", "-q", "race")
	e.commit(loser, "loser.txt", "loser\n", "the losing push")
	e.commit(winner, "winner.txt", "winner\n", "the winning push")
	n := e.logCount(coreStallLine)
	won := e.background(winner, "git", "push", "-q", "origin", "race")
	e.waitLogCount(coreStallLine, n+1)
	res := e.rawPush(e.url, beta, "refs/heads/race", base, e.head(loser), loser)
	won.wait()
	if won.err != nil {
		t.Fatalf("the winning push failed: %v\n%s", won.err, won.output())
	}
	e.logf("the losing push, sent while the winner held the lease:\n%s", res)
	if !strings.Contains(res, "ng refs/heads/race") {
		t.Fatalf("the losing push was not refused:\n%s", res)
	}
	e.wantRef(beta, "refs/heads/race", e.head(winner))

	// ---- Two servers over one truth.
	e.step("two servers: a second process over the same Postgres and bucket")
	b := e.startPeer("b")
	defer b.stop()
	peerURL := b.url
	two := e.clone(beta)
	e.git(two, "remote", "add", "b", strings.Replace(peerURL, "http://", "http://owner:"+e.ownerToken+"@", 1)+"/"+beta.String()+".git")
	if out, err := e.tryGit(two, "ls-remote", "b", "refs/heads/race"); err != nil || !strings.Contains(out, e.ref(beta, "refs/heads/race")) {
		t.Fatalf("the second server does not read what the first wrote: %v\n%s", err, out)
	}
	e.logf("the second server (an empty volume, an empty cache) reads beta as the first wrote it")

	e.step("two servers: a push to the second waits for the first's lease, then lands")
	e.restart("GITSTACK_STORAGE_STALL_AFTER_UPLOAD=6s")
	e.git(two, "checkout", "-q", "-b", "two-a")
	e.commit(two, "two-a.txt", "a\n", "pushed to the first server")
	n = e.logCount(coreStallLine)
	first := e.background(two, "git", "push", "-q", "origin", "two-a")
	e.waitLogCount(coreStallLine, n+1)
	e.git(two, "checkout", "-q", "-b", "two-b", "origin/race")
	e.commit(two, "two-b.txt", "b\n", "pushed to the second server")
	start = time.Now()
	e.git(two, "push", "-q", "b", "two-b")
	waited := time.Since(start)
	first.wait()
	if first.err != nil {
		t.Fatalf("the first server's push failed: %v\n%s", first.err, first.output())
	}
	if waited < 2*time.Second {
		t.Fatalf("the second server's push took %s; it did not wait for the lease", waited)
	}
	e.wantRef(beta, "refs/heads/two-b", e.head(two))
	if e.ref(beta, "refs/heads/two-a") == "" {
		t.Fatal("the first server's push is lost")
	}
	e.logf("the second server's push waited %s for the lease, then landed; both pushes are in the truth", waited.Round(time.Millisecond))

	e.step("two servers: a lease held past 30 s gets the second server's push a 503")
	e.restart("GITSTACK_STORAGE_STALL_AFTER_UPLOAD=45s")
	e.git(two, "checkout", "-q", "-b", "two-c", "origin/race")
	e.commit(two, "two-c.txt", "c\n", "held on the first server")
	n = e.logCount(coreStallLine)
	held := e.background(two, "git", "push", "-q", "origin", "two-c")
	e.waitLogCount(coreStallLine, n+1)
	e.git(two, "checkout", "-q", "-b", "two-d", "origin/race")
	e.commit(two, "two-d.txt", "d\n", "refused as busy on the second server")
	start = time.Now()
	busy, err := e.tryGit(two, "push", "b", "two-d")
	if err == nil {
		t.Fatalf("the second server's push worked while the first held the lease:\n%s", busy)
	}
	e.logf("the second server's push failed after %s:\n%s", time.Since(start).Round(time.Millisecond), busy)
	if !strings.Contains(busy, "503") {
		t.Fatalf("the busy refusal is not a 503:\n%s", busy)
	}
	if e.ref(beta, "refs/heads/two-d") != "" {
		t.Fatal("the refused push moved refs/heads/two-d")
	}
	held.wait()
	if held.err != nil {
		t.Fatalf("the held push failed: %v\n%s", held.err, held.output())
	}
	e.git(two, "push", "-q", "b", "two-d")
	e.wantRef(beta, "refs/heads/two-d", e.head(two))
	e.wantRef(beta, "refs/heads/two-c", e.git(two, "rev-parse", "two-c"))

	e.step("two servers: a stale push to the second, sent while the first holds the lease, is refused")
	e.restart("GITSTACK_STORAGE_STALL_AFTER_UPLOAD=5s")
	e.git(two, "checkout", "-q", "-b", "two-race", "origin/race")
	e.git(two, "push", "-q", "origin", "two-race")
	base = e.head(two)
	e.commit(two, "two-win.txt", "win\n", "the first server's push")
	stale := e.clone(beta)
	e.git(stale, "checkout", "-q", "two-race")
	e.commit(stale, "two-lose.txt", "lose\n", "the second server's stale push")
	n = e.logCount(coreStallLine)
	won = e.background(two, "git", "push", "-q", "origin", "two-race")
	e.waitLogCount(coreStallLine, n+1)
	res = e.rawPush(peerURL, beta, "refs/heads/two-race", base, e.head(stale), stale)
	won.wait()
	e.logf("the second server's stale push:\n%s", res)
	if !strings.Contains(res, "ng refs/heads/two-race") {
		t.Fatalf("the second server took a stale push:\n%s", res)
	}
	e.wantRef(beta, "refs/heads/two-race", e.head(two))
	b.stop()

	e.step("every repo: the truth matches what the server serves, and rebuilds")
	e.restart()
	for _, repo := range []gitserver.RepoID{alpha, beta, imported, gamma, imported2} {
		e.verifyTruth(repo)
	}
	if st, err := e.truth().State(ctx, doomed.ID); err != nil || !st.Deleted {
		t.Fatalf("%s: %+v %v", doomed, st, err)
	}
}

// coreStallLine and coreCommitStallLine are what the core's crash drill
// logs as each commit step holds after its upload, or after its Postgres
// transaction (storagecore's crashDrill).
const (
	coreStallLine       = "holding a commit step between its upload and its Postgres transaction"
	coreCommitStallLine = "holding a commit step between its Postgres transaction and its answer to git"
)

// coreEvictedLine is what an eviction pass logs when it evicted caches
// (repocache's evictTo), and coreBigFillLine what a fill bigger than the
// whole budget logs instead of evicting (makeRoom).
const (
	coreEvictedLine = "evicted idle caches to stay in the budget"
	coreBigFillLine = "a fill is bigger than the whole cache budget"
)

// cacheFolders lists the caches on the server's disk under the core.
func (e *storageE2E) cacheFolders() []string {
	found, _ := filepath.Glob(filepath.Join(e.scratch, "core", "cache", "*.git"))
	return found
}

// coreSnapshot is what a repo reads as: every stored ref and HEAD of a
// bare repo (the repo's cache), and what a client sees.
type coreSnapshot struct {
	refs   map[string]string
	head   string
	remote map[string]string
}

// snapshot reads repo's stored refs and HEAD from the bare repo at dir,
// and its advertised refs over HTTP (which, under the core, also syncs
// the cache before dir is read).
func (e *storageE2E) snapshot(repo gitserver.RepoID, dir string) coreSnapshot {
	e.t.Helper()
	s := coreSnapshot{remote: e.lsRemote(e.url, repo)}
	v, err := repocache.ReadFolder(context.Background(), dir)
	if err != nil {
		e.t.Fatalf("read %s at %s: %v", repo, dir, err)
	}
	s.refs, s.head = v.Refs, v.Head
	return s
}

func (e *storageE2E) sameSnapshot(repo gitserver.RepoID, want, got coreSnapshot) {
	e.t.Helper()
	if d := repocache.DiffRefs(want.refs, got.refs, "before", "now"); len(d) > 0 {
		e.t.Fatalf("%s's refs differ:\n  %s", repo, strings.Join(d, "\n  "))
	}
	if d := repocache.DiffRefs(want.remote, got.remote, "advertised before", "advertised now"); len(d) > 0 {
		e.t.Fatalf("%s's advertised refs differ:\n  %s", repo, strings.Join(d, "\n  "))
	}
	if want.head != got.head {
		e.t.Fatalf("%s's HEAD: %q before, %q now", repo, want.head, got.head)
	}
	e.logf("%s: %d refs (%d advertised) and HEAD %s as before", repo, len(got.refs), len(got.remote), got.head)
}

// volumeDir is where repo's bare folder under the repo root would be, as
// the volume kept it: the core never makes it.
func (e *storageE2E) volumeDir(repo gitserver.RepoID) string {
	e.t.Helper()
	dir, err := gsrepo.Dir(e.repoRoot, repo.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return dir
}

// cacheDir is repo's cache under the core (storagenode's layout:
// <scratch>/core/cache/<id>.git).
func (e *storageE2E) cacheDir(repo gitserver.RepoID) string {
	return filepath.Join(e.scratch, "core", "cache", repo.ID+".git")
}

// repoByName finds a repo's id under the core, where the admin storage
// status lists none: dev repo-path names its folder by id.
func (e *storageE2E) repoByName(qual string) gitserver.RepoID {
	e.t.Helper()
	cmd := exec.Command(binServer, "dev", "repo-path", "--repo", qual)
	cmd.Env = e.baseEnv
	out, err := cmd.CombinedOutput()
	if err != nil {
		e.t.Fatalf("dev repo-path %s: %v\n%s", qual, err, out)
	}
	id, ok := gsrepo.IDFromDirName(filepath.Base(strings.TrimSpace(string(out))))
	if !ok {
		e.t.Fatalf("dev repo-path %s: %s", qual, out)
	}
	ns, name, _ := strings.Cut(qual, "/")
	return gitserver.RepoIDFor(id, ns, name)
}

// lsRemote is the refs base serves for repo.
func (e *storageE2E) lsRemote(base string, repo gitserver.RepoID) map[string]string {
	e.t.Helper()
	out := e.git("", "ls-remote", base+"/"+repo.String()+".git")
	refs := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		oid, name, ok := strings.Cut(l, "\t")
		if ok && strings.HasPrefix(name, "refs/") {
			refs[name] = oid
		}
	}
	return refs
}

// ref is one of repo's refs in the truth's rows, "" when it has none.
func (e *storageE2E) ref(repo gitserver.RepoID, name string) string {
	e.t.Helper()
	return e.rows(repo)[name]
}

func (e *storageE2E) head(dir string) string {
	e.t.Helper()
	return strings.TrimSpace(e.git(dir, "rev-parse", "HEAD"))
}

// wantRef waits until the truth holds name at want ("" for no row),
// then checks the whole repo (verifyTruth).
func (e *storageE2E) wantRef(repo gitserver.RepoID, name, want string) {
	e.t.Helper()
	want = strings.TrimSpace(want)
	e.waitFor(fmt.Sprintf("%s %s at %q", repo, name, want), 30*time.Second, func() bool { return e.ref(repo, name) == want })
	e.verifyTruth(repo)
}

// wantRefSet waits until the truth holds name, then checks the repo.
func (e *storageE2E) wantRefSet(repo gitserver.RepoID, name string) {
	e.t.Helper()
	e.waitFor(fmt.Sprintf("%s %s", repo, name), 30*time.Second, func() bool { return e.ref(repo, name) != "" })
	e.verifyTruth(repo)
}

func (e *storageE2E) waitFor(what string, within time.Duration, ok func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(within)
	for !ok() {
		if time.Now().After(deadline) {
			e.t.Fatalf("never: %s; server output:\n%s", what, e.proc.tail())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// verifyTruth checks repo under the core: the truth's ref rows equal
// the refs of the server's cache once a read synced it, every ref the
// server advertises is the truth's, and a repo rebuilt from Postgres and
// the bucket alone, cloned, has every ref and HEAD of the cache and
// passes a full fsck.
func (e *storageE2E) verifyTruth(repo gitserver.RepoID) {
	e.t.Helper()
	// A write the server is still finishing (an import's pull adds and then
	// drops refs/gitstack/github-incoming/*) can land between the reads
	// below, so the whole check is tried again until it holds or the
	// deadline passes.
	deadline := time.Now().Add(30 * time.Second)
	for {
		rows, diff := e.truthDiff(repo)
		if len(diff) == 0 {
			dir := filepath.Join(e.t.TempDir(), "rebuilt.git")
			out, err := e.tryGsadmin("storage", "rebuild", repo.ID, dir)
			if err == nil {
				diff = e.cloneDiff(dir, e.cacheDir(repo))
				if len(diff) == 0 {
					e.logf("%s: %d ref rows = the cache = what is served; rebuilt from the truth alone, matches", repo, len(rows))
					return
				}
			} else {
				diff = []string{"rebuild: " + out}
			}
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("%s: the truth and the server differ:\n  %s", repo, strings.Join(diff, "\n  "))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// cloneDiff clones the rebuilt repo at rebuilt (a real clone, so git reads
// and indexes every object) and lists how the clone's refs and HEAD differ
// from the repo at want.
func (e *storageE2E) cloneDiff(rebuilt, want string) []string {
	e.t.Helper()
	ctx := context.Background()
	clone := filepath.Join(e.t.TempDir(), "clone.git")
	if out, err := exec.Command("git", "clone", "--quiet", "--mirror", "--no-local", rebuilt, clone).CombinedOutput(); err != nil {
		return []string{fmt.Sprintf("clone the rebuild: %v: %s", err, out)}
	}
	got, err := repocache.ReadFolder(ctx, clone)
	if err != nil {
		return []string{"read the clone: " + err.Error()}
	}
	w, err := repocache.ReadFolder(ctx, want)
	if err != nil {
		return []string{"read the cache: " + err.Error()}
	}
	diff := repocache.DiffRefs(w.Refs, got.Refs, "cache", "rebuilt clone")
	if w.Head != got.Head {
		diff = append(diff, fmt.Sprintf("HEAD: cache %s, rebuilt clone %s", w.Head, got.Head))
	}
	return diff
}

// truthDiff reads repo's ref rows, its cache and what the server
// advertises, and returns the rows and every way the three differ.
func (e *storageE2E) truthDiff(repo gitserver.RepoID) (map[string]string, []string) {
	e.t.Helper()
	remote := e.lsRemote(e.url, repo)
	rows := e.rows(repo)
	v, err := repocache.ReadFolder(context.Background(), e.cacheDir(repo))
	if err != nil {
		e.t.Fatalf("read %s's cache: %v", repo, err)
	}
	diff := repocache.DiffRefs(rows, v.Refs, "rows", "cache")
	for name, oid := range remote {
		if rows[name] != oid {
			diff = append(diff, fmt.Sprintf("%s: advertised %s, rows %q", name, oid, rows[name]))
		}
	}
	return rows, diff
}

func sameRefs(a, b map[string]string) bool {
	return len(repocache.DiffRefs(a, b, "a", "b")) == 0
}

// reviewCreate carves range into a review titled title and returns its id.
func (e *storageE2E) reviewCreate(dir, rng, title string) string {
	e.t.Helper()
	return e.reviewID(e.gs(dir, "--json", "review", "create", rng, "-t", title))
}

// reviewCreateNoPush carves every uncovered commit into a review without
// pushing it.
func (e *storageE2E) reviewCreateNoPush(dir, title string) string {
	e.t.Helper()
	return e.reviewID(e.gs(dir, "--json", "review", "create", "--no-push", "-t", title))
}

func (e *storageE2E) reviewID(out string) string {
	e.t.Helper()
	var r struct {
		ReviewID string `json:"review_id"`
	}
	start := strings.Index(out, "{")
	if start < 0 {
		e.t.Fatalf("no JSON in %q", out)
	}
	if err := json.NewDecoder(strings.NewReader(out[start:])).Decode(&r); err != nil || r.ReviewID == "" {
		e.t.Fatalf("review create: %v in %q", err, out)
	}
	return r.ReviewID
}

func (e *storageE2E) reviewStatus(repo gitserver.RepoID, id string) string {
	e.t.Helper()
	var agg struct {
		Status string `json:"status"`
	}
	e.api("GET", "/repos/"+repo.String()+"/reviews/"+id, nil, &agg)
	return agg.Status
}

func (e *storageE2E) wantReview(repo gitserver.RepoID, id, status string) {
	e.t.Helper()
	e.waitFor(fmt.Sprintf("%s %s %s", repo, id, status), 30*time.Second, func() bool { return e.reviewStatus(repo, id) == status })
}

// waitLeaseFree waits until nobody holds repo's lease.
func (e *storageE2E) waitLeaseFree(repo gitserver.RepoID) {
	e.t.Helper()
	e.waitFor(repo.String()+"'s lease free", 30*time.Second, func() bool {
		row, err := e.truth().RepoRow(context.Background(), repo.ID)
		return err == nil && !row.LeaseLive
	})
}

// waitPendingDone waits until repo has no pending-push row: the replay
// finished every push whose post-receive never ran.
func (e *storageE2E) waitPendingDone(repo gitserver.RepoID) {
	e.t.Helper()
	e.waitFor(repo.String()+" with no pending push", 2*time.Minute, func() bool {
		st, err := e.truth().State(context.Background(), repo.ID)
		return err == nil && !st.PendingPushes
	})
}

// waitLandSettled waits until a land of reviews killed midway has
// settled: every review landed and main moved, or none landed and main
// where it was. A land half done (some landed, or main moved with
// reviews open) fails once land recovery had its chance.
func (e *storageE2E) waitLandSettled(repo gitserver.RepoID, reviews []string, mainBefore string) {
	e.t.Helper()
	var last string
	ok := func() bool {
		landed := 0
		var states []string
		for _, id := range reviews {
			s := e.reviewStatus(repo, id)
			states = append(states, id+" "+s)
			if s == "landed" {
				landed++
			}
		}
		main := e.ref(repo, "refs/heads/main")
		last = fmt.Sprintf("%s; main %s (was %s)", strings.Join(states, ", "), main, mainBefore)
		return (landed == len(reviews) && main != mainBefore) || (landed == 0 && main == mainBefore)
	}
	deadline := time.Now().Add(time.Minute)
	for !ok() {
		if time.Now().After(deadline) {
			e.t.Fatalf("the killed land never settled: %s\nserver output:\n%s", last, e.proc.tail())
		}
		time.Sleep(200 * time.Millisecond)
	}
	e.logf("the killed land settled: %s", last)
}

// logCount is how many times the server logged line.
func (e *storageE2E) logCount(line string) int {
	return strings.Count(e.proc.log.all(), line)
}

func (e *storageE2E) waitLogCount(line string, n int) {
	e.t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for e.logCount(line) < n {
		if time.Now().After(deadline) {
			e.t.Fatalf("the server logged %q %d times, not %d; output:\n%s", line, e.logCount(line), n, e.proc.tail())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// tryGit runs git and returns its output and error, for a git command
// that is meant to fail.
func (e *storageE2E) tryGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = e.gitEnv
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// bgCmd is a client command running while the test does something else.
type bgCmd struct {
	done chan struct{}
	out  bytes.Buffer
	mu   sync.Mutex
	err  error
}

func (b *bgCmd) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.out.Write(p)
}

func (b *bgCmd) wait() { <-b.done }

func (b *bgCmd) output() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.out.String()
}

func (e *storageE2E) background(dir, name string, args ...string) *bgCmd {
	e.t.Helper()
	b := &bgCmd{done: make(chan struct{})}
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = e.gitEnv
	cmd.Stdout, cmd.Stderr = b, b
	if err := cmd.Start(); err != nil {
		e.t.Fatal(err)
	}
	go func() {
		b.err = cmd.Wait()
		close(b.done)
	}()
	return b
}

// rawPush sends receive-pack the update of ref from old to new with
// the objects of dir that new has and old lacks, as a client that saw
// ref at old would, and returns what the server answered: the report
// and the sideband's messages. A real git client checks the advertised
// refs first, so only a push that raced another gets this far with a
// stale old.
func (e *storageE2E) rawPush(base string, repo gitserver.RepoID, ref, old, new, dir string) string {
	e.t.Helper()
	pack := exec.Command("git", "pack-objects", "--stdout", "--revs", "-q")
	pack.Dir = dir
	pack.Env = e.gitEnv
	pack.Stdin = strings.NewReader(new + "\n^" + old + "\n")
	packData, err := pack.Output()
	if err != nil {
		e.t.Fatalf("pack-objects: %v", err)
	}
	var body bytes.Buffer
	body.WriteString(pktLine(fmt.Sprintf("%s %s %s\x00report-status side-band-64k agent=gitstack-e2e\n", old, new, ref)))
	body.WriteString("0000")
	body.Write(packData)
	req, err := http.NewRequest("POST", base+"/"+repo.String()+".git/git-receive-pack", &body)
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
	req.Header.Set("Accept", "application/x-git-receive-pack-result")
	req.Header.Set("Authorization", "Bearer "+e.ownerToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("raw push: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(res.Body)
		e.t.Fatalf("raw push: %d %s", res.StatusCode, raw)
	}
	return readSideband(e.t, res.Body)
}

func pktLine(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }

// readSideband decodes a receive-pack answer with side-band-64k: band 1
// is the report-status pkt-lines, band 2 the remote's messages, band 3
// a fatal error.
func readSideband(t *testing.T, r io.Reader) string {
	t.Helper()
	br := bufio.NewReader(r)
	var report, msgs strings.Builder
	for {
		var hdr [4]byte
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			break
		}
		n, err := strconv.ParseUint(string(hdr[:]), 16, 16)
		if err != nil {
			t.Fatalf("bad pkt-line header %q", hdr)
		}
		if n < 4 {
			continue
		}
		data := make([]byte, n-4)
		if _, err := io.ReadFull(br, data); err != nil {
			t.Fatalf("short pkt-line: %v", err)
		}
		if len(data) == 0 {
			continue
		}
		switch data[0] {
		case 1:
			report.Write(data[1:])
		case 2, 3:
			msgs.Write(data[1:])
		}
	}
	// The report is pkt-lines of its own.
	var lines []string
	rep := report.String()
	for len(rep) >= 4 {
		n, err := strconv.ParseUint(rep[:4], 16, 16)
		if err != nil || n < 4 || int(n) > len(rep) {
			break
		}
		lines = append(lines, strings.TrimRight(rep[4:n], "\n"))
		rep = rep[n:]
	}
	return "report: " + strings.Join(lines, "; ") + "\nremote: " + strings.TrimSpace(msgs.String())
}

// peer is a second server process over the run's truth.
type peer struct {
	proc *serverProc
	url  string
}

func (p *peer) stop() {
	if p.proc != nil {
		p.proc.stop()
		p.proc = nil
	}
}

// startPeer starts a second server under the core: the same Postgres
// and bucket, its own port, data dir (an empty volume, and a holder id
// of its own), socket and scratch (an empty cache). On Railway two
// replicas differ by RAILWAY_REPLICA_ID (storagecore.ProcessHolder), but
// a server with dev auth refuses to start under Railway's variables, so
// here the data dir's holder id tells the two apart.
func (e *storageE2E) startPeer(name string) *peer {
	e.t.Helper()
	port, err := freePort()
	if err != nil {
		e.t.Fatal(err)
	}
	dir := filepath.Join(e.home, "peer-"+name)
	p := &peer{url: fmt.Sprintf("http://127.0.0.1:%d", port)}
	env := append(append([]string{}, e.baseEnv...),
		"GITSTACK_PUBLIC_URL="+p.url,
		"GITSTACK_LISTEN=127.0.0.1:"+strconv.Itoa(port),
		"GITSTACK_SOCKET="+filepath.Join(dir, "server.sock"),
		"GITSTACK_STORAGE_SCRATCH="+filepath.Join(dir, "scratch"),
	)
	p.proc, err = startServerProc(env)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(p.stop)
	if err := waitReady(p.url, readyBudget, p.proc); err != nil {
		e.t.Fatalf("the second server: %v", err)
	}
	e.logf("second server %s up at %s", name, p.url)
	return p
}

// coreRepoStatus is repo's line in a core status.
func coreRepoStatus(t *testing.T, rep gitserver.StorageReport, repo gitserver.RepoID) gitserver.StorageRepo {
	t.Helper()
	for _, r := range rep.Repos {
		if r.Repo.ID == repo.ID {
			return r
		}
	}
	t.Fatalf("the core's status lists no %s: %+v", repo, rep.Repos)
	return gitserver.StorageRepo{}
}

// tryGsadmin runs gsadmin and returns its output and error.
func (e *storageE2E) tryGsadmin(args ...string) (string, error) {
	cmd := exec.Command(e.gsadminBin, args...)
	cmd.Env = append(append([]string{}, e.baseEnv...), "GSADMIN_CONFIG="+filepath.Join(e.home, "gsadmin.toml"))
	out, err := cmd.CombinedOutput()
	return strings.TrimRight(string(out), "\n"), err
}

// bucket opens the run's bucket as the server does.
func (e *storageE2E) bucket() objstore.Store {
	e.t.Helper()
	env := map[string]string{}
	for _, kv := range e.baseEnv {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	b, err := objstore.Open(e.objstore, func(k string) string { return env[k] })
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

func (e *storageE2E) readObject(b objstore.Store, key string) []byte {
	e.t.Helper()
	rc, err := b.Get(context.Background(), key)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		e.t.Fatal(err)
	}
	return data
}

// lineWith is the first line of s that contains sub, "" when none does.
func lineWith(s, sub string) string {
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, sub) {
			return l
		}
	}
	return ""
}

// reviewNumber is the n of R<n>.
func reviewNumber(id string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "R"))
	return n
}

// fakePostHog takes the server's PostHog batches (POST /batch/) and keeps
// their events' properties by event name.
type fakePostHog struct {
	srv    *httptest.Server
	mu     sync.Mutex
	events map[string][]map[string]any
}

func startFakePostHog(t *testing.T) *fakePostHog {
	t.Helper()
	ph := &fakePostHog{events: map[string][]map[string]any{}}
	ph.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body io.Reader = r.Body
		if r.Header.Get("Content-Encoding") == "gzip" {
			zr, err := gzip.NewReader(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			body = zr
		}
		var batch struct {
			Batch []struct {
				Event      string         `json:"event"`
				Properties map[string]any `json:"properties"`
			} `json:"batch"`
		}
		if strings.HasPrefix(r.URL.Path, "/batch") {
			if err := json.NewDecoder(body).Decode(&batch); err == nil {
				ph.mu.Lock()
				for _, ev := range batch.Batch {
					ph.events[ev.Event] = append(ph.events[ev.Event], ev.Properties)
				}
				ph.mu.Unlock()
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":1}`))
	}))
	t.Cleanup(ph.srv.Close)
	return ph
}

func (ph *fakePostHog) url() string { return ph.srv.URL }

// waitFor waits for a server_health event whose properties match ok,
// counting only the events that arrive from now on, and returns them.
func (ph *fakePostHog) waitFor(t *testing.T, what string, within time.Duration, ok func(map[string]any) bool) map[string]any {
	t.Helper()
	ph.mu.Lock()
	seen := len(ph.events["server_health"])
	ph.mu.Unlock()
	deadline := time.Now().Add(within)
	for {
		ph.mu.Lock()
		evs := ph.events["server_health"][seen:]
		ph.mu.Unlock()
		for _, p := range evs {
			if ok(p) {
				return p
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s within %s; the events: %v", what, within, evs)
		}
		time.Sleep(time.Second)
	}
}
