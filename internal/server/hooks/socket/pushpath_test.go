package socket

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// These tests pin the push path's observable behavior end to end through
// the hook handlers, with the app side wired as in production: the exact
// text a refused push sees, which checks fail open, and the side effects an
// accepted push fires. `gs push` parses the remote output
// (internal/gs/push), so the expected strings are exact, not substrings.

// TestPreReceivePlanReadOnlyExactOutput pins the whole refusal byte for byte:
// the machine tag diagnose.go parses, the limit sentence, the quantified
// overage and the contact remedy.
func TestPreReceivePlanReadOnlyExactOutput(t *testing.T) {
	f := newPlanReadOnlyFixture(t, overFreePool, true)
	out := f.preReceive(t, nil)
	want := "gs-plan-readonly: this namespace is over its plan storage quota and is read-only.\n" +
		"Storage used: 3.0 GiB of 1.0 GiB (2.0 GiB over).\n" +
		"email dev@alethi.dev to raise the limit, or export or delete repos to get under it\n"
	if out.ExitCode != 1 || out.Stderr != want || out.Stdout != "" {
		t.Fatalf("got exit %d stdout %q stderr %q; want exit 1, stderr %q", out.ExitCode, out.Stdout, out.Stderr, want)
	}
}

// TestPreReceivePlanCheckFailsOpenWhenAppStateUnreadable: with the database
// gone, the admin lookup, the storage count and the plan lookup all fail.
// None of them may refuse the push: an internal lookup failure never locks a
// namespace out of writes, even one over its quota with enforcement on.
func TestPreReceivePlanCheckFailsOpenWhenAppStateUnreadable(t *testing.T) {
	f := newMeterFixture(t, overFreePool, true)
	a := f.commit(t, "a.txt", "a")
	f.git("checkout", "-b", "feature")
	f.seedBranch(t, "feature")
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	out := f.preReceive(t, context.Background(), Request{
		RepoPath: f.bare,
		Updates:  []Update{{Old: zeroSHA, New: a, Ref: "refs/heads/feature"}},
	})
	if out.ExitCode != 0 || out.Stderr != "" {
		t.Fatalf("exit %d stderr %q; want the push let through (fail open)", out.ExitCode, out.Stderr)
	}
}

// TestPreReceiveAdminBypassesOverQuotaWithMeterFixture: the admin bypass
// holds for a real push, not only the bare fixture, and an admin's accepted
// push is still metered.
func TestPreReceiveAdminBypassesOverQuotaWithMeterFixture(t *testing.T) {
	f := newMeterFixture(t, overFreePool, true)
	a := f.commit(t, "a.txt", "a")
	f.git("checkout", "-b", "feature")
	f.seedBranch(t, "feature")
	out := f.push(t, context.Background(), Request{
		RepoPath: f.bare,
		Updates:  []Update{{Old: zeroSHA, New: a, Ref: "refs/heads/feature"}},
		GitEnv:   map[string]string{PusherULIDEnv: f.adminID},
	})
	if out.ExitCode != 0 {
		t.Fatalf("exit %d stderr %q; want the admin push accepted", out.ExitCode, out.Stderr)
	}
	if got := f.used(t); got != 1 {
		t.Errorf("metered %d; want 1", got)
	}
}

// TestPreReceiveProtectsRegistryBaseBranch: the protected trunk is the
// registry's default branch, not a hard-coded "main", and the refusal text
// is exact.
func TestPreReceiveProtectsRegistryBaseBranch(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	if err := f.reg.Delete(context.Background(), "acme", "proj"); err != nil {
		t.Fatal(err)
	}
	if err := f.reg.Create(context.Background(), registry.Repo{
		ID:        repotest.ID("acme", "proj"),
		Namespace: "acme", Name: "proj", OwnerULID: "owner", CreatedAt: "t",
		Visibility: registry.VisibilityPrivate, DefaultBranch: "trunk",
	}); err != nil {
		t.Fatal(err)
	}
	a := f.commit(t, "a.txt", "a")
	b := f.commit(t, "b.txt", "b")
	f.git("branch", "trunk", a)
	f.seedBranch(t, "trunk")

	out := f.preReceive(t, context.Background(), Request{
		RepoPath: f.bare,
		Updates:  []Update{{Old: a, New: b, Ref: "refs/heads/trunk"}},
	})
	if want := "refusing direct push to refs/heads/trunk: use gs submit\n"; out.ExitCode != 1 || out.Stderr != want {
		t.Fatalf("exit %d stderr %q; want exit 1 stderr %q", out.ExitCode, out.Stderr, want)
	}
	// main is an ordinary branch in this repo.
	out = f.preReceive(t, context.Background(), Request{
		RepoPath: f.bare,
		Updates:  []Update{{Old: zeroSHA, New: b, Ref: "refs/heads/main"}},
	})
	if out.ExitCode != 0 {
		t.Fatalf("push to main: exit %d stderr %q; want accepted", out.ExitCode, out.Stderr)
	}
}

// TestPreReceiveRefusalTextIsExact pins the remaining pre-receive refusals'
// bytes: batch shape and reserved names.
func TestPreReceiveRefusalTextIsExact(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	a := f.commit(t, "a.txt", "a")
	f.git("checkout", "-b", "feature")
	f.seedBranch(t, "feature")
	blob := f.hashManifest(t, &manifest.Manifest{
		Branch: "feature", BranchTip: a,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}},
	})
	mref := "refs/gitstack/branches/feature/manifest"
	cases := []struct {
		name    string
		updates []Update
		want    string
	}{
		{"other namespace", []Update{{Old: zeroSHA, New: a, Ref: "refs/for/main"}},
			"remote: refusing update to refs/for/main - only refs/heads/*, refs/tags/*, refs/lanes/<you>/* and their manifests are permitted\n"},
		{"tag with a branch", []Update{{Old: zeroSHA, New: a, Ref: "refs/tags/v1"}, {Old: zeroSHA, New: a, Ref: "refs/heads/x"}},
			"remote: error: a tag push carries only tags; push branches with gs push and tags with gs tag\n"},
		{"two branches", []Update{{Old: zeroSHA, New: a, Ref: "refs/heads/x"}, {Old: zeroSHA, New: a, Ref: "refs/heads/y"}},
			"remote: pushing multiple branches in one push is unsupported\n"},
		{"dash", []Update{{Old: zeroSHA, New: a, Ref: "refs/heads/-x"}},
			"remote: refusing branch name \"-x\": branch names must not start with a dash\n"},
		{"ci", []Update{{Old: zeroSHA, New: a, Ref: "refs/heads/gitstack/ci/R1"}},
			"remote: refusing branch name \"gitstack/ci/R1\": gitstack/ci/ is reserved for CI runs (gs review ci)\n"},
		{"mismatch", []Update{{Old: zeroSHA, New: a, Ref: "refs/heads/x"}, {Old: zeroSHA, New: blob, Ref: mref}},
			"remote: branch and manifest refs refer to different branches\n"},
	}
	for _, c := range cases {
		out := f.preReceive(t, context.Background(), Request{RepoPath: f.bare, Updates: c.updates})
		if out.ExitCode != 1 || out.Stderr != c.want {
			t.Errorf("%s: exit %d stderr %q; want exit 1 stderr %q", c.name, out.ExitCode, out.Stderr, c.want)
		}
	}
}

// TestPostReceivePublishesReviewEvents pins the live-update fan-out of an
// accepted review push: one review.updated per allocated patchset on the
// review, branch and repo topics, then one review.stack_changed on the
// branch and repo topics, all before post-receive replies.
func TestPostReceivePublishesReviewEvents(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	bus := events.New()
	f.rewire(func(d *pushPathDeps) { d.bus = bus })
	sub := bus.Subscribe(events.RepoTopic(repotest.ID("acme", "proj")))
	defer sub.Close()

	a := f.commit(t, "a.txt", "a")
	b := f.commit(t, "b.txt", "b")
	f.git("checkout", "-b", "feature")
	f.seedBranch(t, "feature")
	blob := f.hashManifest(t, &manifest.Manifest{
		Branch: "feature", BranchTip: b,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: a}, {ReviewID: "R2", TipSHA: b}},
	})
	out := f.push(t, context.Background(), Request{RepoPath: f.bare, Updates: []Update{
		{Old: zeroSHA, New: b, Ref: "refs/heads/feature"},
		{Old: zeroSHA, New: blob, Ref: "refs/gitstack/branches/feature/manifest"},
	}})
	if out.ExitCode != 0 || out.Stderr != "" {
		t.Fatalf("exit %d stderr %q", out.ExitCode, out.Stderr)
	}

	var got []string
	for len(got) < 3 {
		select {
		case ev := <-sub.Ch():
			got = append(got, fmt.Sprintf("%s %s %s", ev.Name, ev.Payload, strings.Join(ev.Topics, ",")))
		default:
			t.Fatalf("events published before reply = %q; want 3", got)
		}
	}
	// Topics name the repo by its id, not acme/proj.
	id := repotest.ID("acme", "proj")
	want := []string{
		`review.updated {"kind":"initial","patchset":1,"review_id":"R1"} review:` + id + `:R1,branch:` + id + `:feature,repo:` + id,
		`review.updated {"kind":"initial","patchset":1,"review_id":"R2"} review:` + id + `:R2,branch:` + id + `:feature,repo:` + id,
		`review.stack_changed {"branch":"feature"} branch:` + id + `:feature,repo:` + id,
	}
	if !slices.Equal(got, want) {
		t.Errorf("events:\n got %q\nwant %q", got, want)
	}
	select {
	case ev := <-sub.Ch():
		t.Errorf("unexpected extra event %s %s", ev.Name, ev.Payload)
	default:
	}
}

// TestPostReceiveMirrorFailingLines pins the gs-mirror-failing lines an
// accepted push prints when the repo's GitHub mirror has failing refs: they
// come after the review output on stderr, one per failing ref, and only
// when a mirror is wired and enabled for the repo.
func TestPostReceiveMirrorFailingLines(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	if err := f.reg.SetGitHubLink(context.Background(), "acme", "proj", registry.GitHubLink{
		Owner: "acme", Repo: "proj", InstallationID: 7, MirrorEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.reg.SetGitHubMirrorRefStatus(context.Background(), "acme", "proj", "refs/heads/main", "abc",
		"2026-07-14T02:00:00Z", "push rejected:\nprotected branch"); err != nil {
		t.Fatal(err)
	}
	a := f.commit(t, "a.txt", "a")
	f.git("checkout", "-b", "feature")
	f.seedBranch(t, "feature")
	push := Request{RepoPath: f.bare, Updates: []Update{{Old: zeroSHA, New: a, Ref: "refs/heads/feature"}}}

	// No mirror wired (no GitHub App configured): silent.
	if out := f.push(t, context.Background(), push); out.ExitCode != 0 || out.Stderr != "" {
		t.Fatalf("no mirror: exit %d stderr %q; want silent accept", out.ExitCode, out.Stderr)
	}

	f.rewire(func(d *pushPathDeps) { d.mirror = &githubapp.Mirror{Repos: f.reg} })
	b := f.commit(t, "b.txt", "b")
	f.seedBranch(t, "feature")
	push.Updates = []Update{{Old: a, New: b, Ref: "refs/heads/feature"}}
	out := f.push(t, context.Background(), push)
	want := "gs-mirror-failing refs/heads/main 2026-07-14T02:00:00Z push rejected: protected branch\n"
	if out.ExitCode != 0 || out.Stderr != want {
		t.Fatalf("exit %d stderr %q; want %q", out.ExitCode, out.Stderr, want)
	}
}

// TestPostReceiveSweepsStaleCIRequest: an accepted push retires CI requests
// whose review is gone (here: never existed), when a mirror is wired. With no
// mirror the request is left alone.
func TestPostReceiveSweepsStaleCIRequest(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	a := f.commit(t, "a.txt", "a")
	f.git("checkout", "-b", "feature")
	f.seedBranch(t, "feature")
	if err := storetest.SetCIRequest(context.Background(), f.bare, "R9", a); err != nil {
		t.Fatal(err)
	}
	ciRequested := func() bool {
		t.Helper()
		reqs, err := storetest.CIRequests(context.Background(), f.bare)
		if err != nil {
			t.Fatal(err)
		}
		return reqs["R9"] != ""
	}
	push := Request{RepoPath: f.bare, Updates: []Update{{Old: zeroSHA, New: a, Ref: "refs/heads/feature"}}}

	if out := f.push(t, context.Background(), push); out.ExitCode != 0 {
		t.Fatalf("exit %d stderr %q", out.ExitCode, out.Stderr)
	}
	if !ciRequested() {
		t.Fatal("CI request swept with no mirror wired")
	}

	f.rewire(func(d *pushPathDeps) {
		d.mirror = &githubapp.Mirror{Repos: f.reg}
		d.git = ciRequestsGit{bare: f.bare}
	})
	b := f.commit(t, "b.txt", "b")
	f.seedBranch(t, "feature")
	push.Updates = []Update{{Old: a, New: b, Ref: "refs/heads/feature"}}
	if out := f.push(t, context.Background(), push); out.ExitCode != 0 {
		t.Fatalf("exit %d stderr %q", out.ExitCode, out.Stderr)
	}
	if ciRequested() {
		t.Error("stale CI request survived an accepted push")
	}
}

// TestPostReceiveRecordFailureStillMetersAndReplies: when recording a
// committed review push fails, post-receive still exits 0 (git has moved the
// refs), says so on stderr, and still meters the push.
func TestPostReceiveRecordFailureStillMetersAndReplies(t *testing.T) {
	f := newMeterFixture(t, 0, false)
	a := f.commit(t, "a.txt", "a")
	f.git("checkout", "-b", "feature")
	f.seedBranch(t, "feature")
	// A manifest blob that is not JSON: pre-receive is skipped, post-receive
	// cannot read it.
	blob := hashBlobForHookTest(t, f.bare, []byte("not json"))
	req := Request{RepoPath: f.bare, Updates: []Update{
		{Old: zeroSHA, New: a, Ref: "refs/heads/feature"},
		{Old: zeroSHA, New: blob, Ref: "refs/gitstack/branches/feature/manifest"},
	}}
	applyUpdateRefs(t, f.bare, req.Updates)
	out := f.postReceive(t, context.Background(), req)
	want := "remote: error: the push is saved, but its review records could not be written: "
	if out.ExitCode != 0 || !strings.HasPrefix(out.Stderr, want) {
		t.Fatalf("exit %d stderr %q; want exit 0 and %q", out.ExitCode, out.Stderr, want)
	}
	if got := f.used(t); got != 1 {
		t.Errorf("metered %d; want 1", got)
	}
}
