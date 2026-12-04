package local

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// spoolIn points the spool at a folder of the test's own with free
// bytes free, and returns the folder.
func spoolIn(t *testing.T, free uint64) string {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(UsePushSpool(dir))
	prev := spoolFree
	spoolFree = func(string) (uint64, error) { return free, nil }
	t.Cleanup(func() { spoolFree = prev })
	return dir
}

func readAll(t *testing.T, r io.Reader) string {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// An upload is read into a file in the spool folder, unlinked, and handed
// back whole.
func TestSpoolPushKeepsTheUploadInTheSpool(t *testing.T) {
	dir := spoolIn(t, 1<<40)
	in := strings.NewReader("0000PACK the pack")
	got, done, err := spoolPush(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if f, ok := got.(*os.File); !ok || !strings.HasPrefix(f.Name(), dir) {
		t.Fatalf("spooled to %T %v, want a file in %s", got, got, dir)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("the spool folder holds %d files, want the upload unlinked", len(left))
	}
	if s := readAll(t, got); s != "0000PACK the pack" {
		t.Fatalf("receive-pack would read %q", s)
	}
}

// With too little room on the spool's disk the upload is not spooled: it
// streams to receive-pack as it arrives, as with SetPushSpoolMax(0).
func TestSpoolPushStreamsWhenTheDiskIsLow(t *testing.T) {
	dir := spoolIn(t, uint64(pushSpoolMax+pushSpoolMargin)-1)
	in := strings.NewReader("0000PACK the pack")
	got, done, err := spoolPush(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if got != io.Reader(in) {
		t.Fatalf("spooled to %T with the disk low, want the body itself", got)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("the spool folder holds %d files", len(left))
	}
}

// A write to the spool that fails is a server error before the lease,
// never handed to git as the client's upload; a read of the body that
// fails reaches git after the bytes that came.
func TestSpoolPushTellsAWriteFailureFromARead(t *testing.T) {
	spoolIn(t, 1<<40)
	prev := createSpool
	createSpool = func(dir, pattern string) (*os.File, error) {
		f, err := os.CreateTemp(dir, pattern)
		if err != nil {
			return nil, err
		}
		f.Close()
		return os.Open(f.Name()) // read-only: every write fails
	}
	_, _, err := spoolPush(context.Background(), strings.NewReader("0000PACK the pack"))
	createSpool = prev
	if err == nil || !strings.Contains(err.Error(), "spool the upload") {
		t.Fatalf("a failed spool write = %v, want a spool error", err)
	}

	cut := errors.New("http: request body too large")
	got, done, err := spoolPush(context.Background(), io.MultiReader(strings.NewReader("0000PACK"), errorReader{cut}))
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	b, rerr := io.ReadAll(got)
	if string(b) != "0000PACK" || !errors.Is(rerr, cut) {
		t.Fatalf("receive-pack would read %q then %v, want the bytes that came then the body's error", b, rerr)
	}
}

// dribble sends one byte, then nothing until it is closed.
type dribble struct {
	sent   bool
	closed chan struct{}
}

func (d *dribble) Read(p []byte) (int, error) {
	if !d.sent {
		d.sent = true
		p[0] = '0'
		return 1, nil
	}
	<-d.closed
	return 0, io.ErrUnexpectedEOF
}

// A client whose upload stops arriving is let go after pushSpoolTimeout
// with errSpoolTimeout, before the push asks for the lease.
func TestSpoolPushTimesOutADribblingClient(t *testing.T) {
	spoolIn(t, 1<<40)
	prev := pushSpoolTimeout
	pushSpoolTimeout = 200 * time.Millisecond
	defer func() { pushSpoolTimeout = prev }()
	d := &dribble{closed: make(chan struct{})}
	defer close(d.closed) // as the handler's return closes the body
	start := time.Now()
	_, _, err := spoolPush(context.Background(), d)
	if !errors.Is(err, errSpoolTimeout) {
		t.Fatalf("a dribbling client's spool = %v, want errSpoolTimeout", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the spool gave up after %s", took)
	}
}
