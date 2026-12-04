package lane

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/stackref"
)

const me = "01HPABCDEFGHJKMNPQRSTVWXYZ"
const alice = "01HQABCDEFGHJKMNPQRSTVWXYZ"

func initRepo(t *testing.T) string {
	t.Helper()
	wd := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", "--initial-branch=main", wd).CombinedOutput(); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "-C", wd, "remote", "add", "origin", "https://example.test/a/b.git").CombinedOutput(); err != nil {
		t.Fatalf("remote: %v\n%s", err, out)
	}
	return wd
}

func TestTargets(t *testing.T) {
	owner := Target{stackref.Owner("fix")}
	if owner.Key() != "fix" || owner.TipRef() != "refs/heads/fix" || owner.ManifestRef() != "refs/gitstack/branches/fix/manifest" ||
		owner.Tracking("origin") != "refs/remotes/origin/fix" || owner.Upstream("origin") != "origin/fix" {
		t.Errorf("owner target = %+v", owner)
	}
	l := Target{stackref.Lane(me, "fix")}
	if l.Key() != "@"+me+"/fix" || l.TipRef() != "refs/lanes/"+me+"/fix" ||
		l.ManifestRef() != "refs/gitstack/lanes/"+me+"/fix/manifest" ||
		l.Tracking("origin") != "refs/remotes/origin/lanes/"+me+"/fix" || l.Upstream("origin") != "origin/lanes/"+me+"/fix" ||
		l.FetchRefspec("origin") != "+refs/lanes/"+me+"/fix:refs/remotes/origin/lanes/"+me+"/fix" {
		t.Errorf("lane target = %+v", l)
	}
}

// A contributor's clone puts every branch but the default one in their
// lane; a maintainer's checkout of a lane marks that branch alone.
func TestForReadsTheClone(t *testing.T) {
	ctx := context.Background()
	wd := initRepo(t)
	if got := For(ctx, wd, "fix"); got.IsLane() {
		t.Fatalf("plain clone: %+v", got)
	}
	if err := SetBranchLane(ctx, wd, "origin", "theirs", alice); err != nil {
		t.Fatal(err)
	}
	if got := For(ctx, wd, "theirs"); got.Lane != alice {
		t.Errorf("maintainer checkout: %+v", got)
	}
	if err := SetContributor(ctx, wd, "origin", me); err != nil {
		t.Fatal(err)
	}
	if err := SetContributor(ctx, wd, "origin", me); err != nil {
		t.Fatal(err)
	}
	if got := For(ctx, wd, "fix"); got.Lane != me {
		t.Errorf("contributor branch: %+v", got)
	}
	if got := For(ctx, wd, "main"); got.IsLane() {
		t.Errorf("the default branch is never a lane: %+v", got)
	}
	if got := For(ctx, wd, "theirs"); got.Lane != alice {
		t.Errorf("a branch's own lane wins: %+v", got)
	}
	// A branch the remote has is the repo's, not the contributor's, and so
	// is the default branch when origin/HEAD names another one.
	empty := strings.TrimSpace(string(must(exec.Command("git", "-C", wd, "hash-object", "-t", "tree", "-w", "--stdin").Output())))
	mk := exec.Command("git", "-C", wd, "commit-tree", empty, "-m", "x")
	mk.Env = append(mk.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	head := strings.TrimSpace(string(must(mk.Output())))
	for _, ref := range []string{"refs/remotes/origin/release", "refs/remotes/origin/trunk"} {
		if out, err := exec.Command("git", "-C", wd, "update-ref", ref, head).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	if out, err := exec.Command("git", "-C", wd, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if got := For(ctx, wd, "release"); got.IsLane() {
		t.Errorf("a branch origin has: %+v; want an owner branch", got)
	}
	if got := For(ctx, wd, "trunk"); got.IsLane() {
		t.Errorf("origin's default branch: %+v; want an owner branch", got)
	}
	out, _ := exec.Command("git", "-C", wd, "config", "--get-all", "remote.origin.fetch").Output()
	if n := strings.Count(string(out), LaneFetchRefspec("origin", me)); n != 1 {
		t.Errorf("fetch refspecs:\n%s\nwant the lane refspec once", out)
	}
	SetWorkdir(wd)
	defer SetWorkdir("")
	if Key(ctx, "fix") != "@"+me+"/fix" || Key(ctx, "trunk") != "trunk" || Key(ctx, "@x/y") != "@x/y" {
		t.Errorf("Key: %q %q", Key(ctx, "fix"), Key(ctx, "trunk"))
	}
}

func must(out []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return out
}
