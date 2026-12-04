package storagecore_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
)

// How long a push holds the repo's write lease while its client uploads
// (docs/design/2026-10-24-storage-performance.md, "The core against the
// budgets"). A push's body is read at a fixed rate, as a slow client
// sends it, and a second writer asks for the repo's lease a quarter of
// the way into the upload.

// throttledBody reads r at most rate bytes a second, closes started at
// its first read, and notes when it reached the end.
type throttledBody struct {
	r       io.Reader
	rate    int
	start   time.Time
	read    int
	started chan struct{}
	once    sync.Once

	mu    sync.Mutex
	ended time.Time
}

// endedAt is when the body was read to its end, zero before.
func (b *throttledBody) endedAt() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ended
}

func (b *throttledBody) Read(p []byte) (int, error) {
	b.once.Do(func() {
		b.start = time.Now()
		close(b.started)
	})
	if chunk := max(b.rate/50, 1); len(p) > chunk {
		p = p[:chunk]
	}
	n, err := b.r.Read(p)
	b.read += n
	if err == io.EOF {
		b.mu.Lock()
		b.ended = time.Now()
		b.mu.Unlock()
	}
	if due := b.start.Add(time.Duration(float64(b.read) / float64(b.rate) * float64(time.Second))); time.Until(due) > 0 {
		time.Sleep(time.Until(due))
	}
	return n, err
}

// serveThrottled is serve with each push's body read at rate bytes a
// second; started receives each push's body once it is being read.
func (h *harness) serveThrottled(repo gitserver.RepoID, rate int, started chan<- *throttledBody) string {
	h.t.Helper()
	inner := gitHandler(h.tr, repo, h.t.Logf)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git-receive-pack") {
			b := &throttledBody{r: r.Body, rate: rate, started: make(chan struct{})}
			go func() {
				<-b.started
				select {
				case started <- b:
				default:
				}
			}()
			r.Body = io.NopCloser(b)
		}
		inner.ServeHTTP(w, r)
	}))
	h.t.Cleanup(srv.Close)
	return srv.URL + "/repo.git"
}

// leaseHold is one measured push: its upload time at the rate, how long
// the whole push took, how long it ran after its upload had landed (it
// holds the lease that long, or a little less), and how long a second
// writer that asked a quarter of the way into the upload waited for the
// lease.
type leaseHold struct {
	upload, push, after, waited time.Duration
}

// measureLeaseHold pushes a commit of size random bytes (which do not
// compress) through a client link of rate bytes a second, and takes the
// repo's write from a second writer a quarter of the way into the
// upload.
func measureLeaseHold(t *testing.T, size, rate int) leaseHold {
	t.Helper()
	h := newHarness(t)
	repo := newRepo(fmt.Sprintf("slow-%d", size))
	h.create(repo)
	work := newClient(t)
	mustClient(t, work, "push", "--quiet", h.serve(repo), "main")
	blob := make([]byte, size)
	if _, err := rand.Read(blob); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "blob.bin"), blob, 0o644); err != nil {
		t.Fatal(err)
	}
	mustClient(t, work, "add", "blob.bin")
	mustClient(t, work, "commit", "--quiet", "-m", "a big file")

	started := make(chan *throttledBody, 1)
	url := h.serveThrottled(repo, rate, started)
	upload := time.Duration(float64(size) / float64(rate) * float64(time.Second))
	begin := time.Now()
	pushed := make(chan error, 1)
	go func() {
		out, err := client(work, "-c", "http.postBuffer=104857600", "push", "--quiet", url, "HEAD:refs/heads/big")
		if err != nil {
			err = fmt.Errorf("%w\n%s", err, out)
		}
		pushed <- err
	}()
	var body *throttledBody
	select {
	case body = <-started:
	case err := <-pushed:
		t.Fatalf("the push ended before its upload began: %v", err)
	}
	time.Sleep(upload / 4)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	asked := time.Now()
	w, err := repolock.Acquire(ctx, repolock.Repo{ID: repo.ID})
	if err != nil {
		t.Fatalf("the second writer: %v", err)
	}
	waited := time.Since(asked)
	if err := w.End(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-pushed; err != nil {
		t.Fatalf("the slow push: %v", err)
	}
	end := time.Now()
	return leaseHold{upload: upload, push: end.Sub(begin), after: end.Sub(body.endedAt()), waited: waited}
}

// A push holds the repo's lease only once its pack has landed on the
// server, so a writer that arrives while the client is still uploading
// does not wait for the upload. (Before, it waited for the rest of it.)
func TestASlowUploadDoesNotHoldTheLease(t *testing.T) {
	got := measureLeaseHold(t, 512<<10, 1<<20)
	t.Logf("a 512 KiB push at 1 MiB/s: upload %s, push %s, the second writer waited %s", got.upload, got.push, got.waited)
	if got.waited > got.upload/2 {
		t.Fatalf("a writer that arrived a quarter into a %s upload waited %s for the lease", got.upload, got.waited)
	}
}

// The table in the performance doc: GITSTACK_LEASE_HOLD_TABLE=1 runs it
// (about two minutes). Each case runs twice: with the lease taken before
// the upload (no spool, as before spoolPush) and after it.
func TestLeaseHoldTable(t *testing.T) {
	if os.Getenv("GITSTACK_LEASE_HOLD_TABLE") == "" {
		t.Skip("set GITSTACK_LEASE_HOLD_TABLE=1 to measure the lease hold table")
	}
	var b strings.Builder
	b.WriteString("| Pack | Client link | Upload | Lease taken | Push | After the upload | Second writer waited |\n|---|---|---|---|---|---|---|\n")
	for _, size := range []int{1 << 20, 4 << 20, 16 << 20} {
		for _, rate := range []int{1 << 20, 10 << 20} {
			for _, spool := range []bool{false, true} {
				var got leaseHold
				when := "before the upload"
				// A subtest each, so each harness's core is uninstalled
				// before the next one installs its own.
				t.Run(fmt.Sprintf("%dMiB-at-%dMiBps-spool-%t", size>>20, rate>>20, spool), func(t *testing.T) {
					if !spool {
						defer local.SetPushSpoolMax(0)()
					}
					got = measureLeaseHold(t, size, rate)
				})
				if spool {
					when = "after it"
				}
				fmt.Fprintf(&b, "| %d MiB | %d MiB/s | %s | %s | %s | %s | %s |\n", size>>20, rate>>20,
					got.upload.Round(time.Millisecond), when, got.push.Round(time.Millisecond), got.after.Round(time.Millisecond),
					got.waited.Round(time.Millisecond))
			}
		}
	}
	t.Logf("\n%s", b.String())
}
