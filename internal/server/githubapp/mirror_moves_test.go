package githubapp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// A rewrite's moves replace branches and tags on GitHub, each only from the
// tip it was leased on, and leave the queue knowing what GitHub has.
func TestPushMoves(t *testing.T) {
	ctx := context.Background()
	m, rec, source, target, base := leaseRepo(t)
	mustGit(t, "", "--git-dir", source, "push", target, base+":refs/tags/v1", base+":refs/heads/feature")
	fresh := commitEmpty(t, source, "rewritten")
	theirs := commitChildOn(t, target, base, "made on GitHub")
	mustGit(t, "", "--git-dir", target, "update-ref", "refs/heads/feature", theirs)

	err := m.PushMoves(ctx, rec, []gitserver.MirrorMove{
		{Branch: "main", New: fresh, Lease: base}, {Tag: "v1", New: fresh, Lease: base}, {Branch: "feature", New: fresh, Lease: base},
	})
	if err == nil || !strings.HasPrefix(err.Error(), "feature: ") || !isStaleInfo(err) {
		t.Fatalf("the moved branch: %v", err)
	}
	for ref, want := range map[string]string{"refs/heads/main": fresh, "refs/tags/v1": fresh, "refs/heads/feature": theirs} {
		if got := strings.TrimSpace(gitCapture(t, target, "rev-parse", ref)); got != want {
			t.Errorf("GitHub's %s is at %s, want %s", ref, got, want)
		}
	}
	if got := m.KnownTips(ctx, rec)["refs/heads/main"]; got != fresh {
		t.Errorf("the queue thinks main is at %s", got)
	}
	// The next ordinary push leases on it.
	next := commitChildOn(t, source, fresh, "next")
	if err := mirrorSync(t, m, rec, RefUpdate{Old: fresh, New: next, Ref: "refs/heads/main"}); err != nil {
		t.Errorf("a push after: %v", err)
	}

	for _, mv := range []gitserver.MirrorMove{{Branch: "main", New: fresh}, {Branch: "main", Lease: next}, {Branch: "gh-pr/1", New: fresh, Lease: next}} {
		if err := m.PushMoves(ctx, rec, []gitserver.MirrorMove{mv}); err == nil {
			t.Errorf("%+v went out", mv)
		}
	}
	if err := (*Mirror)(nil).PushMoves(ctx, rec, nil); err != ErrDisabled {
		t.Errorf("no mirror: %v", err)
	}
}

// A retry while the queue still has the last try joins it, and a wait that
// ends first says what GitHub said rather than that time ran out.
func TestPushMovesJoinsAPush(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	m.RetryDelays = []time.Duration{time.Second}
	fresh := commitEmpty(t, source, "rewritten")
	hook := filepath.Join(target, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho 'GH006: Protected branch update failed.'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	moves := []gitserver.MirrorMove{{Branch: "main", New: fresh, Lease: base}, {Branch: "not-tried-yet", New: fresh, Lease: ZeroSHA}}
	short, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	if err := m.PushMoves(short, rec, moves); err == nil || err.Error() != "main: GitHub says: GH006: Protected branch update failed." {
		t.Fatalf("while it is refused: %v", err)
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	if err := m.PushMoves(context.Background(), rec, moves); err != nil {
		t.Fatalf("once it is allowed: %v", err)
	}
	if got := strings.TrimSpace(gitCapture(t, target, "rev-parse", "refs/heads/main")); got != fresh {
		t.Errorf("GitHub's main = %s, want %s", got, fresh)
	}
}

func TestRefusesRewrite(t *testing.T) {
	b := BranchProtection{Rules: []ProtectionRule{
		{Kind: "non_fast_forward", Source: "branch protection"},
		{Kind: "pull_request", Source: `ruleset "Main"`, Blocks: true},
		{Kind: "update", Source: `ruleset "Apps"`, Blocks: true, Bypassed: true},
		{Kind: "required_linear_history", Source: "branch protection"},
	}}
	if got, want := b.RefusesRewrite(), `branch protection blocks force pushes; ruleset "Main" requires a pull request before merging`; got != want {
		t.Errorf("got %q", got)
	}
}
