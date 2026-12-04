package tally

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"runtime"
	"strings"
	"time"
)

// A repeat is the same query with the same arguments run twice in one
// request, with no write of that store between: a read some layer already
// made, or a loop that reads one row at a time. The database tracers
// count each read through Query with a key that hashes its statement and
// arguments (KeyOf), and each write through Write, which forgets the reads
// seen so far, since reading again after a write is not waste. Totals
// counts the keys it has seen before. The request span carries the
// counts (gs.pg.repeats); nothing is logged per query, and
// the arguments, which can hold tokens and emails, are never kept, only
// their hash.
//
// A test can make any repeat a failure (tallytest.NoRepeats): Strict
// makes the Totals keep a short caller stack for each query, so the
// failure names both call sites. Production never turns it on: it takes
// a stack per query.

// KeyHash builds a query's key: an FNV-1a hash of its statement and its
// arguments, each with a tag for its type, so "1" and 1 differ.
type KeyHash struct{ h uint64 }

const (
	fnvOffset = 14695981039346656037
	fnvPrime  = 1099511628211
)

// KeyOf starts the key of statement; add its arguments with Arg.
func KeyOf(statement string) KeyHash {
	k := KeyHash{h: fnvOffset}
	k.str(statement)
	return k
}

// Key is the key of statement run with args.
func Key(statement string, args []any) uint64 {
	k := KeyOf(statement)
	for _, a := range args {
		k.Arg(a)
	}
	return k.Sum()
}

func (k *KeyHash) byte(b byte) {
	k.h ^= uint64(b)
	k.h *= fnvPrime
}

func (k *KeyHash) u64(v uint64) {
	for i := range 8 {
		k.byte(byte(v >> (8 * i)))
	}
}

func (k *KeyHash) str(s string) {
	k.u64(uint64(len(s)))
	for i := 0; i < len(s); i++ {
		k.byte(s[i])
	}
}

// Write lets fmt write a fallback argument into the hash.
func (k *KeyHash) Write(p []byte) (int, error) {
	for _, b := range p {
		k.byte(b)
	}
	return len(p), nil
}

// Arg adds one argument. The usual database types go straight into the
// hash; pointers are followed, so two arguments that point at equal
// values hash equally; anything else is hashed as fmt prints it.
func (k *KeyHash) Arg(a any) {
	switch v := a.(type) {
	case nil:
		k.byte('n')
	case string:
		k.byte('s')
		k.str(v)
	case []byte:
		k.byte('b')
		k.u64(uint64(len(v)))
		_, _ = k.Write(v)
	case int64:
		k.byte('i')
		k.u64(uint64(v))
	case int:
		k.byte('i')
		k.u64(uint64(v))
	case int32:
		k.byte('i')
		k.u64(uint64(v))
	case bool:
		k.byte('t')
		if v {
			k.byte(1)
		} else {
			k.byte(0)
		}
	case float64:
		k.byte('f')
		k.u64(math.Float64bits(v))
	case time.Time:
		k.byte('T')
		k.u64(uint64(v.UnixNano()))
	default:
		rv := reflect.ValueOf(a)
		if rv.Kind() == reflect.Pointer {
			if rv.IsNil() {
				k.byte('n')
				return
			}
			k.Arg(rv.Elem().Interface())
			return
		}
		k.byte('?')
		fmt.Fprintf(k, "%T\x00%v", a, a)
	}
	k.byte(0)
}

// Sum is the key.
func (k KeyHash) Sum() uint64 { return k.h }

// Repeat is one query a strict Totals saw run again with the same
// arguments: its name and where it ran each time.
type Repeat struct {
	Kind  Kind
	Name  string
	First string
	Again string
}

func (r Repeat) String() string {
	return fmt.Sprintf("%s ran twice with the same arguments\nfirst:\n%s\nagain:\n%s", r.Name, r.First, r.Again)
}

type seenKey struct {
	kind Kind
	key  uint64
}

// Query counts one read of kind taking d against ctx's Totals, as Add
// does, and notes a repeat when hash (Key) was seen before in the
// request. A hash of 0 is never a repeat.
func Query(ctx context.Context, kind Kind, name string, hash uint64, d time.Duration) {
	t, _ := ctx.Value(key{}).(*Totals)
	if t == nil {
		return
	}
	t.n[kind].Add(1)
	t.ns[kind].Add(int64(d))

	if hash == 0 {
		return // not keyed: never a repeat
	}
	var stack string
	if t.strict.Load() {
		stack = callers()
	}
	k := seenKey{kind, hash}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.seen == nil {
		t.seen = map[seenKey]string{}
	}
	first, again := t.seen[k]
	if !again {
		t.seen[k] = stack
		return
	}
	t.repeats[kind]++
	if t.strict.Load() {
		t.found = append(t.found, Repeat{Kind: kind, Name: name, First: first, Again: stack})
	}
}

// Write counts one write of kind taking d against ctx's Totals, as Add
// does, and forgets the reads of kind seen so far: a read after a write
// may answer differently, so it is not a repeat.
func Write(ctx context.Context, kind Kind, d time.Duration) {
	t, _ := ctx.Value(key{}).(*Totals)
	if t == nil {
		return
	}
	t.n[kind].Add(1)
	t.ns[kind].Add(int64(d))
	t.mu.Lock()
	defer t.mu.Unlock()
	for k := range t.seen {
		if k.kind == kind {
			delete(t.seen, k)
		}
	}
}

// Counting reports whether ctx carries a Totals, so a tracer can skip
// hashing a query nothing will count.
func Counting(ctx context.Context) bool {
	t, _ := ctx.Value(key{}).(*Totals)
	return t != nil
}

// Repeats is how many queries of kind ran again with the same arguments.
func (t *Totals) Repeats(kind Kind) int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.repeats[kind]
}

// Strict makes t keep where each query ran, for RepeatedQueries. Tests
// only.
func (t *Totals) Strict() { t.strict.Store(true) }

// RepeatedQueries is every repeat a strict t saw, in order.
func (t *Totals) RepeatedQueries() []Repeat {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]Repeat(nil), t.found...)
}

// callers is the stack above the database layer: up to eight frames of
// this module's code outside the tracers and the generated queries.
func callers() string {
	pcs := make([]uintptr, 64)
	n := runtime.Callers(3, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	var b strings.Builder
	kept := 0
	for kept < 8 {
		f, more := frames.Next()
		if strings.HasPrefix(f.Function, "github.com/alethi-dev/gitstack/") && !inTracer(f.Function) {
			fmt.Fprintf(&b, "  %s\n    %s:%d\n", f.Function, f.File, f.Line)
			kept++
		}
		if !more {
			break
		}
	}
	return b.String()
}

func inTracer(function string) bool {
	for _, p := range []string{
		"github.com/alethi-dev/gitstack/internal/tally.Query",
		"github.com/alethi-dev/gitstack/internal/tally.callers",
		"github.com/alethi-dev/gitstack/internal/server/db.",
		"github.com/alethi-dev/gitstack/internal/storage/pgtrace.",
		"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest.",
	} {
		if strings.HasPrefix(function, p) {
			return true
		}
	}
	return false
}
