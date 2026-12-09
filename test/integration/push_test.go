//go:build integration

package integration_test

import (
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
)

// TestPushFailureRetriesCleanly is the regression test for failed pushes: a
// push that fails in flight (transient server outage, here simulated with a
// dead remote) must leave the local bookkeeping untouched, so a plain
// `gs push` retry succeeds — no "diverged from server" refusal, no gs sync
// detour.
func TestPushFailureRetriesCleanly(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	// Local work the server has not seen: the local manifest tip moves ahead.
	commitNewFile(t, clone, "extra.txt", "e\n", "extend R3")

	origURL := strings.TrimSpace(mustGitIn(t, clone, "remote", "get-url", "origin"))
	mustGitIn(t, clone, "remote", "set-url", "origin", filepath.Join(clone, "no-such-remote"))
	if out, err := runGS(clone, "push"); err == nil {
		t.Fatalf("expected push against a dead remote to fail; got:\n%s", out)
	}

	mustGitIn(t, clone, "remote", "set-url", "origin", origURL)
	out, err := runGS(clone, "push")
	if err != nil {
		t.Fatalf("plain retry after a transient failure should succeed: %v\n%s", err, out)
	}
	if strings.Contains(out, "diverged") {
		t.Errorf("retry tripped the divergence guard:\n%s", out)
	}
	if !strings.Contains(out, "R3 patchset 2 (extended") {
		t.Errorf("expected R3 extended on retry; got:\n%s", out)
	}
}

// TestSyncHealsWedgedClone manufactures the stuck state older gs versions left
// behind after a failed push — the manifest mirror ref advanced past the
// server plus a persisted push-rejected sidecar — and verifies `gs sync` heals
// it: branch untouched, mirror realigned, and a plain `gs push` then lands the
// unpushed work.
func TestSyncHealsWedgedClone(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	branch := build3ReviewStack(t, clone)
	tipBefore := revParse(t, clone, "HEAD")
	commitNewFile(t, clone, "extra.txt", "e\n", "extend R3")
	extra := revParse(t, clone, "HEAD")
	if extra == tipBefore {
		t.Fatal("extend commit did not move HEAD")
	}

	// The old push behavior: mirror ref advanced to the LOCAL manifest blob
	// even though the server never received it.
	m, err := manifest.Load(clone)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := manifest.MarshalBlob(m)
	if err != nil {
		t.Fatal(err)
	}
	mustGitIn(t, clone, "update-ref",
		"refs/gitstack/branches/"+branch+"/manifest", writeGitBlob(t, clone, blob))
	// ...plus the sidecar the old divergence guard persisted on retry.
	if err := manifest.SavePushRejected(clone, &manifest.PushRejected{
		Reason: "local manifest diverged from server",
	}); err != nil {
		t.Fatal(err)
	}

	out := mustGS(t, clone, "sync")
	if !strings.Contains(out, "ahead of the server") || !strings.Contains(out, "gs push") {
		t.Fatalf("sync should recognize the ahead-of-server stack and point at gs push; got:\n%s", out)
	}
	if got := revParse(t, clone, "HEAD"); got != extra {
		t.Fatalf("sync must not reset the branch: want %s, got %s", extra, got)
	}
	if pr, _ := manifest.LoadPushRejected(clone); pr != nil {
		t.Fatal("sync should clear the push-rejected sidecar")
	}

	pushOut, err := runGS(clone, "push")
	if err != nil {
		t.Fatalf("gs push after healing sync should succeed: %v\n%s", err, pushOut)
	}
	if !strings.Contains(pushOut, "R3 patchset 2 (extended") {
		t.Errorf("expected R3 extended after heal; got:\n%s", pushOut)
	}
}

// TestPushKindsUseUserFacingNames verifies that gs push prints the renamed
// patchset kinds (initial / extended / revised / rebased) rather than the
// server's wire vocabulary (initial / fast_forward / force_push / rebase).
func TestPushKindsUseUserFacingNames(t *testing.T) {
	t.Parallel()
	_, clone := newRepoAndClone(t)
	build3ReviewStack(t, clone)

	// Initial patchsets were already pushed in the helper. Verify by pushing
	// nothing — should be a no-op — then trigger each kind in turn.

	// 1. Extended: commit on top of stack.
	commitNewFile(t, clone, "extra.txt", "e\n", "extend R3")
	extOut, err := runGS(clone, "push")
	if err != nil {
		t.Fatalf("push after commit: %v\n%s", err, extOut)
	}
	if !strings.Contains(extOut, "R3 patchset 2 (extended") {
		t.Errorf("expected R3 extended; got:\n%s", extOut)
	}
	for _, leak := range []string{"fast_forward", "force_push"} {
		if strings.Contains(extOut, leak) {
			t.Errorf("user-facing output leaked wire string %q:\n%s", leak, extOut)
		}
	}

	// 2. Revised + rebased: amend mid-stack.
	mustGS(t, clone, "checkout", "R1")
	writeFile(t, clone, "r1.txt", "r1 revised\n")
	mustGS(t, clone, "add", "r1.txt")
	mustGS(t, clone, "amend", "-m", "r1 revised")
	revOut, err := runGS(clone, "push")
	if err != nil {
		t.Fatalf("push after amend: %v\n%s", err, revOut)
	}
	if !strings.Contains(revOut, "R1 patchset") || !strings.Contains(revOut, "(revised") {
		t.Errorf("expected R1 revised in output; got:\n%s", revOut)
	}
	if !strings.Contains(revOut, "(rebased") {
		t.Errorf("expected at least one rebased entry for downstream reviews; got:\n%s", revOut)
	}
	for _, leak := range []string{"fast_forward", "force_push"} {
		if strings.Contains(revOut, leak) {
			t.Errorf("user-facing output leaked wire string %q:\n%s", leak, revOut)
		}
	}
}

// TestReceivePackAdvertisesAtomic pins the server half of atomic pushes: gs
// push always passes --atomic, which git refuses outright unless receive-pack
// advertises the atomic capability. The server shells out to the system git
// with no config that turns receive.advertiseAtomic off; this catches a
// regression (or a server git older than 2.4) before every push fails.
func TestReceivePackAdvertisesAtomic(t *testing.T) {
	t.Parallel()
	repo, _ := newRepoAndClone(t)
	req, err := http.NewRequest("GET", serverURL+"/"+repo+".git/info/refs?service=git-receive-pack", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+aliceToken)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("info/refs = %d:\n%s", res.StatusCode, body)
	}
	// The capabilities ride the first ref line after a NUL.
	_, caps, ok := strings.Cut(string(body), "\x00")
	if !ok {
		t.Fatalf("no capability list in the advertisement:\n%q", body)
	}
	caps, _, _ = strings.Cut(caps, "\n")
	if !strings.Contains(" "+caps+" ", " atomic ") {
		t.Errorf("receive-pack does not advertise atomic; capabilities: %s", caps)
	}
}
