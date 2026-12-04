package activity

import (
	"bufio"
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// BenchmarkCommitIndexWholeHistory is an import's first index: a whole
// walk of a 100,000-commit default branch by 20 authors over five years,
// one of them a user. heap-growth-MB is the Go heap's peak during the
// runs over what it held before them, sampled.
func BenchmarkCommitIndexWholeHistory(b *testing.B) {
	const n = 100_000
	ctx := context.Background()
	sqlDB := dbtest.Open(b)
	r := New(sqlDB, sqlDB)
	if _, err := sqlDB.Exec(`INSERT INTO users (ulid, handle, email, time_zone) VALUES ('A', 'alice', 'alice@example.com', 'America/New_York')`); err != nil {
		b.Fatal(err)
	}
	root := b.TempDir()
	bare := repotest.Path(root, "acme", "widgets")
	if out, err := exec.Command("git", "init", "--quiet", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		b.Fatalf("git init: %v\n%s", err, out)
	}
	writeHistory(b, bare, n)
	storeOnCore(b, bare)
	side := local.New(root)
	ix := NewCommitIndex(r, side, side)
	target := CommitTarget{Repo: commitRepo, Branch: "main"}

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	var peak atomic.Uint64
	stop := make(chan struct{})
	go func() {
		var ms runtime.MemStats
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
			runtime.ReadMemStats(&ms)
			if ms.HeapInuse > peak.Load() {
				peak.Store(ms.HeapInuse)
			}
		}
	}()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		res, err := ix.Index(ctx, target, true)
		if err != nil {
			b.Fatal(err)
		}
		if res.Commits != n || res.Matched != n/20 {
			b.Fatalf("result %+v, want %d commits, %d matched", res, n, n/20)
		}
	}
	b.StopTimer()
	close(stop)
	b.ReportMetric(float64(peak.Load()-min(peak.Load(), before.HeapInuse))/(1<<20), "heap-growth-MB")
}

// writeHistory writes n linear commits onto main with git fast-import:
// one every 25 minutes from 2021-10-01, every 20th by alice.
func writeHistory(tb testing.TB, bare string, n int) {
	tb.Helper()
	cmd := exec.Command("git", "--git-dir", bare, "fast-import", "--quiet")
	in, err := cmd.StdinPipe()
	if err != nil {
		tb.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		tb.Fatal(err)
	}
	w := bufio.NewWriter(in)
	base := time.Date(2021, 10, 1, 0, 0, 0, 0, time.UTC).Unix()
	for i := range n {
		email := fmt.Sprintf("dev%d@example.com", i%20)
		if i%20 == 0 {
			email = "alice@example.com"
		}
		at := base + int64(i)*1500
		data := fmt.Sprintf("%d\n", i)
		fmt.Fprintf(w, "commit refs/heads/main\nmark :%d\nauthor A <%s> %d +0000\ncommitter A <%s> %d +0000\ndata 2\nc\n", i+1, email, at, email, at)
		if i > 0 {
			fmt.Fprintf(w, "from :%d\n", i)
		}
		fmt.Fprintf(w, "M 644 inline f\ndata %d\n%s\n", len(data), data)
	}
	if err := w.Flush(); err != nil {
		tb.Fatal(err)
	}
	in.Close()
	if err := cmd.Wait(); err != nil {
		tb.Fatalf("fast-import: %v", err)
	}
}
