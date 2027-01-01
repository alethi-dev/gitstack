package policyscript

import (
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

// compileCheck is an Evaluator's compile of a script: nil err when it
// compiled. The program itself lives in the child process.
type compileCheck struct {
	err  error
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
	for _, p := range r.res.Pending {
		n += 16 + len(p)
	}
	return n + requirementsSize(r.res.Requirements)
}

// requirementsSize is what rs holds in memory, nested requirements
// counted: a string header and its bytes for each word.
func requirementsSize(rs []Requirement) int {
	n := 0
	for _, q := range rs {
		n += 160 + len(q.Kind) + len(q.Reason) + len(q.Name) + len(q.Message) + len(q.Path) + len(q.Detail) +
			len(q.Builder) + len(q.Per) + len(q.OnFail)
		for _, l := range q.Labels {
			n += 16 + len(l)
		}
		for _, g := range q.By {
			n += 64 + len(g.Builtin) + len(g.Name)
			for _, h := range g.Handles {
				n += 16 + len(h)
			}
		}
		n += requirementsSize(q.Children)
	}
	return n
}

var (
	programs = newMemo(programMemoMax, programMemoMaxBytes, func(c compiled) int { return c.size })
	results  = newMemo(resultMemoMax, resultMemoMaxBytes, ran.size)
	checked  = newMemo(programMemoMax, programMemoMaxBytes, func(c compileCheck) int { return c.size })
)

// ClearMemos forgets every compile and result. The server calls it when a
// repo's history was rewritten, since a result can quote a removed file.
func ClearMemos() {
	programs.clear()
	results.clear()
	checked.clear()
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

// pushKey is resultKey for push(p)'s input, in its own domain so a push
// never finds a review's result.
func pushKey(srcKey [32]byte, in PushInput) (key [32]byte, ok bool) {
	h := sha256.New()
	h.Write(srcKey[:])
	h.Write([]byte("push\x00"))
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

func (m *memo[V]) clear() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.m, m.bytes = map[[32]byte]V{}, 0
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
	// One entry may take a sixteenth of the memo at most: one result must
	// not empty the memo of everyone else's.
	if n > m.maxBytes/16 {
		return
	}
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
