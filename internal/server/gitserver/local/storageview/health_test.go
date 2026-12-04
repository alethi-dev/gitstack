package storageview_test

import (
	"context"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/health"
)

// storageHealth is the view's server_health reading.
func (w *world) storageHealth() health.Storage {
	w.t.Helper()
	return w.sh.StorageHealth(context.Background())
}

// The server_health reading follows the storage: unlinked until the bind,
// the delete pause, and a standing check failure until a check passes.
func TestStorageHealth(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.start(w.dbURL)
	repo := w.create("site")

	h := w.storageHealth()
	if h.Down != 0 || h.PostgresDown != 0 || h.BucketDown != 0 || h.NotLinked != 1 || h.MismatchedRepos != 0 ||
		h.DeletesPaused != 0 || h.CheckOldestSeconds < 0 || h.CheckOldestSeconds > 60 || h.DownReadings != 0 {
		t.Fatalf("before the bind: %+v", h)
	}
	if got := h.Alarms(); len(got) != 1 || got[0] != health.AlarmNotLinked {
		t.Fatalf("alarms before the bind: %v", got)
	}
	w.bind()
	if h = w.storageHealth(); h.NotLinked != 0 || len(h.Alarms()) != 0 {
		t.Fatalf("after the bind: %+v %v", h, h.Alarms())
	}

	if _, err := w.sh.StoragePauseDeletes(ctx, "ops", "a look"); err != nil {
		t.Fatal(err)
	}
	if h = w.storageHealth(); h.DeletesPaused != 1 || h.DeletesPausedSeconds < 0 || h.DeletesPausedSeconds > 60 {
		t.Fatalf("paused: %+v", h)
	}
	if _, err := w.sh.StorageResumeDeletes(ctx); err != nil {
		t.Fatal(err)
	}

	if err := w.truth().RecordCheckFailure(ctx, repo.ID, "connectivity", "missing object"); err != nil {
		t.Fatal(err)
	}
	if h = w.storageHealth(); h.MismatchedRepos != 1 {
		t.Fatalf("a failed check: %+v", h)
	}
	time.Sleep(10 * time.Millisecond)
	if st, err := w.sh.StorageCheck(ctx, repo, false); err != nil || st.State != gitserver.StorageMatching {
		t.Fatalf("check: %+v %v", st, err)
	}
	if h = w.storageHealth(); h.MismatchedRepos != 0 {
		t.Fatalf("after a passing check: %+v", h)
	}
}

// A check by hand while the bucket fails its downloads is an error, not
// a mismatched repo: the mismatch alarm stays clear, and the repo checks
// as matching once the bucket is back.
func TestStorageCheckDuringABucketOutage(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.start(w.dbURL)
	repo := w.create("site")
	w.objs.FailGets(1 << 30)
	if st, err := w.sh.StorageCheck(ctx, repo, true); err == nil {
		t.Fatalf("a check with the bucket failing: %+v, want an error", st)
	}
	if h := w.storageHealth(); h.MismatchedRepos != 0 {
		t.Fatalf("after a check that could not run: %+v", h)
	}
	w.objs.FailGets(0)
	if st, err := w.sh.StorageCheck(ctx, repo, true); err != nil || st.State != gitserver.StorageMatching {
		t.Fatalf("the check once the bucket is back: %+v %v", st, err)
	}
}

// pgProxy stands between the view and Postgres, so a test can take
// Postgres away (cut) or make it hang (stall) after the view connected.
type pgProxy struct {
	t      *testing.T
	ln     net.Listener
	target string
	mode   atomic.Int32 // proxyForward, proxyCut or proxyStall

	mu    sync.Mutex
	conns []net.Conn
}

const (
	proxyForward int32 = iota
	proxyCut
	proxyStall
)

// newPGProxy proxies the Postgres of dbURL and returns the URL to reach
// it through the proxy.
func newPGProxy(t *testing.T, dbURL string) (*pgProxy, string) {
	t.Helper()
	u, err := url.Parse(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &pgProxy{t: t, ln: ln, target: u.Host}
	t.Cleanup(func() {
		ln.Close()
		p.closeAll()
	})
	go p.accept()
	u.Host = ln.Addr().String()
	return p, u.String()
}

func (p *pgProxy) accept() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		if p.mode.Load() == proxyCut {
			c.Close()
			continue
		}
		up, err := net.Dial("tcp", p.target)
		if err != nil {
			c.Close()
			continue
		}
		p.mu.Lock()
		p.conns = append(p.conns, c, up)
		p.mu.Unlock()
		go p.pipe(up, c)
		go p.pipe(c, up)
	}
}

// pipe copies src to dst, holding each chunk while the proxy stalls.
func (p *pgProxy) pipe(dst, src net.Conn) {
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		for n > 0 && p.mode.Load() == proxyStall {
			time.Sleep(10 * time.Millisecond)
		}
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			dst.Close()
			return
		}
	}
}

func (p *pgProxy) closeAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		c.Close()
	}
	p.conns = nil
}

// cut drops every connection and refuses new ones: Postgres is gone.
func (p *pgProxy) cut() {
	p.mode.Store(proxyCut)
	p.closeAll()
}

// stall holds every byte: Postgres hangs.
func (p *pgProxy) stall() { p.mode.Store(proxyStall) }

// waitReady waits until the view reads its storage.
func (w *world) waitReady() {
	w.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for w.storageHealth().PostgresDown != 0 {
		if time.Now().After(deadline) {
			w.t.Fatalf("the view does not read its storage: %+v", w.storageHealth())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Postgres lost after the view connected reads as Postgres down, with
// what needs it unknown.
func TestStorageHealthPostgresLost(t *testing.T) {
	w := newWorld(t)
	proxy, viaProxy := newPGProxy(t, w.dbURL)
	w.healthTimeout = 2 * time.Second
	w.start(viaProxy)
	w.waitReady()
	proxy.cut()
	h := w.storageHealth()
	if h.Down != 1 || h.PostgresDown != 1 || h.BucketDown != -1 || h.MismatchedRepos != -1 || h.DownReadings < 1 {
		t.Fatalf("Postgres lost: %+v", h)
	}
}

// A hung Postgres stops the reading at the health timeout, and it is
// Postgres the reading blames.
func TestStorageHealthPostgresHangs(t *testing.T) {
	w := newWorld(t)
	proxy, viaProxy := newPGProxy(t, w.dbURL)
	w.healthTimeout = 300 * time.Millisecond
	w.start(viaProxy)
	w.waitReady()
	proxy.stall()
	start := time.Now()
	h := w.storageHealth()
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("a hung Postgres held the reading for %s", took)
	}
	if h.Down != 1 || h.PostgresDown != 1 || h.BucketDown != -1 {
		t.Fatalf("Postgres hangs: %+v", h)
	}
}

// A bucket that hangs while Postgres answers is blamed on the bucket,
// within the timeout and its half again for the second look.
func TestStorageHealthBucketDown(t *testing.T) {
	w := newWorld(t)
	w.healthTimeout = 300 * time.Millisecond
	w.start(w.dbURL)
	w.create("site")
	w.objs.SetLatency(time.Hour)
	start := time.Now()
	h := w.storageHealth()
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("a hung bucket held the reading for %s", took)
	}
	if h.Down != 1 || h.PostgresDown != 0 || h.BucketDown != 1 || h.NotLinked != -1 || h.MismatchedRepos != 0 {
		t.Fatalf("bucket down: %+v", h)
	}
	w.objs.SetLatency(0)
	if h = w.storageHealth(); h.Down != 0 || h.BucketDown != 0 || h.DownReadings != 1 {
		t.Fatalf("bucket back: %+v", h)
	}
}
