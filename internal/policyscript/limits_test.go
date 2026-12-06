package policyscript

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// A script over MaxScriptBytes is a compile error everywhere, and a
// server never starts a child for it.
func TestScriptOverMaxBytes(t *testing.T) {
	src := []byte("def review(r):\n    return []\n" + strings.Repeat("#", MaxScriptBytes))
	want := Path + ": the file is over the limit of 256 KiB"
	if _, err := Compile(src); err == nil || err.Error() != want {
		t.Errorf("Compile = %v", err)
	}
	useEvaluator(t, &Subprocess{Path: "/nonexistent/policy-eval"})
	if err := Check(context.Background(), src); err == nil || err.Error() != want {
		t.Errorf("Check = %v; want the size error, not the evaluator's", err)
	}
	if _, err := Run(context.Background(), src, Input{ID: "R1"}); err == nil || err.Error() != want {
		t.Errorf("Run = %v", err)
	}
}

func TestGroupOverMaxHandles(t *testing.T) {
	src := []byte("G = group(*[\"h%d\" % i for i in range(1001)])\ndef review(r):\n    return []\n")
	if _, err := Compile(src); err == nil || !strings.Contains(err.Error(), "has 1001 handles, over the limit of 1000") {
		t.Errorf("Compile = %v", err)
	}
}

// A result over the limits is the script's error, in the child before it
// is encoded as in this process.
func TestResultOverLimits(t *testing.T) {
	cases := map[string]struct{ src, want string }{
		"handles": {
			"G = group(*[\"h%d\" % i for i in range(1000)])\ndef review(r):\n    return [all_of(*[lgtms(1, by = G) for i in range(11)])]\n",
			"review(r) returned 11000 group handles, over the limit of 10000",
		},
		"text": {
			"def review(r):\n    return [block(\"x\" * 300000)]\n",
			"review(r) returned 292 KiB of text, over the limit of 256 KiB",
		},
		"labels": {
			"def review(r):\n    return [check(\"c%d\" % i, per = \"review\", labels = [(\"%d\" % (10 + j)) + \"x\" * 38 for j in range(20)]) for i in range(400)]\n",
			"review(r) returned 316 KiB of text, over the limit of 256 KiB",
		},
		"too many labels": {
			"def review(r):\n    return [check(\"c\", per = \"review\", labels = [\"l%d\" % j for j in range(100000)])]\n",
			"check: labels has 100000 entries, over the limit of 20",
		},
		"requirements": {
			"def review(r):\n    return [lgtms(1) for i in range(1001)]\n",
			"review(r) returned 1001 requirements, over the limit of 1000",
		},
	}
	sp := testChild(t)
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			p, err := Compile([]byte(c.src))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Run(context.Background(), Input{ID: "R1"}); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("in process: %v", err)
			}
			ev := evalOne(t, sp, c.src, Input{ID: "R1"})
			if len(ev.Outcomes) != 1 || ev.Outcomes[0].Err == nil || !strings.Contains(ev.Outcomes[0].Err.Error(), c.want) {
				t.Errorf("child: %+v", ev.Outcomes)
			}
		})
	}
}

// The memo counts every word of a result, nested ones too, and keeps no
// entry over a sixteenth of its bytes.
func TestMemoBoundsResults(t *testing.T) {
	handles := make([]string, 5000)
	for i := range handles {
		handles[i] = "handle"
	}
	nested := ran{res: Result{Requirements: []Requirement{{Kind: KindAllOf, Children: []Requirement{{Kind: KindLGTMs, By: []Group{{Handles: handles}}}}}}}}
	if n := nested.size(); n < 5000*(16+len("handle")) {
		t.Errorf("size of 5000 nested handles = %d", n)
	}
	m := newMemo(100, 64<<10, ran.size)
	m.put([32]byte{1}, nested)
	if _, ok := m.get([32]byte{1}); ok {
		t.Error("the memo kept an entry over a sixteenth of its bytes")
	}
	small := ran{res: Result{Requirements: []Requirement{{Kind: KindLGTMs}}}}
	m.put([32]byte{2}, small)
	if _, ok := m.get([32]byte{2}); !ok {
		t.Error("the memo dropped a small entry")
	}
}

// One Evaluate call stops at its budget: the inputs it did not reach fail
// with ErrUnavailable (never memoized), so a slow script holds a slot for
// the budget at most and the next call carries on.
func TestSubprocessBudget(t *testing.T) {
	sp := testChild(t)
	sp.Timeout = 500 * time.Millisecond
	sp.Budget = 1200 * time.Millisecond
	slow := "S = \"x\" * (1 << 26)\ndef review(r):\n    for i in range(10000):\n        S.count(\"y\")\n    return []\n"
	start := time.Now()
	ev := evalOne(t, sp, slow, Input{ID: "a"}, Input{ID: "b"}, Input{ID: "c"}, Input{ID: "d"}, Input{ID: "e"})
	if took := time.Since(start); took > sp.Budget+time.Second {
		t.Errorf("took %s, budget %s", took, sp.Budget)
	}
	if len(ev.Outcomes) != 5 {
		t.Fatalf("%d outcomes", len(ev.Outcomes))
	}
	if err := ev.Outcomes[0].Err; err == nil || !strings.Contains(err.Error(), "ran past its time limit") {
		t.Errorf("first input = %v", err)
	}
	unavailable := 0
	for i, o := range ev.Outcomes {
		switch {
		case errors.Is(o.Err, ErrUnavailable):
			unavailable++
			if memoizable(o.Err) {
				t.Errorf("outcome %d would be memoized", i)
			}
		case o.Err == nil || !strings.Contains(o.Err.Error(), "ran past its time limit"):
			t.Errorf("outcome %d = %v", i, o.Err)
		}
	}
	if unavailable == 0 {
		t.Error("no input was left for the next call")
	}
	// A budget spent before the first child compiles is the evaluator's
	// failure, not the script's.
	sp.Budget = time.Nanosecond
	if _, err := sp.Evaluate(context.Background(), []byte(slow), []Input{{ID: "a"}}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Evaluate past its budget = %v", err)
	}
}

// Empty prints count against the print cap too: a flood of them is cut,
// so a result stays small enough to memoize.
func TestEmptyPrintsAreCapped(t *testing.T) {
	p, err := Compile([]byte("X = [print(\"\") for i in range(450000)]\ndef review(r):\n    return []\n"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Run(context.Background(), Input{ID: "R1"})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(res.Prints); n > maxPrintBytes/printLineCost+1 {
		t.Errorf("kept %d print lines", n)
	}
	if got := res.Prints[len(res.Prints)-1]; got != "(print output truncated)" {
		t.Errorf("last line = %q", got)
	}
	if n := (ran{res: res}).size(); n > resultMemoMaxBytes/16 {
		t.Errorf("result size %d is over what the memo keeps", n)
	}
}
