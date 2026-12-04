package repocache

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/oklog/ulid/v2"
)

// Production keeps the shadow's scratch off the data volume, on the
// container's own disk, so a git command that writes a temporary file in
// a volume repo and renames it into the scratch fails with EXDEV (the
// first shadow run, 2026-10-19: pack-objects wrote its pack in the volume
// repo's objects/pack, then could not move it). Here the volume repo and
// the copier's folder are on two file systems, as there: copies, a
// compaction of their packs, a full integrity check and a rebuild all
// work, and the copies leave the volume repo exactly as they found it.
func TestCopyWithTheScratchOnAnotherDisk(t *testing.T) {
	e := newEnv(t)
	vol := volumeRepo(t)
	scratch := gittest.OtherDevice(t, vol)
	ctx := context.Background()
	m, err := New(ctx, Options{
		Root: filepath.Join(scratch, "work"), Refs: e.refs, Objects: e.objs, Holder: "shadow-" + ulid.Make().String(),
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	repo := ulid.Make().String()

	c1 := commitIn(t, vol, "", map[string]string{"a": "1", "b": "2"}, "one")
	c2 := commitIn(t, vol, c1, map[string]string{"a": "1 and more"}, "two")
	setRef(t, vol, "refs/heads/main", c2)
	plain(t, vol, "", "symbolic-ref", "HEAD", "refs/heads/main")
	// Packed, as a gc leaves a volume repo, plus a loose commit on top:
	// the copy reads both.
	plain(t, vol, "", "repack", "-a", "-d", "-q")
	setRef(t, vol, "refs/heads/topic", commitIn(t, vol, c2, map[string]string{"c": "3"}, "three"))

	before := snapshotTree(t, vol)
	if res := copyNow(t, m, repo, vol); !res.Created || res.Pack == "" || res.Objects == 0 {
		t.Fatalf("first copy: %+v", res)
	}
	wantSameTree(t, vol, before)

	setRef(t, vol, "refs/heads/main", commitIn(t, vol, c2, map[string]string{"d": "4"}, "four"))
	before = snapshotTree(t, vol)
	if res := copyNow(t, m, repo, vol); res.Updates != 1 || res.Objects != 3 {
		t.Fatalf("second copy: %+v (want one update of one commit's 3 objects)", res)
	}
	wantSameTree(t, vol, before)
	e.wantSameAsVolume(t, repo, vol)

	// The two uploads merge into one, in the scratch.
	if res, err := m.Compact(ctx, repo, CompactOptions{MinAge: time.Microsecond, FoldFraction: 1e-6}); err != nil || len(res.Replaced) != 2 {
		t.Fatalf("compaction: %+v, %v", res, err)
	}
	if _, err := CheckIntegrityFull(ctx, e.refs, e.objs, repo, scratch); err != nil {
		t.Fatalf("full integrity check: %v", err)
	}
	e.wantSameAsVolume(t, repo, vol)
}

// snapshotTree is every file under dir with its size, mode and time.
func snapshotTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		out[rel] = fmt.Sprintf("%d %v %s", fi.Size(), fi.Mode(), fi.ModTime().Format(time.RFC3339Nano))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// wantSameTree fails unless dir is as before saw it: read-only work left
// no file behind and changed none.
func wantSameTree(t *testing.T, dir string, before map[string]string) {
	t.Helper()
	after := snapshotTree(t, dir)
	if maps.Equal(before, after) {
		return
	}
	var diff []string
	for p, a := range after {
		if b, ok := before[p]; !ok {
			diff = append(diff, "added "+p)
		} else if a != b {
			diff = append(diff, "changed "+p)
		}
	}
	for p := range before {
		if _, ok := after[p]; !ok {
			diff = append(diff, "removed "+p)
		}
	}
	slices.Sort(diff)
	t.Fatalf("the copy changed the volume repo %s: %v", dir, diff)
}

// A volume repo under a folder whose name holds ':', '"' and '\' copies:
// the copy names its objects as one quoted alternate.
func TestCopyFromAnOddVolumePath(t *testing.T) {
	e := newEnv(t)
	m := e.copier(t)
	parent := filepath.Join(t.TempDir(), `a:b"c\d`)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	vol := filepath.Join(parent, "vol.git")
	if out, err := gitcmd.Command(context.Background(), gitcmd.Options{}, "init", "--quiet", "--bare", vol).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	repo := ulid.Make().String()
	setRef(t, vol, "refs/heads/main", commitIn(t, vol, "", map[string]string{"a": "1"}, "one"))
	before := snapshotTree(t, vol)
	if res := copyNow(t, m, repo, vol); res.Pack == "" || res.Objects != 3 {
		t.Fatalf("copy: %+v", res)
	}
	wantSameTree(t, vol, before)
	e.wantSameAsVolume(t, repo, vol)
}
