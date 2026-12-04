package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
)

// storage bind links the store to the database with no server running.
// A database restored from a dump is a new database holding the old
// link, so the storage core refuses to start on it; the bind refuses it
// too, naming the marker's id, and adopts the store once given that id.
func TestStorageBindAdoptsAfterARestore(t *testing.T) {
	ctx := context.Background()
	url := pgtest.Fresh(t)
	refs, err := refstore.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer refs.Close()
	objs, err := objstore.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := storageBind(ctx, refs, objs, "", false, &out); err != nil || !strings.HasPrefix(out.String(), "linked ") {
		t.Fatalf("a new pair: %v\n%s", err, out.String())
	}
	id, err := refs.BindingID(ctx)
	if err != nil || id == "" {
		t.Fatalf("the binding row: %q %v", id, err)
	}
	out.Reset()
	if err := storageBind(ctx, refs, objs, "", false, &out); err != nil || out.String() != "already linked: "+id+"\n" {
		t.Fatalf("a second bind: %v\n%s", err, out.String())
	}

	restored, err := refstore.Connect(ctx, pgtest.Clone(t, url))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if _, err := repocache.CheckLink(ctx, restored, objs); err == nil {
		t.Fatal("setup: the core would start on the restored database")
	}
	out.Reset()
	err = storageBind(ctx, restored, objs, "", false, &out)
	if err == nil || !strings.Contains(err.Error(), "--adopt "+id) {
		t.Fatalf("a plain bind of the restored database: %v, want a refusal naming --adopt %s", err, id)
	}
	if err := storageBind(ctx, restored, objs, "not-the-id", false, &out); err == nil {
		t.Fatal("an adopt by the wrong id was accepted")
	}
	out.Reset()
	if err := storageBind(ctx, restored, objs, id, false, &out); err != nil || !strings.Contains(out.String(), "adopted") {
		t.Fatalf("the adopt: %v\n%s", err, out.String())
	}
	if linked, err := repocache.CheckLink(ctx, restored, objs); err != nil || !linked {
		t.Fatalf("after the adopt: linked %v, %v", linked, err)
	}
}
