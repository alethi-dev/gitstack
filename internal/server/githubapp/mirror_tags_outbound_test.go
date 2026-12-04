package githubapp

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

func gitCmdIn(t *testing.T, bare string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
	cmd.Env = append(cmd.Environ(), testGitIdentity...)
	return cmd
}

// annotatedTagObj writes an annotated tag object of target into bare and
// returns its id (no ref names it).
func annotatedTagObj(t *testing.T, bare, name, target string) string {
	t.Helper()
	body := "object " + target + "\ntype commit\ntag " + name + "\ntagger t <t@x> 1700000000 +0000\n\nrelease " + name + "\n"
	cmd := gitCmdIn(t, bare, "mktag")
	cmd.Stdin = strings.NewReader(body)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("mktag: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// A tag created in GitStack reaches GitHub (an annotated one as its tag
// object), its delete removes it there, and neither leaves a status row.
func TestMirrorPushesTagCreateAndDelete(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	obj := annotatedTagObj(t, source, "v1", base)
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/tags/v1", obj)
	if err := mirrorSync(t, m, rec, RefUpdate{Old: ZeroSHA, New: obj, Ref: "refs/tags/v1"}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if got := mirrorTip(t, target, "refs/tags/v1"); got != obj {
		t.Fatalf("GitHub v1 = %q; want the tag object %s", got, obj)
	}
	if st, ok := refRow(t, m, "refs/tags/v1"); ok {
		t.Errorf("a mirrored tag kept a status row: %+v", st)
	}

	mustGit(t, "", "--git-dir", source, "update-ref", "-d", "refs/tags/v1")
	if err := mirrorSync(t, m, rec, RefUpdate{Old: obj, New: ZeroSHA, Ref: "refs/tags/v1"}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if got := mirrorTip(t, target, "refs/tags/v1"); got != "" {
		t.Fatalf("GitHub still has v1 at %s", got)
	}
}

// A tag GitHub has at another object is never overwritten, by the push or
// by a resync, and its failing row names it; a tag GitHub already has at
// the same object is in sync.
func TestMirrorNeverMovesATagOnGitHub(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	ours := commitChildOn(t, source, base, "ours")
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/tags/v1", ours)
	theirs := commitChildOn(t, target, base, "theirs")
	mustGit(t, "", "--git-dir", target, "update-ref", "refs/tags/v1", theirs)

	if err := mirrorSync(t, m, rec, RefUpdate{Old: ZeroSHA, New: ours, Ref: "refs/tags/v1"}); err == nil {
		t.Fatal("pushing over GitHub's v1 succeeded")
	}
	if got := mirrorTip(t, target, "refs/tags/v1"); got != theirs {
		t.Fatalf("GitHub v1 = %s; want it left at %s", got, theirs)
	}
	if st, ok := refRow(t, m, "refs/tags/v1"); !ok || st.Error == "" {
		t.Errorf("v1 row = %+v (found %v); want a failing row", st, ok)
	}

	// A retry keeps expecting the tag absent, and keeps failing.
	tickets, err := m.RetryFailing(context.Background(), rec)
	if err != nil || len(tickets) != 1 {
		t.Fatalf("RetryFailing = %d tickets, %v; want 1", len(tickets), err)
	}
	if out, _ := tickets[0].Wait(context.Background()); out.Err == nil {
		t.Error("retry pushed over GitHub's v1")
	}

	plan, err := runResync(m, rec)
	if err != nil {
		t.Fatalf("resync: %v", err)
	}
	if len(plan.SkippedTags) != 1 || plan.SkippedTags[0].Tag != "v1" ||
		plan.SkippedTags[0].GitHub != theirs || plan.SkippedTags[0].Forge != ours || len(plan.PushingTags) != 0 {
		t.Fatalf("plan tags: pushing %v, skipped %+v; want v1 skipped (github %s, forge %s)", plan.PushingTags, plan.SkippedTags, theirs, ours)
	}
	if got := mirrorTip(t, target, "refs/tags/v1"); got != theirs {
		t.Fatalf("resync moved GitHub's v1 to %s", got)
	}

	// Settled on GitHub's side: the same object on both, and the retry
	// converges, clearing the row.
	mustGit(t, "", "--git-dir", target, "push", source, "+refs/tags/v1:refs/tags/v1")
	tickets, err = m.RetryFailing(context.Background(), rec)
	if err != nil || len(tickets) != 1 {
		t.Fatalf("RetryFailing = %d tickets, %v; want 1", len(tickets), err)
	}
	if out, _ := tickets[0].Wait(context.Background()); out.Err != nil {
		t.Fatalf("retry of a settled tag: %v", out.Err)
	}
	if st, ok := refRow(t, m, "refs/tags/v1"); ok {
		t.Errorf("settled tag kept its row: %+v", st)
	}
}

// A resync creates the tags GitHub lacks and leaves alone the ones GitHub
// has only there.
func TestResyncCreatesMissingTags(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/tags/v1", base)
	obj := annotatedTagObj(t, source, "v2", base)
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/tags/v2", obj)
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/tags/shared", base)
	mustGit(t, "", "--git-dir", target, "update-ref", "refs/tags/shared", base)
	mustGit(t, "", "--git-dir", target, "update-ref", "refs/tags/github-only", base)

	plan, err := runResync(m, rec)
	if err != nil {
		t.Fatalf("resync: %v", err)
	}
	if got := strings.Join(plan.PushingTags, ","); got != "v1,v2" || len(plan.SkippedTags) != 0 {
		t.Fatalf("plan tags: pushing %s, skipped %+v; want v1,v2 and none skipped", got, plan.SkippedTags)
	}
	for ref, want := range map[string]string{"refs/tags/v1": base, "refs/tags/v2": obj, "refs/tags/github-only": base} {
		if got := mirrorTip(t, target, ref); got != want {
			t.Errorf("GitHub %s = %q; want %s", ref, got, want)
		}
	}
}

// A conflict the inbound path recorded on a tag's row is left as it is:
// never retried, and never overwritten or cleared by an outbound push.
func TestMirrorLeavesInboundTagConflictRows(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	const conflict = "tag conflict: GitHub has v1 at another object"
	if err := m.Repos.SetGitHubMirrorRefStatus(context.Background(), "dev", "repo", "refs/tags/v1", "", "2026-11-22T00:00:00Z", conflict); err != nil {
		t.Fatal(err)
	}
	if tickets, err := m.RetryFailing(context.Background(), rec); err != nil || len(tickets) != 0 {
		t.Fatalf("RetryFailing = %d tickets, %v; want none", len(tickets), err)
	}
	mustGit(t, "", "--git-dir", source, "update-ref", "refs/tags/v1", base)
	if err := mirrorSync(t, m, rec, RefUpdate{Old: ZeroSHA, New: base, Ref: "refs/tags/v1"}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if got := mirrorTip(t, target, "refs/tags/v1"); got != base {
		t.Fatalf("GitHub v1 = %q; want %s", got, base)
	}
	if st, ok := refRow(t, m, "refs/tags/v1"); !ok || st.Error != conflict {
		t.Errorf("v1 row = %+v (found %v); want the inbound conflict kept", st, ok)
	}
}
