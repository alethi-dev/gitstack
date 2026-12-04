package push

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/lane"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/stackref"
)

const laneOwner = "01HPABCDEFGHJKMNPQRSTVWXYZ"

// A contributor's push goes to their lane (tip and manifest), never to
// refs/heads, and always leases on the manifest gs last fetched or pushed:
// a manifest someone else moved since refuses the push.
func TestLanePushTargetsTheLaneAndLeasesTheManifest(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	wd := filepath.Join(root, "wd")
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if out, err := exec.Command("git", "init", "-q", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := exec.Command("git", "init", "-q", "-b", "main", wd).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	run(wd, "config", "user.email", "t@t")
	run(wd, "config", "user.name", "t")
	run(wd, "commit", "--allow-empty", "-m", "base")
	run(wd, "remote", "add", "origin", remote)
	run(wd, "push", "-q", "origin", "main")
	if err := lane.SetContributor(ctx, wd, "origin", laneOwner); err != nil {
		t.Fatal(err)
	}
	run(wd, "checkout", "-q", "-b", "fix")
	run(wd, "commit", "--allow-empty", "-m", "fix")
	tip := run(wd, "rev-parse", "HEAD")
	if err := manifest.Save(wd, &manifest.Manifest{Branch: "fix", BranchTip: tip,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Push(ctx, Opts{Workdir: wd}); err != nil {
		t.Fatalf("lane push: %v", err)
	}
	t1 := lane.Target{Stack: stackref.Lane(laneOwner, "fix")}
	if got := run(remote, "rev-parse", t1.TipRef()); got != tip {
		t.Fatalf("lane tip = %s; want %s", got, tip)
	}
	if out, _ := exec.Command("git", "-C", remote, "rev-parse", "--verify", "--quiet", "refs/heads/fix").Output(); len(out) != 0 {
		t.Fatal("a lane push wrote refs/heads/fix")
	}
	pushed := run(remote, "rev-parse", t1.ManifestRef())
	if lease := lane.Lease(ctx, wd, t1); lease != pushed {
		t.Fatalf("lease after push = %q; want the pushed manifest %s", lease, pushed)
	}

	// Someone else (a maintainer) moves the lane's manifest on the server.
	blob := run(remote, "rev-parse", "refs/heads/main^{tree}")
	run(remote, "update-ref", t1.ManifestRef(), blob)
	run(wd, "commit", "--allow-empty", "-m", "more")
	tip2 := run(wd, "rev-parse", "HEAD")
	if err := manifest.Save(wd, &manifest.Manifest{Branch: "fix", BranchTip: tip2,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip2}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Push(ctx, Opts{Workdir: wd}); err == nil {
		t.Fatal("a lane push over a manifest moved since gs last read it was accepted")
	}
	if got := run(remote, "rev-parse", t1.ManifestRef()); got != blob {
		t.Fatalf("the refused push changed the server manifest to %s", got)
	}
}

// A push that sends only the lane's tip (no manifest) leaves the lease on
// the manifest gs last pushed: clearing it would let the next manifest
// push overwrite whatever a maintainer pushed since.
func TestLaneBranchOnlyPushKeepsTheLease(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	wd := filepath.Join(root, "wd")
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if out, err := exec.Command("git", "init", "-q", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := exec.Command("git", "init", "-q", "-b", "main", wd).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	run(wd, "config", "user.email", "t@t")
	run(wd, "config", "user.name", "t")
	run(wd, "commit", "--allow-empty", "-m", "base")
	run(wd, "remote", "add", "origin", remote)
	run(wd, "push", "-q", "origin", "main")
	if err := lane.SetContributor(ctx, wd, "origin", laneOwner); err != nil {
		t.Fatal(err)
	}
	run(wd, "checkout", "-q", "-b", "fix")
	run(wd, "commit", "--allow-empty", "-m", "fix")
	tip := run(wd, "rev-parse", "HEAD")
	if err := manifest.Save(wd, &manifest.Manifest{Branch: "fix", BranchTip: tip,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Push(ctx, Opts{Workdir: wd}); err != nil {
		t.Fatalf("lane push: %v", err)
	}
	t1 := lane.Target{Stack: stackref.Lane(laneOwner, "fix")}
	pushed := run(remote, "rev-parse", t1.ManifestRef())
	if err := manifest.Clear(wd); err != nil {
		t.Fatal(err)
	}
	run(wd, "commit", "--allow-empty", "-m", "more")
	if _, err := Push(ctx, Opts{Workdir: wd}); err != nil {
		t.Fatalf("branch-only lane push: %v", err)
	}
	if lease := lane.Lease(ctx, wd, t1); lease != pushed {
		t.Fatalf("lease after a branch-only push = %q; want the manifest last pushed, %s", lease, pushed)
	}
}

// A lane push pins the branch to its lane (branch.<name>.gitstacklane),
// so a same-named branch a maintainer later creates on the remote never
// turns the contributor's branch into an owner branch. A push that clears
// the manifest clears the lease too: the next push leases on the
// manifest's absence, which is what the server has.
func TestLanePushPinsTheBranchAndClearingDropsTheLease(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	wd := filepath.Join(root, "wd")
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if out, err := exec.Command("git", "init", "-q", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := exec.Command("git", "init", "-q", "-b", "main", wd).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	run(wd, "config", "user.email", "t@t")
	run(wd, "config", "user.name", "t")
	run(wd, "commit", "--allow-empty", "-m", "base")
	run(wd, "remote", "add", "origin", remote)
	run(wd, "push", "-q", "origin", "main")
	if err := lane.SetContributor(ctx, wd, "origin", laneOwner); err != nil {
		t.Fatal(err)
	}
	run(wd, "checkout", "-q", "-b", "fix")
	run(wd, "commit", "--allow-empty", "-m", "fix")
	tip := run(wd, "rev-parse", "HEAD")
	if err := manifest.Save(wd, &manifest.Manifest{Branch: "fix", BranchTip: tip,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}}}); err != nil {
		t.Fatal(err)
	}
	// An earlier push was refused by a block since lifted: a push that
	// goes through drops the block's latch.
	if err := manifest.SavePushRejected(wd, &manifest.PushRejected{Reason: "the maintainers of acme/site blocked you", Code: "blocked"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Push(ctx, Opts{Workdir: wd}); err != nil {
		t.Fatalf("lane push: %v", err)
	}
	if pr, _ := manifest.LoadPushRejected(wd); pr != nil {
		t.Fatalf("block latch after a push that went through = %+v; want none", pr)
	}
	// A maintainer creates a branch named fix; the clone fetches it.
	run(wd, "update-ref", "refs/remotes/origin/fix", run(wd, "rev-parse", "main"))
	if got := lane.For(ctx, wd, "fix"); got.Lane != laneOwner {
		t.Fatalf("after origin gained a fix branch, fix = %+v; want still eve's lane", got)
	}
	t1 := lane.Target{Stack: stackref.Lane(laneOwner, "fix")}
	if _, err := Push(ctx, Opts{Workdir: wd, ClearManifest: true}); err != nil {
		t.Fatalf("clearing push: %v", err)
	}
	if lease := lane.Lease(ctx, wd, t1); lease != "" {
		t.Fatalf("lease after a clearing push = %q; want none", lease)
	}
}

// After a lane's whole stack lands the server retires the lane, manifest
// included, so the lease gs holds names a manifest that is gone. The next
// push must not fail force-with-lease on it ("stale info"): it leases on
// the manifest's absence, which is what the server has, and the server
// then judges the push as it would an owner branch's.
func TestLanePushAfterTheLaneWasRetired(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	wd := filepath.Join(root, "wd")
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if out, err := exec.Command("git", "init", "-q", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := exec.Command("git", "init", "-q", "-b", "main", wd).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	run(wd, "config", "user.email", "t@t")
	run(wd, "config", "user.name", "t")
	run(wd, "commit", "--allow-empty", "-m", "base")
	run(wd, "remote", "add", "origin", remote)
	run(wd, "push", "-q", "origin", "main")
	if err := lane.SetContributor(ctx, wd, "origin", laneOwner); err != nil {
		t.Fatal(err)
	}
	run(wd, "checkout", "-q", "-b", "fix")
	run(wd, "commit", "--allow-empty", "-m", "fix")
	tip := run(wd, "rev-parse", "HEAD")
	if err := manifest.Save(wd, &manifest.Manifest{Branch: "fix", BranchTip: tip,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Push(ctx, Opts{Workdir: wd}); err != nil {
		t.Fatalf("lane push: %v", err)
	}
	// The stack lands; the server retires the lane.
	t1 := lane.Target{Stack: stackref.Lane(laneOwner, "fix")}
	run(remote, "update-ref", "-d", t1.ManifestRef())
	run(remote, "update-ref", "-d", t1.TipRef())

	run(wd, "commit", "--allow-empty", "-m", "more")
	tip2 := run(wd, "rev-parse", "HEAD")
	if err := manifest.Save(wd, &manifest.Manifest{Branch: "fix", BranchTip: tip2,
		Reviews: []manifest.ManifestRow{{ReviewID: "R2", TipSHA: tip2}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Push(ctx, Opts{Workdir: wd}); err != nil {
		t.Fatalf("push after the lane was retired: %v", err)
	}
	if got, lease := run(remote, "rev-parse", t1.ManifestRef()), lane.Lease(ctx, wd, t1); lease != got {
		t.Fatalf("lease = %q; want the manifest just pushed, %s", lease, got)
	}
}
