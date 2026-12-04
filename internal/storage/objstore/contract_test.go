package objstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
)

// testContract runs the Store contract against fresh, empty stores from
// newStore: every backend (Dir, S3) must pass it unchanged.
func testContract(t *testing.T, newStore func(t *testing.T) Store) {
	t.Run("PutGetRoundTrip", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		put(t, s, "repos/r1/packs/a.pack", "hello pack")
		if got := get(t, s, "repos/r1/packs/a.pack"); got != "hello pack" {
			t.Fatalf("get = %q", got)
		}
		_, err := s.Get(context.Background(), "repos/r1/packs/missing.pack")
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("get missing: %v, want ErrNotFound", err)
		}
		if _, err := s.GetRange(context.Background(), "repos/r1/packs/missing.pack", 0, 1); !errors.Is(err, ErrNotFound) {
			t.Fatalf("range of missing: %v, want ErrNotFound", err)
		}
	})

	// Rule 8's write-once: a stored key is never replaced. Other bytes,
	// even of the same size, are ErrExists and leave the first file as it
	// was; the same bytes are success, which is what a put whose answer
	// was lost meets when it is sent again.
	t.Run("PutIsWriteOnce", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		put(t, s, "k", "first")
		for _, c := range []struct {
			body   string
			exists bool
		}{{"first", false}, {"other", true}, {"second", true}} {
			err := s.Put(context.Background(), "k", bytes.NewReader([]byte(c.body)), int64(len(c.body)), SumOf([]byte(c.body)))
			if c.exists && !errors.Is(err, ErrExists) {
				t.Fatalf("second put of %q: %v, want ErrExists", c.body, err)
			}
			if !c.exists && err != nil {
				t.Fatalf("second put of the same bytes: %v, want success", err)
			}
		}
		if got := get(t, s, "k"); got != "first" {
			t.Fatalf("after refused puts: %q", got)
		}
	})

	// Rule 9 on the way in: damaged bytes (a wrong checksum, a short or a
	// long body) are refused and nothing is stored under the key.
	t.Run("PutRefusesDamagedBytes", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		ctx := context.Background()
		body := []byte("the real bytes")
		if err := s.Put(ctx, "bad-sum", bytes.NewReader(body), int64(len(body)), SumOf([]byte("other"))); !errors.Is(err, ErrChecksum) {
			t.Fatalf("wrong sum: %v, want ErrChecksum", err)
		}
		if err := s.Put(ctx, "short", bytes.NewReader(body[:3]), int64(len(body)), SumOf(body)); !errors.Is(err, ErrChecksum) {
			t.Fatalf("short body: %v, want ErrChecksum", err)
		}
		if err := s.Put(ctx, "long", bytes.NewReader(append(body, 'x')), int64(len(body)), SumOf(body)); !errors.Is(err, ErrChecksum) {
			t.Fatalf("long body: %v, want ErrChecksum", err)
		}
		if err := s.Put(ctx, "empty", bytes.NewReader(nil), 0, SumOf(body)); !errors.Is(err, ErrChecksum) {
			t.Fatalf("empty body, wrong sum: %v, want ErrChecksum", err)
		}
		if got := keys(t, s, ""); len(got) != 0 {
			t.Fatalf("refused puts stored %v", got)
		}
		put(t, s, "empty", "") // an empty file is a file
		if got := get(t, s, "empty"); got != "" {
			t.Fatalf("empty file = %q", got)
		}
	})

	t.Run("GetRange", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		put(t, s, "f", "0123456789")
		ctx := context.Background()
		for _, tc := range []struct {
			off, n int64
			want   string
		}{{0, 3, "012"}, {4, 2, "45"}, {8, 10, "89"}, {10, 5, ""}, {3, 0, ""}} {
			rc, err := s.GetRange(ctx, "f", tc.off, tc.n)
			if err != nil {
				t.Fatalf("range %d+%d: %v", tc.off, tc.n, err)
			}
			b, _ := io.ReadAll(rc)
			rc.Close()
			if string(b) != tc.want {
				t.Fatalf("range %d+%d = %q, want %q", tc.off, tc.n, b, tc.want)
			}
		}
		if _, err := s.GetRange(ctx, "f", 11, 1); err == nil {
			t.Fatal("range past the end succeeded")
		}
	})

	t.Run("ListByPrefixInKeyOrder", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		for _, k := range []string{"repos/a/packs/2.pack", "repos/a/packs/1.idx", "repos/a-b/packs/x", "repos/ab/y", "other"} {
			put(t, s, k, k)
		}
		got := keys(t, s, "repos/a")
		want := []string{"repos/a-b/packs/x:17", "repos/a/packs/1.idx:19", "repos/a/packs/2.pack:20", "repos/ab/y:10"}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("list repos/a\n got %v\nwant %v", got, want)
		}
		if got := keys(t, s, "repos/a/"); len(got) != 2 {
			t.Fatalf("list repos/a/ = %v", got)
		}
		if got := keys(t, s, "nothing/here/"); len(got) != 0 {
			t.Fatalf("list of a missing folder = %v", got)
		}
		if got := keys(t, s, ""); len(got) != 5 {
			t.Fatalf("list of everything = %v", got)
		}
		var mod int
		s.List(context.Background(), "", func(o Object) error {
			if !o.Modified.IsZero() {
				mod++
			}
			return nil
		})
		if mod != 5 {
			t.Fatalf("%d of 5 listed files carry a modified time", mod)
		}
		stop := errors.New("stop")
		var n int
		if err := s.List(context.Background(), "", func(Object) error { n++; return stop }); !errors.Is(err, stop) || n != 1 {
			t.Fatalf("a callback error: %v after %d calls", err, n)
		}
	})

	t.Run("FirstProbesAPrefix", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		ctx := context.Background()
		for _, prefix := range []string{"", "repos/"} {
			if o, ok, err := s.First(ctx, prefix); err != nil || ok {
				t.Fatalf("probe %q of an empty store: %+v %v %v", prefix, o, ok, err)
			}
		}
		put(t, s, "gitstack-binding", "id")
		for _, k := range []string{"repos/a/packs/2.pack", "repos/a/packs/1.pack"} {
			put(t, s, k, k)
		}
		for prefix, want := range map[string]string{"": "gitstack-binding", "repos/": "repos/a/packs/1.pack", "repos/a/packs/2": "repos/a/packs/2.pack", "repos/b/": "", "nothing/": ""} {
			o, ok, err := s.First(ctx, prefix)
			if err != nil || ok != (want != "") || o.Key != want {
				t.Fatalf("probe %q: %+v %v %v, want %q", prefix, o, ok, err, want)
			}
		}
	})

	t.Run("DeleteIsIdempotent", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		put(t, s, "repos/r/packs/a", "a")
		ctx := context.Background()
		for range 2 {
			if err := s.Delete(ctx, "repos/r/packs/a"); err != nil {
				t.Fatal(err)
			}
		}
		if got := keys(t, s, ""); len(got) != 0 {
			t.Fatalf("keys after delete %v", got)
		}
		put(t, s, "repos/r/packs/a", "again") // a deleted key can be written again
		if got := get(t, s, "repos/r/packs/a"); got != "again" {
			t.Fatalf("rewritten key = %q", got)
		}
	})

	t.Run("RefusesBadKeys", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		ctx := context.Background()
		for _, k := range []string{"", "/a", "a/../b"} {
			if err := s.Put(ctx, k, bytes.NewReader(nil), 0, SumOf(nil)); err == nil {
				t.Errorf("put %q accepted", k)
			}
			if _, err := s.Get(ctx, k); err == nil || errors.Is(err, ErrNotFound) {
				t.Errorf("get %q: %v, want a bad-key error", k, err)
			}
		}
	})

	// Concurrent puts of distinct keys into one folder, with deletes
	// beside them, all land.
	t.Run("ConcurrentPutsAndDeletes", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		var wg sync.WaitGroup
		errs := make(chan error, 100)
		for i := range 50 {
			wg.Add(2)
			go func() {
				defer wg.Done()
				body := []byte(fmt.Sprint(i))
				errs <- s.Put(context.Background(), fmt.Sprintf("p/q/k%d", i), bytes.NewReader(body), int64(len(body)), SumOf(body))
			}()
			go func() {
				defer wg.Done()
				errs <- s.Delete(context.Background(), fmt.Sprintf("p/q/k%d", i+1000))
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		if got := keys(t, s, "p/"); len(got) != 50 {
			t.Fatalf("%d keys stored, want 50", len(got))
		}
	})

	t.Run("CancelledContext", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		body := []byte("x")
		if err := s.Put(ctx, "k", bytes.NewReader(body), 1, SumOf(body)); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled put: %v", err)
		}
		if got := keys(t, s, ""); len(got) != 0 {
			t.Fatalf("a cancelled put stored %v", got)
		}
	})
}
