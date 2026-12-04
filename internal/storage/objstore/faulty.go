package objstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// ErrInjected is the error a Faulty store fails with.
var ErrInjected = errors.New("objstore: injected fault")

// Faulty wraps a Store and injects faults on demand, for the storage
// core's fault-injection tests: latency on every call, uploads that fail
// before storing anything, hooks before an upload stores its file and
// after, downloads whose bytes arrive damaged, and a hook that holds a
// download at a chosen moment. With nothing set it
// passes every call through.
type Faulty struct {
	Store

	mu          sync.Mutex
	latency     time.Duration
	failPuts    int
	failLists   int
	failGets    int
	beforePut   func(key string) error
	afterPut    func(key string) error
	corruptGets int
	beforeGet   func(key string)
	afterList   func(prefix string)
	puts        []string
	lists       []string
	probes      []string
}

var _ Store = (*Faulty)(nil)

// NewFaulty wraps s.
func NewFaulty(s Store) *Faulty { return &Faulty{Store: s} }

// SetLatency delays every call by d.
func (f *Faulty) SetLatency(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.latency = d
}

// FailPuts makes the next n Puts fail with ErrInjected without storing.
func (f *Faulty) FailPuts(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failPuts = n
}

// BeforePut sets a hook that runs before a Put stores its file: a non-nil
// error from fn fails the Put with it, storing nothing, and a hook that
// blocks holds the Put there. nil clears it.
func (f *Faulty) BeforePut(fn func(key string) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.beforePut = fn
}

// AfterPut sets a crash point that runs after a Put has stored its file.
// A non-nil error from fn is what the caller's Put returns, as if the
// process died, or the connection dropped, after the bucket took the
// bytes. nil clears it.
func (f *Faulty) AfterPut(fn func(key string) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.afterPut = fn
}

// CorruptGets makes the next n Gets or GetRanges return their bytes with
// one bit flipped.
func (f *Faulty) CorruptGets(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.corruptGets = n
}

// BeforeGet sets a function that runs at the start of every Get and
// GetRange, before the file is opened: tests use it to hold a reader at a
// chosen moment while other work runs. nil clears it.
func (f *Faulty) BeforeGet(fn func(key string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.beforeGet = fn
}

func (f *Faulty) runBeforeGet(key string) {
	f.mu.Lock()
	fn := f.beforeGet
	f.mu.Unlock()
	if fn != nil {
		fn(key)
	}
}

// AfterList sets a function that runs after every List has returned its
// files, with the listed prefix: tests use it to act between a listing
// and what its caller reads next. nil clears it.
func (f *Faulty) AfterList(fn func(prefix string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.afterList = fn
}

// FailLists makes the next n listings fail before listing anything (and
// before they are recorded in Lists).
func (f *Faulty) FailLists(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failLists = n
}

// FailGets makes the next n Gets fail, as an unreachable bucket would.
func (f *Faulty) FailGets(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failGets = n
}

// Lists lists the prefixes listed through this wrapper, in order.
func (f *Faulty) Lists() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.lists...)
}

// Puts lists the keys stored through this wrapper, in order.
func (f *Faulty) Puts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.puts...)
}

func (f *Faulty) wait(ctx context.Context) error {
	f.mu.Lock()
	d := f.latency
	f.mu.Unlock()
	if d <= 0 {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// Put implements Store.
func (f *Faulty) Put(ctx context.Context, key string, body io.Reader, size int64, sum Sum) error {
	if err := f.wait(ctx); err != nil {
		return err
	}
	f.mu.Lock()
	fail := f.failPuts > 0
	if fail {
		f.failPuts--
	}
	before := f.beforePut
	f.mu.Unlock()
	if fail {
		return fmt.Errorf("%w: put %s", ErrInjected, key)
	}
	if before != nil {
		if err := before(key); err != nil {
			return err
		}
	}
	if err := f.Store.Put(ctx, key, body, size, sum); err != nil {
		return err
	}
	f.mu.Lock()
	f.puts = append(f.puts, key)
	after := f.afterPut
	f.mu.Unlock()
	if after != nil {
		if err := after(key); err != nil {
			return err
		}
	}
	return nil
}

// Get implements Store.
func (f *Faulty) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := f.wait(ctx); err != nil {
		return nil, err
	}
	f.mu.Lock()
	fail := f.failGets > 0
	if fail {
		f.failGets--
	}
	f.mu.Unlock()
	if fail {
		return nil, fmt.Errorf("objstore: get %s: injected failure", key)
	}
	f.runBeforeGet(key)
	rc, err := f.Store.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	return f.maybeCorrupt(rc)
}

// GetRange implements Store.
func (f *Faulty) GetRange(ctx context.Context, key string, offset, n int64) (io.ReadCloser, error) {
	if err := f.wait(ctx); err != nil {
		return nil, err
	}
	f.runBeforeGet(key)
	rc, err := f.Store.GetRange(ctx, key, offset, n)
	if err != nil {
		return nil, err
	}
	return f.maybeCorrupt(rc)
}

// List implements Store.
func (f *Faulty) List(ctx context.Context, prefix string, fn func(Object) error) error {
	if err := f.wait(ctx); err != nil {
		return err
	}
	f.mu.Lock()
	if f.failLists > 0 {
		f.failLists--
		f.mu.Unlock()
		return fmt.Errorf("%w: list %s", ErrInjected, prefix)
	}
	f.lists = append(f.lists, prefix)
	f.mu.Unlock()
	if err := f.Store.List(ctx, prefix, fn); err != nil {
		return err
	}
	f.mu.Lock()
	after := f.afterList
	f.mu.Unlock()
	if after != nil {
		after(prefix)
	}
	return nil
}

// First implements Store.
func (f *Faulty) First(ctx context.Context, prefix string) (Object, bool, error) {
	if err := f.wait(ctx); err != nil {
		return Object{}, false, err
	}
	f.mu.Lock()
	f.probes = append(f.probes, prefix)
	f.mu.Unlock()
	return f.Store.First(ctx, prefix)
}

// Probes lists the prefixes probed through this wrapper (First), in
// order.
func (f *Faulty) Probes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.probes...)
}

// Delete implements Store.
func (f *Faulty) Delete(ctx context.Context, key string) error {
	if err := f.wait(ctx); err != nil {
		return err
	}
	return f.Store.Delete(ctx, key)
}

// maybeCorrupt reads the whole body and flips a bit in its middle when a
// corrupt get is due.
func (f *Faulty) maybeCorrupt(rc io.ReadCloser) (io.ReadCloser, error) {
	f.mu.Lock()
	corrupt := f.corruptGets > 0
	if corrupt {
		f.corruptGets--
	}
	f.mu.Unlock()
	if !corrupt {
		return rc, nil
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		return nil, err
	}
	if len(b) > 0 {
		b[len(b)/2] ^= 0x01
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}
