package policyscript

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// pushExample is push(p) from the top of
// docs/design/2026-12-05-policy-star-checks.md.
const pushExample = checksDesignExample + `
def push(p):
    if p.kind == "base":
        return [check("build-and-test", on_fail = "revert"), check("e2e")]
    if p.kind == "tag":
        return [check("release")]
    return []
`

func runPush(t *testing.T, src string, in PushInput) (Result, error) {
	t.Helper()
	p, err := Compile([]byte(src))
	if err != nil {
		return Result{}, err
	}
	return p.RunPush(context.Background(), in)
}

func samplePush() PushInput {
	return PushInput{
		Ref: "refs/heads/main", Kind: PushBase, Before: "aaa", SHA: "bbb",
		Pusher:  Author{Handle: "dana", Agent: true},
		Reviews: []PushReview{{ID: "R11", Author: Author{Handle: "sam"}}, {ID: "R12", Author: Author{Handle: "bot", Agent: true}}},
		Change: Change{
			Files:   []File{{Path: "ui/app.ts", Status: StatusModified, Added: 1}, {Path: "go.mod", Status: StatusModified}},
			Commits: []Commit{{SHA: "bbb", Subject: "land R12"}},
			Diffs:   map[string]Diff{"ui/app.ts": {Added: []string{"x()"}}},
		},
	}
}

func TestPushDesignExample(t *testing.T) {
	for _, tt := range []struct {
		kind string
		want []Requirement
	}{
		{PushBase, []Requirement{{Kind: KindCheck, Name: "build-and-test", OnFail: OnFailRevert}, {Kind: KindCheck, Name: "e2e"}}},
		{PushTag, []Requirement{{Kind: KindCheck, Name: "release"}}},
		{PushBranch, nil},
	} {
		t.Run(tt.kind, func(t *testing.T) {
			in := samplePush()
			in.Kind = tt.kind
			res, err := runPush(t, pushExample, in)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(res.Requirements, tt.want) {
				t.Errorf("got %s, want %s", js(res.Requirements), js(tt.want))
			}
		})
	}
	if got := (Requirement{Kind: KindCheck, Name: "build-and-test", OnFail: OnFailRevert}).String(); got != `check("build-and-test", on_fail = "revert")` {
		t.Errorf("String = %s", got)
	}
}

func TestPushFields(t *testing.T) {
	for _, tt := range []struct{ expr, want string }{
		{`p.ref`, "refs/heads/main"},
		{`p.kind`, "base"},
		{`p.before`, "aaa"},
		{`p.sha`, "bbb"},
		{`p.pusher.handle`, "dana"},
		{`str(p.pusher.agent)`, "True"},
		{`",".join([r.id for r in p.reviews])`, "R11,R12"},
		{`p.reviews[0].author.handle`, "sam"},
		{`str([r.author.agent for r in p.reviews])`, "[False, True]"},
		{`type(p.reviews[0])`, "push_review"},
		{`p.commits[0].subject`, "land R12"},
		{`",".join([f.path for f in p.files])`, "ui/app.ts,go.mod"},
		{`str(p.files[0].diff().added_lines)`, `["x()"]`},
		{`str(p.files[1].diff().added_lines)`, `[]`},
		{`type(p)`, "push"},
		{`str(dir(p))`, `["before", "commits", "files", "kind", "pusher", "ref", "reviews", "sha"]`},
	} {
		t.Run(tt.expr, func(t *testing.T) {
			res, err := runPush(t, "def review(r):\n    pass\ndef push(p):\n    return [check("+tt.expr+" or \"(empty)\")]\n", samplePush())
			if err != nil {
				t.Fatal(err)
			}
			if got := res.Requirements[0].Name; got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
	for _, tt := range []struct{ name, expr, wantErr string }{
		{"frozen", `p.files.append(1)`, "frozen"},
		{"reviews frozen", `p.reviews.append(1)`, "frozen"},
		{"no checks", `p.checks`, "push has no .checks field or method"},
		{"diff over cap", `p.files[0].diff()`, "the push's diff is over the 1 MiB policy.star cap"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in := samplePush()
			in.DiffOverCap = true
			_, err := runPush(t, "def review(r):\n    pass\ndef push(p):\n    "+tt.expr+"\n", in)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) || !strings.HasPrefix(err.Error(), Path+":4:") {
				t.Fatalf("err = %v, want %q at line 4", err, tt.wantErr)
			}
		})
	}
}

// p.reviews is empty for a direct push, and lists at most MaxPushReviews.
func TestPushReviews(t *testing.T) {
	src := "def review(r):\n    pass\ndef push(p):\n    return [check(str(len(p.reviews)))]\n"
	direct := samplePush()
	direct.Reviews = nil
	many := samplePush()
	many.Reviews = make([]PushReview, MaxPushReviews+5)
	for _, tt := range []struct {
		name string
		in   PushInput
		want string
	}{{"direct push", direct, "0"}, {"land", samplePush(), "2"}, {"over the cap", many, fmt.Sprint(MaxPushReviews)}} {
		t.Run(tt.name, func(t *testing.T) {
			res, err := runPush(t, src, tt.in)
			if err != nil || res.Requirements[0].Name != tt.want {
				t.Fatalf("len(p.reviews) = %s, %v; want %s", js(res), err, tt.want)
			}
		})
	}
}

func TestPushReturnValues(t *testing.T) {
	for _, tt := range []struct {
		body    string
		want    int
		wantErr string
	}{
		{body: "return None", want: 0},
		{body: "return (check('a'), check('b', by = 'gha'))", want: 2},
		{body: "return [lgtms(1)]", wantErr: "push(p) returned lgtms at index 0; push(p) returns only checks"},
		{body: "return [check('a'), block('no')]", wantErr: "push(p) returned block at index 1; push(p) returns only checks"},
		{body: "return [check('t', per = 'review')]", wantErr: `push(p) returned check("t", per = "review") at index 0; a push has no review, so its checks can't be per = "review"`},
		{body: "return check('a')", wantErr: "push(p) must return a list of checks or None, got requirement"},
		{body: "return ['a']", wantErr: "push(p) returned string at index 0, want a check"},
		{body: "return [check('c%d' % i) for i in range(1001)]", wantErr: "push(p) returned 1001 requirements, over the limit of 1000"},
	} {
		t.Run(tt.body, func(t *testing.T) {
			res, err := runPush(t, "def review(r):\n    pass\ndef push(p):\n    "+tt.body+"\n", samplePush())
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) || !strings.HasPrefix(err.Error(), Path+":3:") {
					t.Fatalf("err = %v, want %q at push's def", err, tt.wantErr)
				}
				return
			}
			if err != nil || len(res.Requirements) != tt.want {
				t.Fatalf("got %s, %v; want %d requirements", js(res), err, tt.want)
			}
		})
	}
	if _, err := Compile([]byte("def review(r):\n    pass\ndef push(p, q):\n    pass\n")); err == nil || err.Error() != Path+":3:1: push must take one parameter, push(p)" {
		t.Errorf("arity: %v", err)
	}
}

// A script without push(p) asks a push for nothing, through every path.
func TestPushWithoutPush(t *testing.T) {
	src := "print('top')\ndef review(r):\n    return [lgtms(1)]\n"
	res, err := runPush(t, src, samplePush())
	if err != nil || !reflect.DeepEqual(res, Result{}) {
		t.Errorf("in process: %s, %v", js(res), err)
	}
	resetMemos()
	if res, err := RunPush(context.Background(), []byte(src), samplePush()); err != nil || !reflect.DeepEqual(res, Result{}) {
		t.Errorf("RunPush: %s, %v", js(res), err)
	}
	ev, err := testChild(t).EvaluatePush(context.Background(), []byte(src), []PushInput{samplePush()})
	if err != nil || ev.Compile != nil || len(ev.Outcomes) != 1 || ev.Outcomes[0].Err != nil || !reflect.DeepEqual(ev.Outcomes[0].Result, Result{}) {
		t.Errorf("child: %s, %v", js(ev), err)
	}
}

func TestRunPushMemo(t *testing.T) {
	resetMemos()
	src := []byte("def review(r):\n    return [lgtms(1)]\ndef push(p):\n    print(p.ref)\n    return [check(p.kind)]\n")
	in := samplePush()
	res, err := RunPush(context.Background(), src, in)
	if err != nil || len(res.Requirements) != 1 || res.Requirements[0].Name != "base" || res.Prints[0] != "refs/heads/main" {
		t.Fatalf("RunPush = %s, %v", js(res), err)
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if again, err := RunPush(canceledCtx, src, in); err != nil || !reflect.DeepEqual(again, res) {
		t.Fatalf("memo hit = %s, %v", js(again), err)
	}
	other := in
	other.SHA = "ccc"
	if _, err := RunPush(canceledCtx, src, other); !errors.Is(err, context.Canceled) {
		t.Errorf("another sha hit the memo: %v", err)
	}
	// The land's reviews are part of the key, apart from the change.
	otherReviews := in
	otherReviews.Reviews = []PushReview{{ID: "R13"}}
	if _, err := RunPush(canceledCtx, src, otherReviews); !errors.Is(err, context.Canceled) {
		t.Errorf("other reviews hit the memo: %v", err)
	}
	// A Key stands for the change, as for a review.
	keyed := in
	keyed.Key = "k"
	if _, err := RunPush(context.Background(), src, keyed); err != nil {
		t.Fatal(err)
	}
	light := keyed
	light.Diffs, light.Files = nil, nil
	if _, err := RunPush(canceledCtx, src, light); err != nil {
		t.Errorf("keyed push without its change missed: %v", err)
	}
	// A review and a push never share an entry.
	rk, _ := resultKey([32]byte{}, Input{})
	pk, _ := pushKey([32]byte{}, PushInput{})
	if rk == pk {
		t.Error("review and push keys collide")
	}
	outs := RunAllPush(context.Background(), src, []PushInput{in, other})
	if outs[0].Err != nil || outs[1].Err != nil || outs[1].Result.Requirements[0].Name != "base" {
		t.Errorf("RunAllPush = %s", js(outs))
	}
}

// push(p) runs in the child process under a Subprocess, with its limits:
// one input that blows up fails alone.
func TestPushSubprocess(t *testing.T) {
	sp := testChild(t)
	in := samplePush()
	ev, err := sp.EvaluatePush(context.Background(), []byte(pushExample), []PushInput{in, {Kind: PushTag}})
	if err != nil || ev.Compile != nil || len(ev.Outcomes) != 2 {
		t.Fatalf("EvaluatePush = %s, %v", js(ev), err)
	}
	for i, pin := range []PushInput{in, {Kind: PushTag}} {
		want, werr := runPush(t, pushExample, pin)
		if werr != nil || ev.Outcomes[i].Err != nil || !reflect.DeepEqual(ev.Outcomes[i].Result, want) {
			t.Errorf("input %d: child %s, %v; in process %s, %v", i, js(ev.Outcomes[i]), ev.Outcomes[i].Err, js(want), werr)
		}
	}
	// p.reviews crosses to the child in the frame.
	readsReviews := []byte("def review(r):\n    pass\ndef push(p):\n    return [check(r.id + \":\" + r.author.handle + \":\" + str(r.author.agent)) for r in p.reviews]\n")
	ev, err = sp.EvaluatePush(context.Background(), readsReviews, []PushInput{in})
	if err != nil || len(ev.Outcomes) != 1 || ev.Outcomes[0].Err != nil || len(ev.Outcomes[0].Result.Requirements) != 2 ||
		ev.Outcomes[0].Result.Requirements[1].Name != "R12:bot:True" {
		t.Fatalf("child p.reviews = %s, %v", js(ev), err)
	}
	src := "def review(r):\n    pass\ndef push(p):\n    if p.ref == \"bomb\":\n        x = list(range(1 << 30))\n    return [check(p.ref)]\n"
	ev, err = sp.EvaluatePush(context.Background(), []byte(src), []PushInput{{Ref: "a"}, {Ref: "bomb"}, {Ref: "b"}})
	if err != nil || len(ev.Outcomes) != 3 {
		t.Fatalf("batch = %s, %v", js(ev), err)
	}
	if ev.Outcomes[0].Err != nil || ev.Outcomes[0].Result.Requirements[0].Name != "a" ||
		ev.Outcomes[2].Err != nil || ev.Outcomes[2].Result.Requirements[0].Name != "b" {
		t.Errorf("neighbours = %s", js(ev.Outcomes))
	}
	if err := ev.Outcomes[1].Err; err == nil || !strings.Contains(err.Error(), "ran out of memory") {
		t.Errorf("bomb = %v", err)
	}
	// Through RunPush with the Subprocess installed.
	useEvaluator(t, sp)
	if res, err := RunPush(context.Background(), []byte(pushExample), in); err != nil || len(res.Requirements) != 2 {
		t.Errorf("RunPush under a Subprocess = %s, %v", js(res), err)
	}
	if _, err := RunPush(context.Background(), []byte("def push(p):\n    pass\n"), in); err == nil || err.Error() != Path+": review(r) is not defined" {
		t.Errorf("compile error = %v", err)
	}
}

// reviewOnlyEvaluator is an Evaluator that runs no push(p).
type reviewOnlyEvaluator struct{}

func (reviewOnlyEvaluator) Evaluate(context.Context, []byte, []Input) (Evaluation, error) {
	return Evaluation{}, nil
}

// Under an Evaluator that can't run push(p), RunPush fails as unavailable,
// unmemoized, and never runs the script in this process.
func TestPushNeedsAPushEvaluator(t *testing.T) {
	useEvaluator(t, reviewOnlyEvaluator{})
	src := []byte(pushExample)
	for range 2 {
		if _, err := RunPush(context.Background(), src, samplePush()); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("err = %v, want ErrUnavailable", err)
		}
	}
}
