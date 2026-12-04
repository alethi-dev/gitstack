package policyscript

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestMain doubles as the child process: the test binary started with
// "policy-eval" (and an optional memory limit) runs evalMain, as
// gitstack-server policy-eval runs EvalMain. "policy-eval-garbled" and
// "policy-eval-panic" stand in for a child gone wrong.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "policy-eval":
			limit := uint64(MemoryLimit)
			if len(os.Args) > 2 {
				n, err := strconv.ParseUint(os.Args[2], 10, 64)
				if err != nil {
					panic(err)
				}
				limit = n
			}
			os.Exit(evalMain(os.Stdin, os.Stdout, limit))
		case "policy-eval-garbled":
			_, _ = os.Stdout.WriteString("\x00\x00\x00\x05hello")
			os.Exit(0)
		case "policy-eval-panic":
			panic("the evaluator broke")
		}
	}
	os.Exit(m.Run())
}

// testChild is a Subprocess running this test binary as the child.
func testChild(t *testing.T, args ...string) *Subprocess {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if len(args) == 0 {
		args = []string{"policy-eval"}
	}
	return &Subprocess{Path: exe, Args: args}
}

// evalOne evaluates src on ins with sp, failing the test on the
// evaluator's own error.
func evalOne(t *testing.T, sp *Subprocess, src string, ins ...Input) Evaluation {
	t.Helper()
	ev, err := sp.Evaluate(context.Background(), []byte(src), ins)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	return ev
}

func TestSubprocessMatchesInProcess(t *testing.T) {
	sp := testChild(t)
	src := designExample + "\nprint(\"top level\")\n"
	inputs := []Input{sampleInput(), {ID: "R2", Agent: true, IsLane: true}, {ID: "R3", Change: Change{
		Files: []File{{Path: "internal/auth/x.go", Status: StatusModified, Added: 2}},
		Diffs: map[string]Diff{"internal/auth/x.go": {Added: []string{"caf\xe9 latin-1", "ok"}}},
	}}}
	ev := evalOne(t, sp, src, inputs...)
	if ev.Compile != nil || len(ev.Outcomes) != len(inputs) {
		t.Fatalf("Evaluate = %+v", ev)
	}
	p, err := Compile([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	for i, in := range inputs {
		want, werr := p.Run(context.Background(), in)
		if !reflect.DeepEqual(ev.Outcomes[i].Result, want) || fmt.Sprint(ev.Outcomes[i].Err) != fmt.Sprint(werr) {
			t.Errorf("input %d: child = %s, %v; in process = %s, %v", i, js(ev.Outcomes[i].Result), ev.Outcomes[i].Err, js(want), werr)
		}
	}
	// The script sees the diff's bytes as they are, invalid UTF-8 too.
	ev = evalOne(t, sp, "def review(r):\n    return [warn(repr(l)) for f in r.files for l in f.diff().added_lines]\n", inputs[2])
	if got := ev.Outcomes[0].Result.Requirements; len(got) != 2 || got[0].Message != `"caf\xe9 latin-1"` {
		t.Errorf("diff lines = %s", js(got))
	}
	// An empty result is nil both ways.
	ev = evalOne(t, sp, "def review(r):\n    return []\n", Input{})
	if ev.Outcomes[0].Result.Requirements != nil || mustRun(t, "def review(r):\n    return []\n", Input{}).Requirements != nil {
		t.Errorf("empty results: %#v", ev.Outcomes[0].Result)
	}
}

func TestSubprocessErrorPositions(t *testing.T) {
	sp := testChild(t)
	ev := evalOne(t, sp, "def review(r)\n    return []\n", Input{})
	var e *Error
	if !errors.As(ev.Compile, &e) || e.Pos != "2:1" || e.Msg != "got newline, want ':'" {
		t.Fatalf("compile error = %#v", ev.Compile)
	}
	src := "def review(r):\n    if r.id == \"boom\":\n        return [1 + \"x\"]\n    return []\n"
	ev = evalOne(t, sp, src, Input{ID: "ok"}, Input{ID: "boom"}, Input{ID: "ok2"})
	if ev.Compile != nil || ev.Outcomes[0].Err != nil || ev.Outcomes[2].Err != nil {
		t.Fatalf("outcomes = %+v", ev)
	}
	want := Path + ":3:19: unknown binary op: int + string"
	if err := ev.Outcomes[1].Err; !errors.As(err, &e) || err.Error() != want {
		t.Errorf("runtime error = %v, want %s", err, want)
	}
	ev = evalOne(t, sp, "def review(r):\n    for i in range(1000000000):\n        pass\n", Input{})
	if err := ev.Outcomes[0].Err; err == nil || !strings.Contains(err.Error(), "step budget exhausted") {
		t.Errorf("step budget = %v", err)
	}
}

// heapInUse is this process's live heap, to show a bomb didn't land in it.
func heapInUse() uint64 {
	s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}

// TestSubprocessSmallMemoryCap shows the cap works on a small one: what
// the watchdog (macOS) or RLIMIT_AS (Linux) stops.
func TestSubprocessSmallMemoryCap(t *testing.T) {
	small := testChild(t, "policy-eval", strconv.Itoa(64<<20))
	ev := evalOne(t, small, "X = [None] * 20000000\ndef review(r):\n    return []\n")
	if ev.Compile == nil || !strings.Contains(ev.Compile.Error(), "ran out of memory") {
		t.Fatalf("small cap: compile = %v", ev.Compile)
	}
	if ev := evalOne(t, small, "def review(r):\n    return []\n", Input{}); ev.Compile != nil || ev.Outcomes[0].Err != nil {
		t.Fatalf("small cap, a plain script: %+v", ev)
	}
}

func TestSubprocessOutOfMemory(t *testing.T) {
	sp := testChild(t)
	before := heapInUse()
	oom := fmt.Sprintf("%s: the script ran out of memory (limit %d MiB)", Path, MemoryLimit>>20)
	slow := fmt.Sprintf("%s: the script ran past its time limit (%s)", Path, DefaultTimeout)
	for _, tt := range []struct {
		name, src string
		// slowOK: the child may run past its time limit first. Off Linux
		// the 16 GiB list is zeroed in one non-preemptible step that the
		// watchdog can't interrupt; the replace runs the GC hard near
		// the cap before it fails.
		slowOK bool
	}{
		{"top-level list", "X = [None] * 1000000000\ndef review(r):\n    return []\n", runtime.GOOS != "linux"},
		{"range list", "X = list(range(1 << 30))\ndef review(r):\n    return []\n", false},
		{"string", "X = (\"x\" * (1 << 29)).replace(\"x\", \"yy\")\ndef review(r):\n    return []\n", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			start := time.Now()
			ev := evalOne(t, sp, tt.src, Input{})
			var e *Error
			if !errors.As(ev.Compile, &e) || e.Error() != oom && !(tt.slowOK && e.Error() == slow) {
				t.Fatalf("compile = %v", ev.Compile)
			}
			if d := time.Since(start); d > DefaultTimeout+2*time.Second {
				t.Errorf("took %s", d)
			}
		})
	}
	// In review(r), on one input of a batch: the others keep their
	// results, and the one after it runs in a new child.
	src := "def review(r):\n    if r.id == \"bomb\":\n        x = list(range(1 << 30))\n    return [warn(r.id)]\n"
	ev := evalOne(t, sp, src, Input{ID: "a"}, Input{ID: "bomb"}, Input{ID: "b"})
	if ev.Compile != nil || len(ev.Outcomes) != 3 {
		t.Fatalf("batch = %+v", ev)
	}
	if ev.Outcomes[0].Err != nil || ev.Outcomes[0].Result.Requirements[0].Message != "a" ||
		ev.Outcomes[2].Err != nil || ev.Outcomes[2].Result.Requirements[0].Message != "b" {
		t.Errorf("neighbours = %s", js(ev.Outcomes))
	}
	if err := ev.Outcomes[1].Err; err == nil || !strings.Contains(err.Error(), "ran out of memory") {
		t.Errorf("bomb = %v", err)
	}
	if after := heapInUse(); after > before+(64<<20) {
		t.Errorf("the test process grew from %d to %d MiB", before>>20, after>>20)
	}
}

func TestSubprocessTimeout(t *testing.T) {
	sp := testChild(t)
	sp.Timeout = 500 * time.Millisecond
	// Each count is one cheap step that scans 64 MiB: well inside the
	// step budget, and seconds of work.
	slow := "S = \"x\" * (1 << 26)\ndef review(r):\n    for i in range(10000):\n        S.count(\"y\")\n    return []\n"
	start := time.Now()
	ev := evalOne(t, sp, slow, Input{ID: "a"}, Input{ID: "b"})
	if ev.Compile != nil {
		t.Fatalf("compile = %v", ev.Compile)
	}
	for i, o := range ev.Outcomes {
		if o.Err == nil || o.Err.Error() != Path+": the script ran past its time limit (500ms)" {
			t.Errorf("outcome %d = %v", i, o.Err)
		}
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("took %s", took)
	}
	// Top-level code too.
	ev = evalOne(t, sp, "S = \"x\" * (1 << 26)\nX = [S.count(\"y\") for i in range(10000)]\ndef review(r):\n    pass\n")
	if ev.Compile == nil || !strings.Contains(ev.Compile.Error(), "ran past its time limit") {
		t.Errorf("top level = %v", ev.Compile)
	}
}

func TestSubprocessBrokenChild(t *testing.T) {
	ev := evalOne(t, testChild(t, "policy-eval-garbled"), "def review(r):\n    return []\n", Input{})
	if ev.Compile == nil || !strings.Contains(ev.Compile.Error(), "the script's evaluation failed: unreadable output") {
		t.Errorf("garbled = %v", ev.Compile)
	}
	ev = evalOne(t, testChild(t, "policy-eval-panic"), "def review(r):\n    return []\n", Input{})
	if ev.Compile == nil || ev.Compile.Error() != Path+": the script's evaluation failed: panic: the evaluator broke" {
		t.Errorf("panic = %v", ev.Compile)
	}
	_, err := (&Subprocess{Path: "/nonexistent/policy-eval"}).Evaluate(context.Background(), []byte("x"), nil)
	if !errors.Is(err, ErrUnavailable) {
		t.Errorf("missing binary = %v", err)
	}
	// A canceled run kills the child and is ctx's error.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	sp := testChild(t)
	sp.Timeout = 10 * time.Second
	_, err = sp.Evaluate(ctx, []byte("S = \"x\" * (1 << 26)\ndef review(r):\n    for i in range(10000):\n        S.count(\"y\")\n"), []Input{{}})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("canceled = %v", err)
	}
}

// countingEvaluator counts evaluations and how many run at once.
type countingEvaluator struct {
	inner         Evaluator
	delay         time.Duration
	calls, inputs atomic.Int32
	running, peak atomic.Int32
	mu            sync.Mutex
}

func (c *countingEvaluator) Evaluate(ctx context.Context, src []byte, ins []Input) (Evaluation, error) {
	c.calls.Add(1)
	c.inputs.Add(int32(len(ins))) //nolint:gosec // test sizes
	n := c.running.Add(1)
	defer c.running.Add(-1)
	c.mu.Lock()
	if n > c.peak.Load() {
		c.peak.Store(n)
	}
	c.mu.Unlock()
	time.Sleep(c.delay)
	return c.inner.Evaluate(ctx, src, ins)
}

func useEvaluator(t *testing.T, e Evaluator) {
	t.Helper()
	resetMemos()
	UseEvaluator(e)
	t.Cleanup(func() {
		UseEvaluator(nil)
		resetMemos()
	})
}

func TestEvaluatorMemo(t *testing.T) {
	c := &countingEvaluator{inner: testChild(t)}
	useEvaluator(t, c)
	src := []byte("def review(r):\n    return [warn(r.id)]\n")
	ctx := context.Background()
	res, err := Run(ctx, src, Input{ID: "R1"})
	if err != nil || res.Requirements[0].Message != "R1" || c.calls.Load() != 1 {
		t.Fatalf("Run = %v, %v after %d calls", res, err, c.calls.Load())
	}
	// A hit spawns nothing; a batch evaluates only its misses, together.
	if _, err := Run(ctx, src, Input{ID: "R1"}); err != nil || c.calls.Load() != 1 {
		t.Fatalf("memo hit: %v, %d calls", err, c.calls.Load())
	}
	outs := RunAll(ctx, src, []Input{{ID: "R1"}, {ID: "R2"}, {ID: "R3"}})
	if c.calls.Load() != 2 || c.inputs.Load() != 3 {
		t.Fatalf("batch: %d calls, %d inputs", c.calls.Load(), c.inputs.Load())
	}
	for i, o := range outs {
		if want := fmt.Sprintf("R%d", i+1); o.Err != nil || o.Result.Requirements[0].Message != want {
			t.Errorf("outcome %d = %+v", i, o)
		}
	}
	// A compile is memoized: Check after a run, and a run after a failed
	// Check, spawn nothing.
	if err := Check(ctx, src); err != nil || c.calls.Load() != 2 {
		t.Fatalf("Check after a run: %v, %d calls", err, c.calls.Load())
	}
	bomb := []byte("X = list(range(1 << 30))\ndef review(r):\n    return []\n")
	if err := Check(ctx, bomb); err == nil || !strings.Contains(err.Error(), "ran out of memory") || c.calls.Load() != 3 {
		t.Fatalf("Check bomb: %v, %d calls", err, c.calls.Load())
	}
	if err := Check(ctx, bomb); err == nil || c.calls.Load() != 3 {
		t.Fatalf("Check bomb again: %v, %d calls", err, c.calls.Load())
	}
	if _, err := Run(ctx, bomb, Input{ID: "R9"}); err == nil || !strings.Contains(err.Error(), "ran out of memory") || c.calls.Load() != 3 {
		t.Fatalf("Run bomb: %v, %d calls", err, c.calls.Load())
	}
	// The evaluator's own failure is not memoized.
	UseEvaluator(&Subprocess{Path: "/nonexistent/policy-eval"})
	if _, err := Run(ctx, src, Input{ID: "R4"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unavailable = %v", err)
	}
	UseEvaluator(c)
	if res, err := Run(ctx, src, Input{ID: "R4"}); err != nil || res.Requirements[0].Message != "R4" {
		t.Fatalf("after unavailable = %v, %v", res, err)
	}
}

func TestEvaluatorConcurrencyLimit(t *testing.T) {
	c := &countingEvaluator{inner: testChild(t), delay: 20 * time.Millisecond}
	useEvaluator(t, c)
	var wg sync.WaitGroup
	for i := range 3 * MaxConcurrent {
		wg.Go(func() {
			src := fmt.Appendf(nil, "def review(r):\n    return [warn(%q)]\n", strconv.Itoa(i))
			if _, err := Run(context.Background(), src, Input{}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if p := c.peak.Load(); p > MaxConcurrent || p < 2 {
		t.Errorf("peak concurrency %d, want 2..%d", p, MaxConcurrent)
	}
	// Waiting for a slot honours ctx.
	for range MaxConcurrent {
		slots <- struct{}{}
	}
	defer func() {
		for range MaxConcurrent {
			<-slots
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := Run(ctx, []byte("def review(r):\n    return []\n"), Input{ID: "wait"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Run with every slot taken = %v; want the deadline", err)
	}
	if err := Check(ctx, []byte("def review(r):\n    return None\n")); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Check with every slot taken = %v; want the deadline", err)
	}
}

// BenchmarkSubprocessCold is one cold evaluation in a child process: the
// cost of a memo miss on a server.
func BenchmarkSubprocessCold(b *testing.B) {
	exe, err := os.Executable()
	if err != nil {
		b.Fatal(err)
	}
	sp := &Subprocess{Path: exe, Args: []string{"policy-eval"}}
	src := []byte(designExample)
	for _, n := range []int{1, 20} {
		ins := make([]Input, n)
		for i := range ins {
			ins[i] = sampleInput()
		}
		b.Run(fmt.Sprint("inputs=", n), func(b *testing.B) {
			for range b.N {
				if _, err := sp.Evaluate(context.Background(), src, ins); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
