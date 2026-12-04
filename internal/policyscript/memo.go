package policyscript

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"sync"
)

// Memo bounds, by entries and by the bytes they hold (estimated). Each
// memo is cleared wholesale when full, which only costs a compile or a
// run on the next call.
const (
	programMemoMax      = 1024
	programMemoMaxBytes = 64 << 20
	resultMemoMax       = 8192
	resultMemoMaxBytes  = 64 << 20
)

type compiled struct {
	p   *Program
	err error
	// size estimates the compiled program's bytes from its source's.
	size int
}

type ran struct {
	res Result
	err error
}

// size estimates the bytes r holds.
func (r ran) size() int {
	n := 256
	if r.err != nil {
		n += len(r.err.Error())
	}
	for _, p := range r.res.Prints {
		n += 16 + len(p)
	}
	for _, q := range r.res.Requirements {
		n += 128 + len(q.Reason) + len(q.Name) + len(q.Message)
		for _, g := range q.By {
			n += 32 + len(g.Builtin) + len(g.Name)
			for _, h := range g.Handles {
				n += 16 + len(h)
			}
		}
	}
	return n
}

var (
	programs = newMemo(programMemoMax, programMemoMaxBytes, func(c compiled) int { return c.size })
	results  = newMemo(resultMemoMax, resultMemoMaxBytes, ran.size)
)

// Run compiles src and runs it on in, memoized: compiled programs by the
// hash of src, results by the hash of src and in (in.Key standing for its
// Change when set). A script's result depends only on those two, so a
// page view or a new LGTM re-judges without running Starlark. Errors are
// memoized too, except a canceled run's.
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

// Cached is Run's memoized result for src on in, ok false when there is
// none. It needs in.Key: the change's content (its Diffs above all) may
// be left out of in, so a caller holding a change without its diffs can
// ask before reading them.
func Cached(src []byte, in Input) (res Result, err error, ok bool) {
	if in.Key == "" {
		return Result{}, nil, false
	}
	key, keyed := resultKey(sha256.Sum256(src), in)
	if !keyed {
		return Result{}, nil, false
	}
	r, ok := results.get(key)
	if !ok {
		return Result{}, nil, false
	}
	return r.res.clone(), copyErr(r.err), true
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
	programs.put(key, compiled{p: p, err: err, size: 4096 + 8*len(src)})
	return p, err
}

// resultKey hashes the script's hash and in's JSON, which encoding/json
// writes canonically (struct fields in order, map keys sorted). With
// in.Key set the change's identity is hashed in place of its content,
// which the Key fixes, so a key never costs a pass over the diffs. ok is
// false if in can't be encoded, and the result is then not memoized.
func resultKey(srcKey [32]byte, in Input) (key [32]byte, ok bool) {
	h := sha256.New()
	h.Write(srcKey[:])
	if k := in.Key; k != "" {
		in.Change = Change{}
		h.Write([]byte("change:"))
		h.Write([]byte(k))
		h.Write([]byte{0})
	}
	b, err := json.Marshal(in)
	if err != nil {
		return key, false
	}
	h.Write(b)
	copy(key[:], h.Sum(nil))
	return key, true
}

// memo is a concurrency-safe map bounded by entries (max) and by the
// bytes its values hold (maxBytes, as size counts them), cleared
// wholesale when either is full.
type memo[V any] struct {
	mu       sync.Mutex
	m        map[[32]byte]V
	max      int
	maxBytes int
	size     func(V) int
	bytes    int
}

func newMemo[V any](max, maxBytes int, size func(V) int) *memo[V] {
	return &memo[V]{m: map[[32]byte]V{}, max: max, maxBytes: maxBytes, size: size}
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
	n := m.size(v)
	if old, ok := m.m[k]; ok {
		m.bytes -= m.size(old)
	} else if len(m.m) >= m.max {
		m.m, m.bytes = map[[32]byte]V{}, 0
	}
	if m.bytes+n > m.maxBytes {
		m.m, m.bytes = map[[32]byte]V{}, 0
	}
	m.m[k] = v
	m.bytes += n
}
