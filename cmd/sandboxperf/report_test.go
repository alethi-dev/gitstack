package main

import (
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)

func at(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }

func request(trace string, from, to int, pg, git int64) span {
	return span{TraceID: trace, Name: "GET /x", Root: true, Route: "/x", Start: at(from), End: at(to), PG: pg, Git: git}
}

func TestMeasureActionMatchesItsWindow(t *testing.T) {
	a := actionRun{Action: actPush, Start: at(100), End: at(200), ClientMs: 100}
	spans := []span{
		request("a", 110, 130, 2, 0),
		request("b", 140, 190, 3, 5),
		request("c", 90, 120, 100, 100),  // started before the action
		request("d", 190, 210, 100, 100), // ended after it
		{TraceID: "e", Name: "job", Root: true, Start: at(150), End: at(160), PG: 100}, // not a request
		{TraceID: "b", Name: spanPreReceive, Start: at(150), End: at(160), PG: 7, Git: 1},
		{TraceID: "b", Name: spanPostReceive, Start: at(170), End: at(180), PG: 9},
		{TraceID: "c", Name: spanPostReceive, Start: at(110), End: at(115), PG: 100}, // another action's push
	}
	got := measureAction(a, spans)
	want := measure{Requests: 2, ClientMs: 100, ServerMs: 70, PG: 2 + 3 + 7 + 9, Git: 5 + 1}
	if got != want {
		t.Fatalf("measureAction = %+v, want %+v", got, want)
	}
}

func TestSummarizeTakesMediansWithoutTheWarmUp(t *testing.T) {
	var actions []actionRun
	var spans []span
	// Runs 1 to 3 of each pass load a page with 2, 4 and 9 queries (median
	// 4); the delayed pass adds 10 ms to each. Run 0 is the warm-up.
	for pi, pass := range []string{passBaseline, passDelayed} {
		for run, pg := range []int64{50, 2, 9, 4} {
			from := 1000*(pi*10+run) + 10
			actions = append(actions, actionRun{Pass: pass, Run: run, Action: actUserPage,
				Start: at(from - 10), End: at(from + 100), ClientMs: float64(30 + 10*pi + run)})
			trace := pass + string(rune('0'+run))
			spans = append(spans, request(trace, from, from+20+10*pi+int(pg), pg, 0))
		}
	}
	got := summarize(actions, spans)
	if len(got) != 1 || got[0].Action != actUserPage {
		t.Fatalf("summarize = %+v", got)
	}
	b, d := got[0].Baseline, got[0].Delayed
	if b.PG != 4 || d.PG != 4 || b.ServerMs != 24 || d.ServerMs != 34 || b.ClientMs != 32 || d.ClientMs != 42 {
		t.Fatalf("baseline %+v, delayed %+v", b, d)
	}

	var out strings.Builder
	writeTable(&out, got)
	if !strings.Contains(out.String(), "| user page | 1 | 32 → 42 (+10) | 24 → 34 (+10) | 4 → 4 (+0) | 0 → 0 (+0) | 0 → 0 (+0) | 0 → 0 (+0) | 2.5 |") {
		t.Fatalf("table:\n%s", out.String())
	}
}

// A push's storage core steps: each round trip and bucket call counts in
// the nearest step above it, a write's time less its wait for the lease
// is how long it held the lease, and the push's hooks get rows of their
// own.
func TestStepsAndHooks(t *testing.T) {
	child := func(id, parent, name string, from, to int) span {
		return span{TraceID: "p", SpanID: id, ParentID: parent, Name: name, Start: at(from), End: at(to)}
	}
	refs := func(id, parent string) span {
		s := child(id, parent, "pg.select repo_state", 0, 0)
		s.Pool = "refs"
		return s
	}
	req := request("p", 110, 190, 9, 3)
	req.SpanID, req.Bucket = "r", 1
	sync := child("s", "w", "storage.sync", 125, 130)
	pre := child("h", "r", spanPreReceive, 140, 150)
	pre.PG = 2
	spans := []span{
		req,
		child("w", "r", "storage.write", 115, 185),
		child("l", "w", "storage.lease", 115, 125),
		refs("q1", "l"),
		sync,
		refs("q2", "s"),
		child("c", "w", "storage.commit_step", 155, 165),
		refs("q3", "c"),
		child("b", "c", "bucket.put", 156, 160),
		child("x", "w", "storage.release", 180, 184),
		refs("q4", "x"),
		pre,
		refs("q5", "h"),
		child("o", "r", "pg.select reviews", 0, 0), // the app's, under no step
	}
	a := actionRun{Pass: passBaseline, Run: 1, Action: actPush, Start: at(100), End: at(200), ClientMs: 100}
	got := summarize([]actionRun{a}, spans)
	if len(got) != 2 || got[0].Action != actPush || got[1].Action != actPreReceive {
		t.Fatalf("summarize = %+v", got)
	}
	push := got[0]
	if push.Baseline.PG != 9+2 || push.Baseline.CorePG != 5 || push.Baseline.Bucket != 1 {
		t.Fatalf("push = %+v", push.Baseline)
	}
	steps := map[string]step{}
	for _, s := range push.Steps {
		steps[s.Step] = s.Baseline
	}
	want := map[string]step{
		stepLeaseWait: {Count: 1, Ms: 10, PG: 1},
		stepLeaseHeld: {Count: 1, Ms: 60},
		stepSyncFill:  {Count: 1, Ms: 5, PG: 1},
		stepCommit:    {Count: 1, Ms: 10, PG: 1, Bucket: 1},
		stepRelease:   {Count: 1, Ms: 4, PG: 1},
	}
	if len(steps) != len(want) {
		t.Fatalf("steps = %+v, want %+v", steps, want)
	}
	for k, w := range want {
		if steps[k] != w {
			t.Errorf("%s = %+v, want %+v", k, steps[k], w)
		}
	}
	if h := got[1].Baseline; h.Requests != 1 || h.ServerMs != 10 || h.PG != 2 || h.CorePG != 1 {
		t.Fatalf("pre-receive = %+v", h)
	}
	var out strings.Builder
	writeSteps(&out, got)
	if !strings.Contains(out.String(), "| push a review | commit step | 1 → 0 (-1) | 10 → 0 (-10) | 1 → 0 (-1) | 1 → 0 (-1) |") {
		t.Fatalf("steps table:\n%s", out.String())
	}
}

func TestMedian(t *testing.T) {
	for _, c := range []struct {
		in   []float64
		want float64
	}{{nil, 0}, {[]float64{3}, 3}, {[]float64{5, 1, 3}, 3}, {[]float64{4, 1, 3, 2}, 2.5}} {
		if got := median(c.in); got != c.want {
			t.Errorf("median(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}
