package repocache

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/oklog/ulid/v2"
)

// copier is a Manager that only copies volume repos in, as the shadow's:
// no hooks folder.
func (e *env) copier(t *testing.T) *Manager {
	t.Helper()
	m, err := New(context.Background(), Options{
		Root: t.TempDir(), Refs: e.refs, Objects: e.objs, Holder: "shadow-" + ulid.Make().String(),
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// volumeRepo is a bare repo standing in for one on the server's volume.
func volumeRepo(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "vol.git")
	if out, err := gitcmd.Command(context.Background(), gitcmd.Options{}, "init", "--quiet", "--bare", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	return dir
}

func setRef(t *testing.T, dir, ref, oid string) { plain(t, dir, "", "update-ref", ref, oid) }

func copyNow(t *testing.T, m *Manager, repo, dir string) CopyResult {
	t.Helper()
	ctx := context.Background()
	v, err := ReadFolder(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.Copy(ctx, repo, dir, v, CopyOptions{})
	if err != nil {
		t.Fatalf("copy: %v", err)
	}
	return res
}

// wantSameAsVolume fails unless the truth's rows are exactly the volume
// repo's stored refs, and a rebuild from the truth alone has the same
// refs and HEAD and passes a full fsck.
func (e *env) wantSameAsVolume(t *testing.T, repo, dir string) {
	t.Helper()
	ctx := context.Background()
	v, err := ReadFolder(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := e.truth(t, repo)
	if d := DiffRefs(v.Refs, rows, "volume", "rows"); len(d) > 0 {
		t.Fatalf("rows differ from the volume:\n%s", strings.Join(d, "\n"))
	}
	out := filepath.Join(t.TempDir(), "rebuilt.git")
	rep, err := Rebuild(ctx, e.refs, e.objs, repo, out)
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	rebuilt, err := ReadFolder(ctx, out)
	if err != nil {
		t.Fatal(err)
	}
	if d := DiffRefs(v.Refs, rebuilt.Refs, "volume", "rebuilt"); len(d) > 0 {
		t.Fatalf("the rebuild differs from the volume:\n%s", strings.Join(d, "\n"))
	}
	if v.Head != "" && rebuilt.Head != v.Head {
		t.Fatalf("rebuilt HEAD %q, volume %q", rebuilt.Head, v.Head)
	}
	if rep.Refs != len(v.Refs) {
		t.Fatalf("rebuild report %+v for %d refs", rep, len(v.Refs))
	}
}

// A first copy makes the repo's row and stores everything; a copy with
// nothing new changes nothing; later copies carry updates, creates,
// deletes and a default-branch change, and the truth always rebuilds to
// the volume repo.
func TestCopyConvergesOnTheVolume(t *testing.T) {
	e := newEnv(t)
	m := e.copier(t)
	vol := volumeRepo(t)
	repo := ulid.Make().String()

	c1 := commitIn(t, vol, "", map[string]string{"a": "1"}, "one")
	c2 := commitIn(t, vol, c1, map[string]string{"b": "2"}, "two")
	setRef(t, vol, "refs/heads/main", c2)
	setRef(t, vol, "refs/gitstack/reviews/R1/patchsets/1", c1)
	plain(t, vol, "", "symbolic-ref", "HEAD", "refs/heads/main")
	// Per-worktree refs are never rows.
	setRef(t, vol, "refs/worktree/x", c1)

	res := copyNow(t, m, repo, vol)
	if !res.Created || res.Updates != 2 || res.Pack == "" || res.Objects == 0 {
		t.Fatalf("first copy: %+v", res)
	}
	e.wantSameAsVolume(t, repo, vol)

	again := copyNow(t, m, repo, vol)
	if again.Created || again.Updates != 0 || again.Pack != "" || again.Version != res.Version {
		t.Fatalf("a copy with nothing new: %+v (first %+v)", again, res)
	}

	c3 := commitIn(t, vol, c2, map[string]string{"c": "3"}, "three")
	setRef(t, vol, "refs/heads/main", c3)
	setRef(t, vol, "refs/heads/dev", c3)
	plain(t, vol, "", "update-ref", "-d", "refs/gitstack/reviews/R1/patchsets/1")
	plain(t, vol, "", "symbolic-ref", "HEAD", "refs/heads/dev")
	res = copyNow(t, m, repo, vol)
	if res.Updates != 3 || !res.HeadMoved || res.Objects != 3 {
		t.Fatalf("second copy: %+v (want 3 updates, the head moved, and one commit's 3 objects)", res)
	}
	e.wantSameAsVolume(t, repo, vol)
	if st, _ := e.refs.State(context.Background(), repo); st.DefaultBranch != "dev" {
		t.Fatalf("default branch %q", st.DefaultBranch)
	}
	e.wantIntact(t, repo)
}

// A copy that dies after its upload changes no row and leaves its upload
// recorded, for the orphan sweep; the next copy uploads again under a
// fresh name and commits. A failed upload is the same story.
func TestCopyRetriesAfterAFailure(t *testing.T) {
	e := newEnv(t)
	m := e.copier(t)
	vol := volumeRepo(t)
	repo := ulid.Make().String()
	c1 := commitIn(t, vol, "", map[string]string{"a": "1"}, "one")
	setRef(t, vol, "refs/heads/main", c1)
	ctx := context.Background()
	v, err := ReadFolder(ctx, vol)
	if err != nil {
		t.Fatal(err)
	}

	crash := errors.New("server died")
	if _, err := m.Copy(ctx, repo, vol, v, CopyOptions{AfterUpload: func(context.Context) error { return crash }}); !errors.Is(err, crash) {
		t.Fatalf("copy with a crash after the upload: %v", err)
	}
	if rows, _ := e.truth(t, repo); len(rows) != 0 {
		t.Fatalf("rows after the crash: %v", rows)
	}
	// The pack and its index are in the bucket with no row, and recorded
	// as an upload: the sweep's evidence, not an unrecorded file.
	if got := e.orphans(t, repo); len(got) != 2 {
		t.Fatalf("files without a row after the crash: %v", got)
	}
	if rep := e.wantIntact(t, repo); len(rep.Unrecorded) != 0 {
		t.Fatalf("the crashed copy's upload is unrecorded: %v", rep.Unrecorded)
	}

	e.objs.FailPuts(1)
	if _, err := m.Copy(ctx, repo, vol, v, CopyOptions{}); err == nil {
		t.Fatal("a copy whose upload failed succeeded")
	}
	res := copyNow(t, m, repo, vol)
	if res.Updates != 1 || res.Pack == "" {
		t.Fatalf("copy after the failures: %+v", res)
	}
	e.wantSameAsVolume(t, repo, vol)
}

// A copy too big for one pack goes up as several, each recorded as it
// lands. When the bucket fails it part way (here it stores the third
// pack's bytes and answers with a failure), the packs it stored are kept,
// with rows, and the next attempt uploads only what is still missing,
// though another write came in between: the upload does not grow with
// every failed attempt. The sweep never takes a kept pack for an orphan;
// it deletes only the failed attempt's unrecorded file.
func TestCopyResumesWhatAFailedAttemptStored(t *testing.T) {
	e := newEnv(t)
	m := e.copier(t)
	vol := volumeRepo(t)
	repo := ulid.Make().String()
	ctx := context.Background()
	c := commitIn(t, vol, "", map[string]string{"README": "hi"}, "root")
	setRef(t, vol, "refs/heads/main", c)
	copyNow(t, m, repo, vol)

	// Four commits of about 700 KiB each that will not compress: with a
	// 1 MiB bound, about one per pack.
	for i := range 4 {
		blob := make([]byte, 700<<10)
		if _, err := rand.Read(blob); err != nil {
			t.Fatal(err)
		}
		c = commitIn(t, vol, c, map[string]string{fmt.Sprintf("big-%d", i): string(blob)}, fmt.Sprintf("big %d", i))
	}
	setRef(t, vol, "refs/heads/main", c)
	opts := CopyOptions{PackBytes: 1 << 20}
	puts := 0
	e.objs.AfterPut(func(key string) error {
		if puts++; puts == 5 { // the third pack's .pack
			return errors.New("the bucket timed out after storing the bytes")
		}
		return nil
	})
	v, err := ReadFolder(ctx, vol)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Copy(ctx, repo, vol, v, opts); err == nil {
		t.Fatal("a copy the bucket failed part way succeeded")
	}
	e.objs.AfterPut(nil)
	truth, _ := e.truth(t, repo)
	if truth["refs/heads/main"] == c {
		t.Fatal("the failed copy moved main")
	}
	kept, err := e.refs.PacksAheadOfRefs(ctx, repo)
	if err != nil || len(kept) != 2 {
		t.Fatalf("packs kept from the failed attempt: %v %v, want the two it stored", kept, err)
	}
	keptObjects := 0
	for _, p := range kept {
		keptObjects += p.Objects
	}
	e.wantIntact(t, repo)

	// A write meanwhile, then the retry.
	c = commitIn(t, vol, c, map[string]string{"after": "the outage"}, "after")
	setRef(t, vol, "refs/heads/main", c)
	v, err = ReadFolder(ctx, vol)
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.Copy(ctx, repo, vol, v, opts)
	if err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if res.Resumed != keptObjects || res.Objects == 0 || res.Bytes > 2<<20 {
		t.Fatalf("the retry: %+v; want the %d objects the failed attempt stored left out, and at most the two big commits it did not store", res, keptObjects)
	}
	e.wantSameAsVolume(t, repo, vol)
	if ahead, err := e.refs.PacksAheadOfRefs(ctx, repo); err != nil || len(ahead) != 0 {
		t.Fatalf("packs still ahead of the refs after the retry: %v %v", ahead, err)
	}

	// The failed attempt's third pack is the only file no row names; the
	// sweep deletes it and nothing else, and the truth stays whole.
	if got := e.orphans(t, repo); len(got) != 1 || !strings.HasSuffix(got[0], ".pack") {
		t.Fatalf("files no row names: %v, want the third pack's .pack", got)
	}
	res2, err := SweepOrphans(ctx, e.refs, e.objs, SweepOptions{MinAge: time.Microsecond, Repos: []string{repo}})
	if err != nil || len(res2.Deleted) != 2 || !strings.HasSuffix(res2.Deleted[1], ".pack") {
		t.Fatalf("sweep: %+v %v, want the orphan's record (its .pack, and the .idx it never stored)", res2, err)
	}
	if got := e.orphans(t, repo); len(got) != 0 {
		t.Fatalf("files no row names after the sweep: %v", got)
	}
	if rep := e.wantIntact(t, repo); len(rep.Unrecorded) != 0 {
		t.Fatalf("unrecorded files: %v", rep.Unrecorded)
	}
	e.wantSameAsVolume(t, repo, vol)
}

// Postgres lost at the ref commit, after the copy's pack is stored and
// recorded: the pack stays (its row committed before), and the retry
// finds every object in it, so it uploads nothing and commits the refs.
func TestCopyKeepsItsPackWhenTheRefCommitFails(t *testing.T) {
	e := newEnv(t)
	vol := volumeRepo(t)
	repo := ulid.Make().String()
	ctx := context.Background()
	c := commitIn(t, vol, "", map[string]string{"a": "1"}, "one")
	setRef(t, vol, "refs/heads/main", c)
	copyNow(t, e.copier(t), repo, vol)

	proxy, proxied := newPGProxy(t)
	// A short lease: the failed copy cannot free its own while Postgres
	// is away, so the retry waits it out.
	m, err := New(ctx, Options{Root: t.TempDir(), Refs: proxied, Objects: e.objs, LeaseTTL: time.Second,
		Holder: "shadow-" + ulid.Make().String(), Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	c = commitIn(t, vol, c, map[string]string{"b": "2", "c": "3"}, "two")
	setRef(t, vol, "refs/heads/main", c)
	v, err := ReadFolder(ctx, vol)
	if err != nil {
		t.Fatal(err)
	}
	fired := proxy.downOn(false, pgRefWrite)
	if _, err := m.Copy(ctx, repo, vol, v, CopyOptions{}); err == nil {
		t.Fatal("a copy whose ref commit lost Postgres succeeded")
	}
	awaitDrop(t, fired)
	proxy.setDown(false)
	kept, err := e.refs.PacksAheadOfRefs(ctx, repo)
	if err != nil || len(kept) != 1 {
		t.Fatalf("packs kept: %v %v, want the copy's one", kept, err)
	}
	res, err := m.Copy(ctx, repo, vol, v, CopyOptions{})
	if err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if res.Pack != "" || res.Resumed != kept[0].Objects || res.Updates != 1 {
		t.Fatalf("the retry: %+v, want no upload, the %d objects left out, one ref moved", res, kept[0].Objects)
	}
	e.wantSameAsVolume(t, repo, vol)
	if got := e.orphans(t, repo); len(got) != 0 {
		t.Fatalf("files no row names: %v", got)
	}
}

// A ref whose objects the volume lacks is refused: the truth never names
// an object it does not store (rule 2).
func TestCopyRefusesMissingObjects(t *testing.T) {
	e := newEnv(t)
	m := e.copier(t)
	vol := volumeRepo(t)
	repo := ulid.Make().String()
	c1 := commitIn(t, vol, "", map[string]string{"a": "1"}, "one")
	setRef(t, vol, "refs/heads/main", c1)
	// Drop the commit's tree from the volume: the ref now reaches an
	// object that is not there.
	tree := plain(t, vol, "", "rev-parse", c1+"^{tree}")
	if err := os.Remove(filepath.Join(vol, "objects", tree[:2], tree[2:])); err != nil {
		t.Fatal(err)
	}
	v, err := ReadFolder(context.Background(), vol)
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Copy(context.Background(), repo, vol, v, CopyOptions{})
	if err == nil || !strings.Contains(err.Error(), "missing objects") {
		t.Fatalf("copy of a repo missing objects: %v", err)
	}
	if rows, _ := e.truth(t, repo); len(rows) != 0 {
		t.Fatalf("rows after the refusal: %v", rows)
	}
}

// A row target the volume no longer holds (gc pruned it after its ref was
// deleted) does not stop the next copy.
func TestCopyAfterTheVolumePrunedARowTarget(t *testing.T) {
	e := newEnv(t)
	m := e.copier(t)
	vol := volumeRepo(t)
	repo := ulid.Make().String()
	c1 := commitIn(t, vol, "", map[string]string{"a": "1"}, "one")
	gone := commitIn(t, vol, "", map[string]string{"gone": "x"}, "gone")
	setRef(t, vol, "refs/heads/main", c1)
	setRef(t, vol, "refs/heads/old", gone)
	copyNow(t, m, repo, vol)

	plain(t, vol, "", "update-ref", "-d", "refs/heads/old")
	if err := os.Remove(filepath.Join(vol, "objects", gone[:2], gone[2:])); err != nil {
		t.Fatal(err)
	}
	c2 := commitIn(t, vol, c1, map[string]string{"b": "2"}, "two")
	setRef(t, vol, "refs/heads/main", c2)
	res := copyNow(t, m, repo, vol)
	if res.Updates != 2 {
		t.Fatalf("copy: %+v", res)
	}
	e.wantSameAsVolume(t, repo, vol)
}

// Copy never brings back a repo the truth marks deleted.
func TestCopyRefusesADeletedRepo(t *testing.T) {
	e := newEnv(t)
	m := e.copier(t)
	vol := volumeRepo(t)
	repo := ulid.Make().String()
	setRef(t, vol, "refs/heads/main", commitIn(t, vol, "", map[string]string{"a": "1"}, "one"))
	copyNow(t, m, repo, vol)
	if err := e.refs.MarkDeleted(context.Background(), repo); err != nil {
		t.Fatal(err)
	}
	v, _ := ReadFolder(context.Background(), vol)
	if _, err := m.Copy(context.Background(), repo, vol, v, CopyOptions{}); !errors.Is(err, refstore.ErrRepoDeleted) {
		t.Fatalf("copy of a deleted repo: %v", err)
	}
}

// Rebuild refuses a folder that holds anything.
func TestRebuildRefusesAFullFolder(t *testing.T) {
	e := newEnv(t)
	repo := e.newRepo(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Rebuild(context.Background(), e.refs, e.objs, repo, dir); err == nil {
		t.Fatal("rebuild into a folder that holds a file")
	}
}

func TestDiffRefs(t *testing.T) {
	a := map[string]string{"refs/heads/a": "1", "refs/heads/b": "2"}
	b := map[string]string{"refs/heads/b": "3", "refs/heads/c": "4"}
	got := DiffRefs(a, b, "volume", "rows")
	want := []string{
		"refs/heads/a: volume 1, rows absent",
		"refs/heads/b: volume 2, rows 3",
		"refs/heads/c: volume absent, rows 4",
	}
	if !maps.Equal(sliceSet(got), sliceSet(want)) || len(got) != len(want) {
		t.Fatalf("DiffRefs = %q", got)
	}
}

func sliceSet(s []string) map[string]bool {
	m := map[string]bool{}
	for _, v := range s {
		m[v] = true
	}
	return m
}

// A copy makes the rows match the folder, whatever wrote them since the
// copy before: refs another writer moved or deleted go back to the
// folder's values, and the next copy still sees only its own changes.
func TestCopyMakesTheRowsMatchTheFolder(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	m := e.copier(t)
	vol := volumeRepo(t)
	repo := ulid.Make().String()
	c1 := commitIn(t, vol, "", map[string]string{"a": "1"}, "one")
	setRef(t, vol, "refs/heads/main", c1)
	setRef(t, vol, "refs/heads/side", c1)
	copyNow(t, m, repo, vol)

	// Another writer moves main and deletes side, in the truth alone.
	other := volumeRepo(t)
	core := commitIn(t, other, "", map[string]string{"core": "x"}, "written under the core")
	l, err := e.refs.AcquireLease(ctx, repo, "core-"+ulid.Make().String(), refstore.DefaultLeaseTTL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.refs.Commit(ctx, refstore.CommitRequest{Lease: l, Updates: []refstore.Update{
		{Name: "refs/heads/main", Old: c1, New: core}, {Name: "refs/heads/side", Old: c1},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := e.refs.ReleaseLease(ctx, l); err != nil {
		t.Fatal(err)
	}

	if res := copyNow(t, m, repo, vol); res.Updates != 2 {
		t.Fatalf("the copy over the other writer's refs: %+v", res)
	}
	e.wantSameAsVolume(t, repo, vol)
	c2 := commitIn(t, vol, c1, map[string]string{"b": "2"}, "two")
	setRef(t, vol, "refs/heads/main", c2)
	if res := copyNow(t, m, repo, vol); res.Updates != 1 {
		t.Fatalf("the copy after: %+v", res)
	}
}

// Whatever the volume does, its copies never trip the guard: a force push
// that drops commits (their objects pruned), a deleted branch and tag,
// then a push ahead. Only a copy commits the rows in shadow mode, and
// each records its version in the same transaction (no RecordCopy runs
// here at all), so a copy that died after its commit trips nothing
// either.
func TestCopyFollowsTheVolumeRewinding(t *testing.T) {
	e := newEnv(t)
	m := e.copier(t)
	vol := volumeRepo(t)
	repo := ulid.Make().String()
	c1 := commitIn(t, vol, "", map[string]string{"a": "1"}, "one")
	c2 := commitIn(t, vol, c1, map[string]string{"b": "2"}, "two")
	setRef(t, vol, "refs/heads/main", c2)
	setRef(t, vol, "refs/heads/topic", c2)
	setRef(t, vol, "refs/tags/v1", c2)
	copyNow(t, m, repo, vol)

	setRef(t, vol, "refs/heads/main", c1)
	plain(t, vol, "", "update-ref", "-d", "refs/heads/topic")
	plain(t, vol, "", "update-ref", "-d", "refs/tags/v1")
	if err := os.Remove(filepath.Join(vol, "objects", c2[:2], c2[2:])); err != nil {
		t.Fatal(err)
	}
	if res := copyNow(t, m, repo, vol); res.Updates != 3 {
		t.Fatalf("the copy of the rewind: %+v", res)
	}
	e.wantSameAsVolume(t, repo, vol)
	c3 := commitIn(t, vol, c1, map[string]string{"c": "3"}, "three")
	setRef(t, vol, "refs/heads/main", c3)
	if res := copyNow(t, m, repo, vol); res.Updates != 1 {
		t.Fatalf("the copy of a push ahead: %+v", res)
	}
	e.wantSameAsVolume(t, repo, vol)
}
