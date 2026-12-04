package githubapp

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// setMirrorRetryDelays overrides the in-queue retry schedule for a test and
// restores it on cleanup. nil disables retries entirely.
func setMirrorRetryDelays(t *testing.T, delays []time.Duration) {
	t.Helper()
	old := mirrorRetryDelays
	mirrorRetryDelays = delays
	t.Cleanup(func() { mirrorRetryDelays = old })
}

// flakyProvider wraps localProvider and fails the first `failures` RemoteURL
// calls with a transient-looking error. RemoteURL is called exactly once per
// push attempt, so `calls` counts attempts.
type flakyProvider struct {
	*localProvider
	mu       sync.Mutex
	failures int
	calls    int
}

func (p *flakyProvider) RemoteURL(ctx context.Context, link registry.GitHubLink) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if p.failures > 0 {
		p.failures--
		return "", errors.New("remote: Repository not found.")
	}
	return p.localProvider.RemoteURL(ctx, link)
}

func (p *flakyProvider) attempts() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// A push that fails transiently retries in place and succeeds without ever
// recording a failure: the caller's ticket resolves ok and the per-ref row is
// clean, so the mirror-failing banner never shows for a blip (#248).
func TestMirrorPushRetriesTransientFailureInPlace(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	setMirrorRetryDelays(t, []time.Duration{0, 0})
	fp := &flakyProvider{localProvider: testProvider(m).(*localProvider), failures: 1}
	setTestProvider(m, fp)

	local := commitChildOn(t, source, base, "new branch")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feature", local)

	if err := mirrorSync(t, m, rec,
		RefUpdate{Old: ZeroSHA, New: local, Ref: "refs/heads/feature"}); err != nil {
		t.Fatalf("push with one transient failure did not self-heal: %v", err)
	}
	if got := fp.attempts(); got != 2 {
		t.Errorf("push attempts = %d; want 2 (one failure, one retry)", got)
	}
	got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/feature"))
	if got != local {
		t.Fatalf("mirror feature = %s; want %s", got, local)
	}
	if _, errMsg, found := mirrorRefRow(t, m, "refs/heads/feature"); !found || errMsg != "" {
		t.Fatalf("per-ref row = (found=%v, err=%q); want a clean row (no failure recorded)", found, errMsg)
	}
}

// A persistent failure exhausts the bounded retries and then records the
// failure once, keeping the banner honest for real outages and revocations.
func TestMirrorPushRecordsFailureAfterRetriesExhausted(t *testing.T) {
	m, rec, source, _, base := leaseRepo(t)
	setMirrorRetryDelays(t, []time.Duration{0, 0})
	fp := &flakyProvider{localProvider: testProvider(m).(*localProvider), failures: 1 << 30}
	setTestProvider(m, fp)

	local := commitChildOn(t, source, base, "new branch")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/feature", local)

	if err := mirrorSync(t, m, rec,
		RefUpdate{Old: ZeroSHA, New: local, Ref: "refs/heads/feature"}); err == nil {
		t.Fatal("persistently failing push reported success")
	}
	if got := fp.attempts(); got != 3 {
		t.Errorf("push attempts = %d; want 3 (initial + two retries)", got)
	}
	if _, errMsg, found := mirrorRefRow(t, m, "refs/heads/feature"); !found || errMsg == "" {
		t.Fatalf("per-ref row = (found=%v, err=%q); want a failing row", found, errMsg)
	}
}

// A lease rejection is deterministic — the mirror moved out-of-band — so
// retrying is pure waste and delays the honest failure. One attempt only.
func TestMirrorPushDoesNotRetryLeaseRejection(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	setMirrorRetryDelays(t, []time.Duration{0, 0})
	fp := &flakyProvider{localProvider: testProvider(m).(*localProvider)}
	setTestProvider(m, fp)

	// GitHub advanced main out-of-band; GitStack lands on its stale snapshot.
	ghTip := commitChildOn(t, target, base, "github advance")
	mustGit(t, "", "--git-dir", target, "update-ref", "refs/heads/main", ghTip)
	landed := commitChildOn(t, source, base, "gitstack land")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/heads/main", landed)

	if err := mirrorSync(t, m, rec,
		RefUpdate{Old: base, New: landed, Ref: "refs/heads/main"}); err == nil {
		t.Fatal("stale-base push succeeded; want lease rejection")
	}
	if got := fp.attempts(); got != 1 {
		t.Errorf("push attempts = %d; want 1 (lease rejections must not retry)", got)
	}
}
