package repocache

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// freshStores is a database no test has touched and an empty bucket: a
// new install.
func freshStores(t *testing.T) (*refstore.Store, objstore.Store) {
	t.Helper()
	refs, err := refstore.Open(context.Background(), pgtest.Fresh(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(refs.Close)
	dir, err := objstore.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return refs, dir
}

// A new install binds; binding again is a no-op; binds at once agree.
func TestBindAFreshPair(t *testing.T) {
	t.Parallel()
	refs, objs := freshStores(t)
	ctx := context.Background()
	if err := VerifyBinding(ctx, refs, objs); !errors.Is(err, ErrUnbound) {
		t.Fatalf("verify before binding: %v", err)
	}
	var wg sync.WaitGroup
	res := make([]BindResult, 8)
	errs := make([]error, 8)
	for i := range res {
		wg.Add(1)
		go func() { defer wg.Done(); res[i], errs[i] = Bind(ctx, refs, objs, BindOptions{}) }()
	}
	wg.Wait()
	for i := range res {
		if errs[i] != nil || res[i].ID != res[0].ID || res[0].ID == "" {
			t.Fatalf("concurrent binds: %+v %v", res, errs)
		}
	}
	if err := VerifyBinding(ctx, refs, objs); err != nil {
		t.Fatal(err)
	}
	again, err := Bind(ctx, refs, objs, BindOptions{})
	if err != nil || again.ID != res[0].ID || again.WroteMarker || again.CreatedRow {
		t.Fatalf("a second bind: %+v %v, want a no-op", again, err)
	}
}

// BindNew links only a new install: no marker, no row and nothing under
// repos/. A bound database over a folder with no marker is refused; every
// other pair is left exactly as it was, for CheckLink and the operator to
// judge: a folder holding files, a marker this database has no row for.
func TestBindNewLinksOnlyANewPair(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	body := []byte("pack")

	refs, objs := freshStores(t)
	if linked, err := BindNew(ctx, refs, objs); err != nil || !linked {
		t.Fatalf("a new pair: linked %v, %v; want linked", linked, err)
	}
	if err := VerifyBinding(ctx, refs, objs); err != nil {
		t.Fatalf("after BindNew: %v", err)
	}
	if linked, err := BindNew(ctx, refs, objs); err != nil || linked {
		t.Fatalf("a pair linked already: linked %v, %v; want a no-op", linked, err)
	}

	// Files and no marker: left unlinked.
	refs2, dir := freshStores(t)
	if err := dir.Put(ctx, "repos/X/packs/f.pack", bytes.NewReader(body), int64(len(body)), objstore.SumOf(body)); err != nil {
		t.Fatal(err)
	}
	if linked, err := BindNew(ctx, refs2, dir); err != nil || linked {
		t.Fatalf("a bucket holding files: linked %v, %v; want left alone", linked, err)
	}
	if id, _ := refs2.BindingID(ctx); id != "" {
		t.Fatalf("BindNew wrote the row %q beside a bucket holding files", id)
	}

	// A database bound to another folder, and a folder with no marker: a
	// restore whose /data was not put back, or a wrong path. Refused, and
	// no marker is written.
	_, empty := freshStores(t)
	if linked, err := BindNew(ctx, refs, empty); !errors.Is(err, ErrMarkerMissing) || linked {
		t.Fatalf("a bound database at a folder with no marker: linked %v, %v; want ErrMarkerMissing", linked, err)
	}
	if _, err := empty.Get(ctx, BindingKey); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("BindNew wrote a marker for a database bound elsewhere: %v", err)
	}

	// A marked bucket and a new database: no row is written.
	other, _ := freshStores(t)
	if linked, err := BindNew(ctx, other, objs); err != nil || linked {
		t.Fatalf("a new database at a marked bucket: linked %v, %v; want left alone", linked, err)
	}
	if id, _ := other.BindingID(ctx); id != "" {
		t.Fatalf("BindNew wrote the row %q for a bucket another database marked", id)
	}
}

// Bind makes whichever half is missing and never lists the bucket: a
// bucket whose repos/ already holds files needs --force (one probe, not a
// listing); a database with a row and a new bucket writes the marker; a
// fresh database at a marked bucket adopts its id only when the operator
// names it. Both halves present and different refuse.
func TestBindMakesTheMissingHalf(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	body := []byte("pack")

	// Files and no marker: refused without --force, after one probe.
	refs, dir := freshStores(t)
	objs := objstore.NewFaulty(dir)
	if err := objs.Put(ctx, "repos/X/packs/f.pack", bytes.NewReader(body), int64(len(body)), objstore.SumOf(body)); err != nil {
		t.Fatal(err)
	}
	if _, err := Bind(ctx, refs, objs, BindOptions{}); !errors.Is(err, ErrBucketNotEmpty) {
		t.Fatalf("bind of a bucket holding files: %v, want ErrBucketNotEmpty", err)
	}
	if id, _ := refs.BindingID(ctx); id != "" {
		t.Fatalf("the refused bind wrote the row %q", id)
	}
	res, err := Bind(ctx, refs, objs, BindOptions{Force: true})
	if err != nil || !res.WroteMarker || !res.CreatedRow {
		t.Fatalf("forced bind of a bucket holding files: %+v %v", res, err)
	}
	if lists := objs.Lists(); len(lists) != 0 {
		t.Fatalf("bind listed the bucket: %q", lists)
	}
	if probes := objs.Probes(); !slices.Equal(probes, []string{"repos/"}) {
		t.Fatalf("bind probed %q, want repos/ once", probes)
	}
	live, err := refs.LiveIdentity(ctx)
	if err != nil || live.SystemID == "" || live.Database == "" || res.Identity != live {
		t.Fatalf("identity %+v, live %+v %v", res.Identity, live, err)
	}

	// A row and a new, empty bucket: the marker gets the row's id.
	_, fresh := freshStores(t)
	moved, err := Bind(ctx, refs, fresh, BindOptions{})
	if err != nil || moved.ID != res.ID || !moved.WroteMarker || moved.CreatedRow {
		t.Fatalf("bind of a new bucket: %+v %v", moved, err)
	}

	// A fresh database at a marked bucket: the wrong-database case. Bind
	// refuses unless the operator names the marker's id, and a wrong id
	// is refused too; nothing is written until it matches.
	adopter, _ := freshStores(t)
	for _, adopt := range []string{"", "not-the-marker"} {
		if _, err := Bind(ctx, adopter, objs, BindOptions{Adopt: adopt}); !errors.Is(err, ErrMarkerExists) {
			t.Fatalf("bind of a fresh database at a marked bucket, adopt %q: %v, want ErrMarkerExists", adopt, err)
		}
		if id, _ := adopter.BindingID(ctx); id != "" {
			t.Fatalf("a refused bind wrote the row %q", id)
		}
	}
	adopted, err := Bind(ctx, adopter, objs, BindOptions{Adopt: res.ID})
	if err != nil || adopted.ID != res.ID || !adopted.WroteMarker || !adopted.CreatedRow || !adopted.Adopted {
		t.Fatalf("adopting bind: %+v %v", adopted, err)
	}
	if err := VerifyBinding(ctx, adopter, objs); err != nil {
		t.Fatalf("the adopter after its adopt: %v", err)
	}
	if err := VerifyBinding(ctx, refs, objs); !errors.Is(err, ErrBindingMismatch) {
		t.Fatalf("the first database after another adopted its bucket: %v, want ErrBindingMismatch", err)
	}

	// Both present and different: refused, nothing written.
	otherRefs, other := freshStores(t)
	if _, err := Bind(ctx, otherRefs, other, BindOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Bind(ctx, refs, other, BindOptions{}); !errors.Is(err, ErrBindingMismatch) {
		t.Fatalf("bound database at another bound bucket: %v", err)
	}
	if err := VerifyBinding(ctx, refs, other); !errors.Is(err, ErrBindingMismatch) {
		t.Fatalf("verify across setups: %v", err)
	}
	if id, _ := refs.BindingID(ctx); id != res.ID {
		t.Fatalf("the refused bind changed the row to %q", id)
	}
}

// A copy of a linked database carries its binding row, and is still not
// the linked database: its name (or cluster) differs from the identity
// the marker and the row hold. Every delete and the storage core's start
// refuse it, a plain bind refuses it, and only an adopt by the marker's
// id makes it the owner.
func TestACopyOfTheDatabaseIsNotLinked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := pgtest.Fresh(t)
	refs, err := refstore.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := objstore.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	res, err := Bind(ctx, refs, dir, BindOptions{})
	if err != nil {
		t.Fatal(err)
	}
	refs.Close()
	copyRefs, err := refstore.Open(ctx, pgtest.Clone(t, url))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(copyRefs.Close)
	if id, _ := copyRefs.BindingID(ctx); id != res.ID {
		t.Fatalf("setup: the copy's binding row %q, want %q", id, res.ID)
	}
	if err := VerifyBinding(ctx, copyRefs, dir); !errors.Is(err, ErrBindingMismatch) {
		t.Fatalf("verify on a copy: %v, want ErrBindingMismatch", err)
	}
	if _, err := New(ctx, Options{Root: t.TempDir(), Refs: copyRefs, Objects: dir, Holder: "c"}); !errors.Is(err, ErrBindingMismatch) {
		t.Fatalf("a storage core on a copy: %v, want ErrBindingMismatch", err)
	}
	if _, err := SweepOrphans(ctx, copyRefs, dir, SweepOptions{}); !errors.Is(err, ErrBindingMismatch) {
		t.Fatalf("a sweep on a copy: %v, want ErrBindingMismatch", err)
	}
	if _, err := Bind(ctx, copyRefs, dir, BindOptions{}); !errors.Is(err, ErrMarkerExists) {
		t.Fatalf("a plain bind of a copy: %v, want ErrMarkerExists", err)
	}
	if b, err := Bind(ctx, copyRefs, dir, BindOptions{Adopt: res.ID}); err != nil || !b.Adopted || b.CreatedRow {
		t.Fatalf("adopting from the copy: %+v %v", b, err)
	}
	if err := VerifyBinding(ctx, copyRefs, dir); err != nil {
		t.Fatalf("the copy after its adopt: %v", err)
	}
}

// A marker and a row from before identities were recorded start the core
// unlinked, with deletes refused, until a one-time adopt by the id
// records this database's identity in both.
func TestALinkFromBeforeIdentitiesIsUpgradedByAdopt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	refs, dir := freshStores(t)
	if _, err := refs.CreateBinding(ctx, refstore.Binding{ID: "old-id"}); err != nil {
		t.Fatal(err)
	}
	body := []byte("old-id\n")
	if err := dir.Put(ctx, BindingKey, bytes.NewReader(body), int64(len(body)), objstore.SumOf(body)); err != nil {
		t.Fatal(err)
	}
	if err := VerifyBinding(ctx, refs, dir); !errors.Is(err, ErrUnbound) {
		t.Fatalf("verify an old link: %v, want ErrUnbound", err)
	}
	if linked, err := CheckLink(ctx, refs, dir); err != nil || linked {
		t.Fatalf("an old link at start: linked %v, %v; want unlinked", linked, err)
	}
	if _, err := Bind(ctx, refs, dir, BindOptions{}); !errors.Is(err, ErrMarkerExists) {
		t.Fatalf("a plain bind of an old link: %v, want ErrMarkerExists", err)
	}
	b, err := Bind(ctx, refs, dir, BindOptions{Adopt: "old-id"})
	if err != nil || !b.Adopted || !b.WroteMarker || b.ID != "old-id" {
		t.Fatalf("upgrading an old link: %+v %v", b, err)
	}
	if linked, err := CheckLink(ctx, refs, dir); err != nil || !linked {
		t.Fatalf("after the upgrade: linked %v, %v", linked, err)
	}
}

// The server never binds. At start it reads the marker by name: no
// marker starts the core unlinked, with every delete refused; a marker
// naming another database, or one this database has no record of,
// stops it.
func TestNewChecksTheLink(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	refs, dir := freshStores(t)
	objs := objstore.NewFaulty(dir)
	opts := Options{Root: t.TempDir(), Refs: refs, Objects: objs, Holder: "s", HooksDir: t.TempDir()}
	m, err := New(ctx, opts)
	if err != nil || m == nil {
		t.Fatalf("a storage core over an unlinked bucket: %v", err)
	}
	if _, err := objs.Get(ctx, BindingKey); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("New wrote the marker: %v", err)
	}
	if id, _ := refs.BindingID(ctx); id != "" {
		t.Fatalf("New wrote a binding row %q", id)
	}
	if _, err := SweepOrphans(ctx, refs, objs, SweepOptions{}); !errors.Is(err, ErrUnbound) {
		t.Fatalf("a sweep before the bind: %v, want ErrUnbound", err)
	}
	if lists := objs.Lists(); len(lists) != 0 {
		t.Fatalf("New or the refused sweep listed the bucket: %q", lists)
	}

	if _, err := Bind(ctx, refs, objs, BindOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := New(ctx, opts); err != nil {
		t.Fatalf("a storage core over its own bucket: %v", err)
	}
	strangerRefs, _ := freshStores(t)
	stranger := opts
	stranger.Refs = strangerRefs
	if _, err := New(ctx, stranger); !errors.Is(err, ErrBucketInUse) {
		t.Fatalf("a storage core with no binding over a linked bucket: %v, want ErrBucketInUse", err)
	}
	otherRefs, other := freshStores(t)
	if _, err := Bind(ctx, otherRefs, other, BindOptions{}); err != nil {
		t.Fatal(err)
	}
	foreign := opts
	foreign.Objects = other
	if _, err := New(ctx, foreign); !errors.Is(err, ErrBindingMismatch) {
		t.Fatalf("a storage core over another database's bucket: %v, want ErrBindingMismatch", err)
	}
}
