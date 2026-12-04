package gitcmd

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Every server git command carries the housekeeping -c set, before the
// subcommand, whatever else the options ask for.
func TestCommandTurnsOffAutomaticHousekeeping(t *testing.T) {
	for name, opts := range map[string]Options{
		"default":      {},
		"receive-pack": {Hooks: HooksEnabled, HooksDir: "/srv/hooks"},
		"network":      {Network: true, GitDir: "/srv/repo.git"},
	} {
		cmd := Command(context.Background(), opts, "fetch", "origin")
		args := cmd.Args[1:]
		sub := slices.Index(args, "fetch")
		for i := 0; i+1 < len(HousekeepingConfig()); i += 2 {
			kv := HousekeepingConfig()[i+1]
			at := slices.Index(args, kv)
			if at < 1 || args[at-1] != "-c" || at > sub {
				t.Errorf("%s: %q missing before the subcommand: %v", name, kv, args)
			}
		}
	}
}

// autoGCRepo builds a source repo with two unrelated branches, a and b,
// and a bare destination set up so that git's automatic gc runs, attached,
// the moment a second pack arrives: every transfer is kept as a pack
// (unpackLimit=1), two packs is past gc.autoPackLimit, and gc.autoDetach
// is off so the gc finishes before the command returns. The destination
// already holds branch a as one pack.
func autoGCRepo(t *testing.T) (src, dst string) {
	t.Helper()
	dir := t.TempDir()
	src = filepath.Join(dir, "src.git")
	rawGit(t, "", "init", "--quiet", "--bare", src)
	for _, branch := range []string{"a", "b"} {
		blob := rawGit(t, branch+"\n", "--git-dir", src, "hash-object", "-w", "--stdin")
		tree := rawGit(t, "100644 blob "+blob+"\t"+branch+".txt\n", "--git-dir", src, "mktree")
		c := rawGit(t, "", "--git-dir", src, "commit-tree", tree, "-m", branch)
		rawGit(t, "", "--git-dir", src, "update-ref", "refs/heads/"+branch, c)
	}
	dst = filepath.Join(dir, "dst.git")
	rawGit(t, "", "init", "--quiet", "--bare", dst)
	for _, kv := range [][2]string{
		{"gc.autoPackLimit", "1"}, {"gc.autoDetach", "false"},
		{"fetch.unpackLimit", "1"}, {"receive.unpackLimit", "1"},
	} {
		rawGit(t, "", "--git-dir", dst, "config", kv[0], kv[1])
	}
	rawGit(t, "", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "--git-dir", dst, "fetch", "--quiet", src, "a:refs/heads/a")
	if n := packCount(t, dst); n != 1 {
		t.Fatalf("setup: %d packs, want 1", n)
	}
	return src, dst
}

// packCount is the number of packs count-objects reports.
func packCount(t *testing.T, repo string) int {
	t.Helper()
	for _, l := range strings.Split(rawGit(t, "", "--git-dir", repo, "count-objects", "-v"), "\n") {
		if v, ok := strings.CutPrefix(l, "packs: "); ok {
			n, err := strconv.Atoi(v)
			if err != nil {
				t.Fatalf("count-objects packs %q: %v", v, err)
			}
			return n
		}
	}
	t.Fatalf("count-objects printed no packs line")
	return 0
}

// A fetch through Command starts no automatic gc. The control shows the
// same fetch without the housekeeping set does: it repacks the two packs
// into one before returning.
func TestHousekeepingStopsFetchAutoGC(t *testing.T) {
	src, control := autoGCRepo(t)
	rawGit(t, "", "--git-dir", control, "fetch", "--quiet", src, "b:refs/heads/b")
	if n := packCount(t, control); n != 1 {
		t.Fatalf("control: %d packs after a plain fetch, want 1 (auto gc did not run, so this test proves nothing)", n)
	}

	src, dst := autoGCRepo(t)
	cmd := Command(context.Background(), Options{GitDir: dst}, "fetch", "--quiet", src, "b:refs/heads/b")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fetch: %v\n%s", err, out)
	}
	if n := packCount(t, dst); n != 2 {
		t.Fatalf("%d packs after a Command fetch, want 2 (auto gc ran)", n)
	}
}

// receive-pack run with the housekeeping set starts no automatic gc after
// a push; the same push to a plain receive-pack does.
func TestHousekeepingStopsReceivePackAutoGC(t *testing.T) {
	push := func(src, dst, receivePack string) {
		t.Helper()
		rawGit(t, "", "--git-dir", src, "push", "--quiet", "--receive-pack="+receivePack, dst, "refs/heads/b")
	}
	src, control := autoGCRepo(t)
	push(src, control, "git receive-pack")
	if n := packCount(t, control); n != 1 {
		t.Fatalf("control: %d packs after a plain push, want 1 (auto gc did not run, so this test proves nothing)", n)
	}

	src, dst := autoGCRepo(t)
	push(src, dst, "git "+strings.Join(HousekeepingConfig(), " ")+" receive-pack")
	if n := packCount(t, dst); n != 2 {
		t.Fatalf("%d packs after a push with the housekeeping set, want 2 (auto gc ran)", n)
	}
	if _, err := os.Stat(filepath.Join(dst, "gc.log")); err == nil {
		t.Error("gc.log written: a gc ran")
	}
}
