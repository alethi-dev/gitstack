package codesearch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func readAll(t *testing.T, e *Engine, gitDir string, entries []Entry) []blob {
	t.Helper()
	out := make([]blob, len(entries))
	err := e.readBlobs(context.Background(), gitDir, entries, func(i int, b blob) error {
		out[i] = b
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReadBlobs(t *testing.T) {
	var files []testFile
	for i := range 150 { // more than two batches
		files = append(files, testFile{path: fmt.Sprintf("f%03d.txt", i), body: fmt.Sprintf("file %d\n", i)})
	}
	files = append(files, testFile{path: "bin.dat", body: "abc\x00def"}, testFile{path: "empty", body: ""})
	gitDir, sha := newTestRepo(t, files...)
	rec := &argvRecorder{}
	e := New(Options{Command: rec.command})
	defer e.Close()
	l, err := e.Listing(context.Background(), gitDir, sha)
	if err != nil {
		t.Fatal(err)
	}
	got := readAll(t, e, gitDir, l.Entries)
	for i, ent := range l.Entries {
		switch ent.Path {
		case "bin.dat":
			if !got[i].binary || got[i].data != nil {
				t.Errorf("bin.dat = %+v; want binary", got[i])
			}
		case "empty":
			if got[i].binary || len(got[i].data) != 0 {
				t.Errorf("empty = %+v", got[i])
			}
		default:
			var n int
			fmt.Sscanf(ent.Path, "f%03d.txt", &n)
			if want := fmt.Sprintf("file %d\n", n); string(got[i].data) != want {
				t.Errorf("%s = %q; want %q", ent.Path, got[i].data, want)
			}
		}
	}
	// Warm: served from the cache with no new process.
	before := len(rec.snapshot())
	readAll(t, e, gitDir, l.Entries)
	if after := len(rec.snapshot()); after != before {
		t.Errorf("warm read ran %d git commands", after-before)
	}
	// One ls-tree and one cat-file process for the whole walk.
	if n := len(rec.snapshot()); n != 2 {
		t.Errorf("git calls = %d; want 2", n)
	}
	assertOnlySafeArgv(t, rec, gitDir)
}

func TestReadBlobs_StopEarly(t *testing.T) {
	var files []testFile
	for i := range 200 {
		files = append(files, testFile{path: fmt.Sprintf("f%03d", i), body: fmt.Sprint(i)})
	}
	gitDir, sha := newTestRepo(t, files...)
	e := New(Options{})
	defer e.Close()
	l, _ := e.Listing(context.Background(), gitDir, sha)
	errStop := errors.New("stop")
	seen := 0
	err := e.readBlobs(context.Background(), gitDir, l.Entries, func(i int, b blob) error {
		seen++
		if i == 3 {
			return errStop
		}
		return nil
	})
	if !errors.Is(err, errStop) || seen != 4 {
		t.Fatalf("err = %v, seen = %d", err, seen)
	}
	// The process was drained to the batch boundary and is reusable.
	if live, idle := e.procs.stats(); live != 1 || idle != 1 {
		t.Fatalf("procs live=%d idle=%d; want 1/1", live, idle)
	}
	got := readAll(t, e, gitDir, l.Entries)
	if string(got[199].data) != "199" {
		t.Fatalf("after reuse: %q", got[199].data)
	}
}

// The blob cache is keyed by repo: content read for one repo is never
// served to another, even for the same object id.
func TestReadBlobs_CacheIsPerRepo(t *testing.T) {
	private, psha := newTestRepo(t, testFile{path: "secret.txt", body: "hunter2"})
	public, _ := newTestRepo(t, testFile{path: "readme.txt", body: "hi"})
	e := New(Options{})
	defer e.Close()
	pl, _ := e.Listing(context.Background(), private, psha)
	if got := readAll(t, e, private, pl.Entries); string(got[0].data) != "hunter2" {
		t.Fatalf("private read = %q", got[0].data)
	}
	// Ask the public repo for the private blob id: its cache has no
	// entry, and its object store has no such blob.
	got := readAll(t, e, public, pl.Entries)
	if got[0].data != nil {
		t.Fatalf("public repo served private content %q", got[0].data)
	}
}

func TestReadBlobs_CancelKillsProcess(t *testing.T) {
	gitDir, sha := newTestRepo(t, testFile{path: "a", body: "a"})
	e := New(Options{})
	defer e.Close()
	l, _ := e.Listing(context.Background(), gitDir, sha)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.readBlobs(ctx, gitDir, l.Entries, func(int, blob) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if live, _ := e.procs.stats(); live != 0 {
		t.Fatalf("live = %d after a canceled read", live)
	}
}

func TestProcPool_Caps(t *testing.T) {
	a, _ := newTestRepo(t, testFile{path: "a", body: "a"})
	b, _ := newTestRepo(t, testFile{path: "b", body: "b"})
	e := New(Options{ProcsPerRepo: 1, MaxProcs: 1, ProcIdleTimeout: time.Hour})
	defer e.Close()
	ctx := context.Background()
	pa, err := e.procs.acquire(ctx, e, a)
	if err != nil {
		t.Fatal(err)
	}
	// Per-repo cap: a second process for a waits.
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := e.procs.acquire(short, e, a); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second acquire for a: %v", err)
	}
	// Global cap: b waits while a's process is busy ...
	short2, cancel2 := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel2()
	if _, err := e.procs.acquire(short2, e, b); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("acquire for b under the global cap: %v", err)
	}
	// ... and takes its slot once it is idle.
	e.procs.release(pa, true)
	pb, err := e.procs.acquire(ctx, e, b)
	if err != nil {
		t.Fatal(err)
	}
	if live, idle := e.procs.stats(); live != 1 || idle != 0 {
		t.Fatalf("live=%d idle=%d", live, idle)
	}
	e.procs.release(pb, false)
	if live, _ := e.procs.stats(); live != 0 {
		t.Fatalf("unhealthy release left live=%d", live)
	}
}

func TestProcPool_IdleReap(t *testing.T) {
	gitDir, _ := newTestRepo(t, testFile{path: "a", body: "a"})
	e := New(Options{ProcIdleTimeout: 20 * time.Millisecond})
	p, err := e.procs.acquire(context.Background(), e, gitDir)
	if err != nil {
		t.Fatal(err)
	}
	e.procs.release(p, true)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if live, _ := e.procs.stats(); live == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("idle process was not reaped")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A process that died between requests fails its next request, is
// discarded, and the next read starts a fresh one.
func TestReadBlobs_RestartsDeadProcess(t *testing.T) {
	gitDir, sha := newTestRepo(t, testFile{path: "a", body: "alpha"}, testFile{path: "b", body: "beta"})
	e := New(Options{})
	defer e.Close()
	l, _ := e.Listing(context.Background(), gitDir, sha)
	p, err := e.procs.acquire(context.Background(), e, gitDir)
	if err != nil {
		t.Fatal(err)
	}
	p.kill()
	e.procs.release(p, true) // looks healthy, but is dead
	err = e.readBlobs(context.Background(), gitDir, l.Entries[:1], func(int, blob) error { return nil })
	if err == nil {
		t.Fatal("read through a dead process succeeded")
	}
	got := readAll(t, e, gitDir, l.Entries)
	if string(got[0].data) != "alpha" || string(got[1].data) != "beta" {
		t.Fatalf("after restart: %q %q", got[0].data, got[1].data)
	}
}

func TestCatFile_RefusesNonHexIDs(t *testing.T) {
	gitDir, _ := newTestRepo(t, testFile{path: "a", body: "a"})
	e := New(Options{})
	defer e.Close()
	p, err := e.procs.acquire(context.Background(), e, gitDir)
	if err != nil {
		t.Fatal(err)
	}
	defer e.procs.release(p, false)
	for _, bad := range []string{"HEAD", "main:secret.txt", strings.Repeat("a", 40) + "\nHEAD", "--batch-all-objects"} {
		if err := p.request([]string{bad}); err == nil {
			t.Errorf("request(%q) accepted", bad)
		}
	}
}
