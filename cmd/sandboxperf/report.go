package main

import (
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
)

// The two passes the mage target runs.
const (
	passBaseline = "baseline"
	passDelayed  = "delayed"
)

// measure is what one action cost, from the client's clock and the
// server's spans. Counts are float64 so a median of an even number of
// runs can fall between two.
type measure struct {
	Requests float64 `json:"requests"`
	ClientMs float64 `json:"client_ms"`
	ServerMs float64 `json:"server_ms"`
	PG       float64 `json:"pg_queries"`
	PGMs     float64 `json:"pg_ms"`
	Git      float64 `json:"git_processes"`
	Bucket   float64 `json:"bucket_calls"`
	BucketMs float64 `json:"bucket_ms"`
	// CorePG is the Postgres round trips the storage core made on its ref
	// tables (pool "refs"), counted from their spans; they are in PG too.
	CorePG float64 `json:"core_pg_queries"`
}

// step is what one of the storage core's steps cost in one action run:
// how many times it ran, its time, and the Postgres round trips and
// bucket calls made under it.
type step struct {
	Count  float64 `json:"count"`
	Ms     float64 `json:"ms"`
	PG     float64 `json:"pg"`
	Bucket float64 `json:"bucket"`
}

// The storage core's steps, as the report names them, in report order.
// A write's span (storage.write) less its wait for the lease is how long
// it held the repo's writers up.
const (
	stepLeaseWait   = "lease wait and take"
	stepLeaseHeld   = "lease held"
	stepSyncCurrent = "sync, cache current"
	stepSyncFill    = "sync, cache filled"
	stepCommit      = "commit step"
	stepRelease     = "lease release"
	stepReplay      = "replay of pending pushes"
)

var stepOrder = []string{stepLeaseWait, stepLeaseHeld, stepSyncCurrent, stepSyncFill, stepCommit, stepRelease, stepReplay}

// stepOf names the step a storage span is, "" for none.
func stepOf(s span) string {
	switch s.Name {
	case "storage.lease":
		return stepLeaseWait
	case "storage.write":
		return stepLeaseHeld
	case "storage.sync":
		if s.Current {
			return stepSyncCurrent
		}
		return stepSyncFill
	case "storage.commit_step":
		return stepCommit
	case "storage.release":
		return stepRelease
	case "storage.replay":
		return stepReplay
	}
	return ""
}

// spanIndex finds a span's parent.
type spanIndex map[[2]string]span

func indexSpans(spans []span) spanIndex {
	ix := spanIndex{}
	for _, s := range spans {
		if s.SpanID != "" {
			ix[[2]string{s.TraceID, s.SpanID}] = s
		}
	}
	return ix
}

func (ix spanIndex) parent(s span) (span, bool) {
	if s.ParentID == "" || strings.Trim(s.ParentID, "0") == "" {
		return span{}, false
	}
	p, ok := ix[[2]string{s.TraceID, s.ParentID}]
	return p, ok
}

// under reports whether s is a or below it.
func (ix spanIndex) under(s, a span) bool {
	for {
		if s.TraceID == a.TraceID && s.SpanID == a.SpanID {
			return true
		}
		p, ok := ix.parent(s)
		if !ok {
			return false
		}
		s = p
	}
}

// stepAbove is the step of the nearest storage span above s.
func (ix spanIndex) stepAbove(s span) string {
	for {
		p, ok := ix.parent(s)
		if !ok {
			return ""
		}
		if name := stepOf(p); name != "" {
			return name
		}
		s = p
	}
}

// actionTraces is the traces of the request spans that started and ended
// inside a's window, and those spans.
func actionTraces(a actionRun, spans []span) (map[string]bool, []span) {
	traces := map[string]bool{}
	var reqs []span
	for _, s := range spans {
		if !s.Root || s.Route == "" || s.Start.Before(a.Start) || s.End.After(a.End) {
			continue
		}
		traces[s.TraceID] = true
		reqs = append(reqs, s)
	}
	return traces, reqs
}

// measureAction adds up the spans of one action run: every request span
// that started and ended inside its window, and the hook spans in those
// requests' traces. Server time is the requests' own time; the hooks run
// inside receive-pack's request, so their time is in it already, but
// their queries and git processes are counted on the hook spans alone.
func measureAction(a actionRun, spans []span) measure {
	m := measure{ClientMs: a.ClientMs}
	traces, reqs := actionTraces(a, spans)
	for _, s := range reqs {
		m.Requests++
		m.ServerMs += s.ms()
		m.add(s)
	}
	for _, s := range spans {
		if !traces[s.TraceID] || s.Root {
			continue
		}
		switch {
		case s.Name == spanPreReceive || s.Name == spanPostReceive:
			m.add(s)
		case strings.HasPrefix(s.Name, prefixPG) && s.Pool == "refs":
			m.CorePG++
		}
	}
	return m
}

// measureHook is one hook's share of a push: the hook span named name in
// the action's traces, with its time as the server time.
func measureHook(a actionRun, spans []span, name string) (measure, bool) {
	traces, _ := actionTraces(a, spans)
	ix := indexSpans(spans)
	var m measure
	var hooks []span
	for _, s := range spans {
		if traces[s.TraceID] && s.Name == name {
			m.Requests++
			m.ServerMs += s.ms()
			m.add(s)
			hooks = append(hooks, s)
		}
	}
	if len(hooks) == 0 {
		return m, false
	}
	for _, s := range spans {
		if !traces[s.TraceID] || !strings.HasPrefix(s.Name, prefixPG) || s.Pool != "refs" {
			continue
		}
		for _, h := range hooks {
			if ix.under(s, h) {
				m.CorePG++
				break
			}
		}
	}
	return m, true
}

// measureSteps is the storage core's steps in one action run.
func measureSteps(a actionRun, spans []span, ix spanIndex) map[string]step {
	traces, _ := actionTraces(a, spans)
	out := map[string]step{}
	leaseOf := map[string]float64{} // a write's span id: its lease wait
	for _, s := range spans {
		if !traces[s.TraceID] || s.Name != "storage.lease" {
			continue
		}
		if p, ok := ix.parent(s); ok && p.Name == "storage.write" {
			leaseOf[p.SpanID] += s.ms()
		}
	}
	for _, s := range spans {
		if !traces[s.TraceID] {
			continue
		}
		if name := stepOf(s); name != "" {
			st := out[name]
			st.Count++
			st.Ms += s.ms()
			if name == stepLeaseHeld {
				st.Ms -= leaseOf[s.SpanID]
			}
			out[name] = st
			continue
		}
		var pg, bucket float64
		switch {
		case strings.HasPrefix(s.Name, prefixPG):
			pg = 1
		case strings.HasPrefix(s.Name, prefixBucket):
			bucket = 1
		default:
			continue
		}
		if name := ix.stepAbove(s); name != "" {
			st := out[name]
			st.PG += pg
			st.Bucket += bucket
			out[name] = st
		}
	}
	return out
}

func (m *measure) add(s span) {
	m.PG += float64(s.PG)
	m.PGMs += s.PGMs
	m.Git += float64(s.Git)
	m.Bucket += float64(s.Bucket)
	m.BucketMs += s.BucketMs
}

// result is one action's medians in both passes, with the storage core's
// steps.
type result struct {
	Action   string       `json:"action"`
	Baseline measure      `json:"baseline"`
	Delayed  measure      `json:"delayed"`
	Steps    []stepResult `json:"steps,omitempty"`
}

// stepResult is one step's medians in both passes.
type stepResult struct {
	Step     string `json:"step"`
	Baseline step   `json:"baseline"`
	Delayed  step   `json:"delayed"`
}

// The rows the report derives from a push: its hooks alone, and its two
// ref advertisements (receive-pack's, the ones that answer 200).
const (
	actPreReceive  = "push: pre-receive hook"
	actPostReceive = "push: post-receive hook"
	actAdvertise   = "push: advertises"
)

// isAdvertise reports whether a request span is a ref advertisement
// that answered.
func isAdvertise(s span) bool {
	return strings.HasSuffix(s.Route, "/info/refs") && s.Status == 200
}

// measureRequests is the share of an action of its request spans that
// match: their time, totals and the storage core's round trips under
// them.
func measureRequests(a actionRun, spans []span, match func(span) bool) (measure, bool) {
	_, reqs := actionTraces(a, spans)
	m := measure{}
	traces := map[string]bool{}
	for _, s := range reqs {
		if match(s) {
			m.Requests++
			m.ServerMs += s.ms()
			m.add(s)
			traces[s.TraceID] = true
		}
	}
	if m.Requests == 0 {
		return m, false
	}
	for _, s := range spans {
		if traces[s.TraceID] && !s.Root && strings.HasPrefix(s.Name, prefixPG) && s.Pool == "refs" {
			m.CorePG++
		}
	}
	return m, true
}

// summarize takes the median of each measure over the runs of each
// action in each pass, leaving out the warm-up run 0, and returns the
// actions in script order. A push also gives rows for its hooks.
func summarize(actions []actionRun, spans []span) []result {
	ix := indexSpans(spans)
	runs := map[[2]string][]measure{}
	steps := map[[2]string][]map[string]step{}
	for _, a := range actions {
		if a.Run == 0 {
			continue
		}
		k := [2]string{a.Action, a.Pass}
		runs[k] = append(runs[k], measureAction(a, spans))
		steps[k] = append(steps[k], measureSteps(a, spans, ix))
		if a.Action == actPush {
			for _, h := range [][2]string{{actPreReceive, spanPreReceive}, {actPostReceive, spanPostReceive}} {
				if m, ok := measureHook(a, spans, h[1]); ok {
					hk := [2]string{h[0], a.Pass}
					runs[hk] = append(runs[hk], m)
				}
			}
			if m, ok := measureRequests(a, spans, isAdvertise); ok {
				ak := [2]string{actAdvertise, a.Pass}
				runs[ak] = append(runs[ak], m)
			}
		}
	}
	var out []result
	for _, name := range reportOrder {
		bk, dk := [2]string{name, passBaseline}, [2]string{name, passDelayed}
		b, d := runs[bk], runs[dk]
		if len(b) == 0 && len(d) == 0 {
			continue
		}
		r := result{Action: name, Baseline: medianMeasure(b), Delayed: medianMeasure(d)}
		for _, sn := range stepOrder {
			sb, sd := medianStep(steps[bk], sn), medianStep(steps[dk], sn)
			if sb != (step{}) || sd != (step{}) {
				r.Steps = append(r.Steps, stepResult{Step: sn, Baseline: sb, Delayed: sd})
			}
		}
		out = append(out, r)
	}
	return out
}

func medianMeasure(ms []measure) measure {
	pick := func(f func(measure) float64) float64 {
		vs := make([]float64, len(ms))
		for i, m := range ms {
			vs[i] = f(m)
		}
		return median(vs)
	}
	return measure{
		Requests: pick(func(m measure) float64 { return m.Requests }),
		ClientMs: pick(func(m measure) float64 { return m.ClientMs }),
		ServerMs: pick(func(m measure) float64 { return m.ServerMs }),
		PG:       pick(func(m measure) float64 { return m.PG }),
		PGMs:     pick(func(m measure) float64 { return m.PGMs }),
		Git:      pick(func(m measure) float64 { return m.Git }),
		Bucket:   pick(func(m measure) float64 { return m.Bucket }),
		BucketMs: pick(func(m measure) float64 { return m.BucketMs }),
		CorePG:   pick(func(m measure) float64 { return m.CorePG }),
	}
}

// medianStep is the median of each of name's fields over the runs, a run
// without the step counting as zero.
func medianStep(runs []map[string]step, name string) step {
	pick := func(f func(step) float64) float64 {
		vs := make([]float64, len(runs))
		for i, r := range runs {
			vs[i] = f(r[name])
		}
		return median(vs)
	}
	return step{
		Count:  pick(func(s step) float64 { return s.Count }),
		Ms:     pick(func(s step) float64 { return s.Ms }),
		PG:     pick(func(s step) float64 { return s.PG }),
		Bucket: pick(func(s step) float64 { return s.Bucket }),
	}
}

func median(vs []float64) float64 {
	if len(vs) == 0 {
		return 0
	}
	s := slices.Clone(vs)
	slices.Sort(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// writeTable prints the results as a Markdown table: each cell is the
// baseline, the delayed pass and the difference.
func writeTable(w io.Writer, results []result) {
	fmt.Fprintln(w, "| Action | Requests | Client ms | Server ms | Postgres round trips | Of them the storage core's | Bucket calls | Git processes | Added ms per Postgres round trip |")
	fmt.Fprintln(w, "|---|---|---|---|---|---|---|---|---|")
	for _, r := range results {
		b, d := r.Baseline, r.Delayed
		perQuery := "-"
		if b.PG > 0 {
			perQuery = strconv.FormatFloat((d.ServerMs-b.ServerMs)/b.PG, 'f', 1, 64)
		}
		fmt.Fprintf(w, "| %s | %s | %s | %s | %s | %s | %s | %s | %s |\n", r.Action, num(b.Requests),
			pair(b.ClientMs, d.ClientMs), pair(b.ServerMs, d.ServerMs),
			pair(b.PG, d.PG), pair(b.CorePG, d.CorePG), pair(b.Bucket, d.Bucket), pair(b.Git, d.Git), perQuery)
	}
}

// writeSteps prints the storage core's steps of each action that has
// any: how often each ran, its time, and the Postgres round trips and
// bucket calls under it.
func writeSteps(w io.Writer, results []result) {
	found := false
	for _, r := range results {
		if len(r.Steps) > 0 {
			found = true
		}
	}
	if !found {
		return
	}
	fmt.Fprintln(w, "| Action | Storage core step | Times | ms | Postgres round trips | Bucket calls |")
	fmt.Fprintln(w, "|---|---|---|---|---|---|")
	for _, r := range results {
		for _, s := range r.Steps {
			b, d := s.Baseline, s.Delayed
			fmt.Fprintf(w, "| %s | %s | %s | %s | %s | %s |\n", r.Action, s.Step,
				pair(b.Count, d.Count), pair(b.Ms, d.Ms), pair(b.PG, d.PG), pair(b.Bucket, d.Bucket))
		}
	}
}

// pair is "baseline → delayed (+difference)".
func pair(b, d float64) string {
	diff := d - b
	sign := "+"
	if diff < 0 {
		sign = "-"
	}
	return fmt.Sprintf("%s → %s (%s%s)", num(b), num(d), sign, num(math.Abs(diff)))
}

// num prints whole numbers and numbers from 100 up without decimals, and
// the rest to one decimal.
func num(v float64) string {
	if v == math.Trunc(v) || math.Abs(v) >= 100 {
		return strconv.FormatFloat(v, 'f', 0, 64)
	}
	return strconv.FormatFloat(v, 'f', 1, 64)
}
