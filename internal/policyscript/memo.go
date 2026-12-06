package policyscript

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"sync"
)

// Memo bounds. Each memo is cleared wholesale when full, which only costs
// a compile or a run on the next call.
const (
	programMemoMax = 1024
	resultMemoMax  = 8192
)

type compiled struct {
	p   *Program
	err error
}

type ran struct {
	res Result
	err error
}

var (
	programs = newMemo[compiled](programMemoMax)
	results  = newMemo[ran](resultMemoMax)
)

// Run compiles src and runs it on in, memoized: compiled programs by the
// hash of src, results by the hash of src and in. A script's result
// depends only on those two, so a page view or a new LGTM re-judges
// without running Starlark. Errors are memoized too, except a canceled
// run's.
func Run(ctx context.Context, src []byte, in Input) (Result, error) {
	srcKey := sha256.Sum256(src)
	key, keyed := resultKey(srcKey, in)
	if keyed {
		if r, ok := results.get(key); ok {
			return r.res.clone(), copyErr(r.err)
		}
	}
	p, err := program(src, srcKey)
	var res Result
	if err == nil {
		res, err = p.Run(ctx, in)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return res, err
	}
	if keyed {
		results.put(key, ran{res: res.clone(), err: err})
	}
	return res, err
}

// copyErr copies a memoized *Error, so a caller can't change the memo's.
func copyErr(err error) error {
	var e *Error
	if errors.As(err, &e) {
		c := *e
		return &c
	}
	return err
}

// program compiles src, or returns its memoized compile.
func program(src []byte, key [32]byte) (*Program, error) {
	if c, ok := programs.get(key); ok {
		return c.p, copyErr(c.err)
	}
	p, err := Compile(src)
	programs.put(key, compiled{p: p, err: err})
	return p, err
}

// resultKey hashes the script's hash and in's JSON, which encoding/json
// writes canonically (struct fields in order, map keys sorted). ok is
// false if in can't be encoded, and the result is then not memoized.
func resultKey(srcKey [32]byte, in Input) (key [32]byte, ok bool) {
	b, err := json.Marshal(in)
	if err != nil {
		return key, false
	}
	h := sha256.New()
	h.Write(srcKey[:])
	h.Write(b)
	copy(key[:], h.Sum(nil))
	return key, true
}

// memo is a bounded, concurrency-safe map cleared wholesale when full.
type memo[V any] struct {
	mu  sync.Mutex
	m   map[[32]byte]V
	max int
}

func newMemo[V any](max int) *memo[V] {
	return &memo[V]{m: map[[32]byte]V{}, max: max}
}

func (m *memo[V]) get(k [32]byte) (V, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.m[k]
	return v, ok
}

func (m *memo[V]) put(k [32]byte, v V) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.m[k]; !ok && len(m.m) >= m.max {
		m.m = map[[32]byte]V{}
	}
	m.m[k] = v
}
