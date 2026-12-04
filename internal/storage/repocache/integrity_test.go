package repocache

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

func TestIntegrityPassesAHealthyRepo(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main", "refs/heads/topic", "refs/gitstack/reviews/R1/meta")
	wr.del("refs/heads/topic")
	rep := e.wantIntact(t, wr.repo)
	if rep.Refs != 2 || rep.Packs != 3 || rep.Version != 4 {
		t.Fatalf("report %+v", rep)
	}
}

// A pack row whose files are gone from the bucket fails the check.
func TestIntegrityCatchesAMissingPack(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	file := e.rowPacks(t, wr.repo)[0]
	if err := e.objs.Delete(context.Background(), PackKey(wr.repo, file, ".pack")); err != nil {
		t.Fatal(err)
	}
	_, err := CheckIntegrity(context.Background(), e.refs, e.objs, wr.repo, t.TempDir())
	if !errors.Is(err, ErrIntegrity) {
		t.Fatalf("missing pack: %v", err)
	}
}

// A ref row pointing at an object no pack holds fails the check, by name.
func TestIntegrityCatchesARefToNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	var b [20]byte
	rand.Read(b[:])
	ghost := hex.EncodeToString(b[:])
	wr.do(func(w *Write) {
		if _, err := e.refs.Commit(context.Background(), refstore.CommitRequest{Lease: w.Lease(),
			Updates: []refstore.Update{{Name: "refs/heads/ghost", New: ghost}}}); err != nil {
			t.Fatal(err)
		}
	})
	_, err := CheckIntegrity(context.Background(), e.refs, e.objs, wr.repo, t.TempDir())
	if !errors.Is(err, ErrIntegrity) || !strings.Contains(err.Error(), "refs/heads/ghost") {
		t.Fatalf("ref to nothing: %v", err)
	}
}

// An object a ref reaches but no pack holds (a pack that left out a tree)
// fails the connectivity walk.
func TestIntegrityCatchesAMissingReachableObject(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	src := filepath.Join(t.TempDir(), "src.git")
	plain(t, "", "", "init", "--quiet", "--bare", src)
	c := commitIn(t, src, "", map[string]string{"a": "1"}, "one")
	// A pack holding the commit alone.
	tmp := t.TempDir()
	sum := plain(t, src, c+"\n", "pack-objects", "-q", filepath.Join(tmp, "pack"))
	file := NewPackFile(sum)
	ctx := context.Background()
	for _, ext := range []string{".pack", ".idx"} {
		if _, err := putFile(ctx, e.objs, PackKey(wr.repo, file, ext), filepath.Join(tmp, "pack-"+sum+ext)); err != nil {
			t.Fatal(err)
		}
	}
	wr.do(func(w *Write) {
		if _, err := e.refs.Commit(ctx, refstore.CommitRequest{Lease: w.Lease(),
			Updates: []refstore.Update{{Name: "refs/heads/main", New: c}},
			Packs:   []refstore.Pack{{File: file, Bytes: 1, Objects: 1}}}); err != nil {
			t.Fatal(err)
		}
	})
	_, err := CheckIntegrity(ctx, e.refs, e.objs, wr.repo, t.TempDir())
	if !errors.Is(err, ErrIntegrity) {
		t.Fatalf("missing tree: %v", err)
	}
}

// Pack files with neither a pack row nor an upload record fail nothing,
// and the check reports them; recorded uploads and pack rows are not
// counted.
func TestIntegrityReportsUnrecordedFiles(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wr := e.writer(t)
	wr.set("refs/heads/main")
	orphanWrite(t, e, wr.repo) // recorded
	stranger := NewPackFile(sha(5))
	putBytes(t, e, PackKey(wr.repo, stranger, ".pack"), "x")
	putBytes(t, e, PackKey(wr.repo, stranger, ".idx"), "x")
	rep := e.wantIntact(t, wr.repo)
	if len(rep.Unrecorded) != 2 {
		t.Fatalf("unrecorded %v, want the stranger's two files", rep.Unrecorded)
	}
	var fails failures
	if got := e.checker(t, &fails, wr.repo).CheckAll(context.Background()); got.Unrecorded != 2 || len(got.Failed) != 0 {
		t.Fatalf("full pass %+v", got)
	}
}
