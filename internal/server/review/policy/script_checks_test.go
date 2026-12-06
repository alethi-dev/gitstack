package policy

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The judge reads r.checks (docs/design/2026-12-05-policy-star-checks.md,
// decisions 9, 10 and 12): a result that has not arrived makes the
// verdict provisional, and its arrival settles it through the memo once;
// always(r)'s floor is never provisional.
func TestScriptFuncsReadChecks(t *testing.T) {
	const src = `
def always(r):
    return [lgtms(1, reason = "floor")]

def review(r):
    reqs = [check("triage", per = "review", labels = ["docs-only"])]
    t = r.checks["triage"]
    if t.state == "done" and "docs-only" in t.labels:
        return reqs
    reqs.append(block("needs a full review"))
    return reqs
`
	f := fileWith(t, "", src)
	rev := &store.Review{ReviewID: "R1", AuthorULID: "author", BaseBranch: "main", BranchName: "feat",
		Patchsets: []store.Patchset{{Num: 1, TipSHA: "tip1"}}}
	change := func() (ReviewChange, error) {
		return ReviewChange{Change: policyscript.Change{Key: "R1-change", Files: []policyscript.File{{Path: "README.md", Status: policyscript.StatusModified}}}}, nil
	}
	run := func(cs map[string]policyscript.CheckResult, reads *int) (policyscript.Result, ApprovalStatus) {
		t.Helper()
		reader := func(func() CheckPins) (map[string]policyscript.CheckResult, error) {
			*reads++
			return cs, nil
		}
		fns := ScriptFuncs(context.Background(), f, rev, change, nil, resolveTest, reader)
		res, err := fns.Script()
		if err != nil {
			t.Fatal(err)
		}
		st, err := EvaluateApprovals(f, fns.Into(ApprovalInput{Repo: approvalsRepo, Review: rev, ResolveUser: resolveTest}), nil)
		if err != nil {
			t.Fatal(err)
		}
		return res, st
	}
	reads := 0
	res, st := run(map[string]policyscript.CheckResult{"triage": {State: policyscript.CheckRunning}}, &reads)
	if len(res.Pending) != 1 || res.Pending[0] != "triage" || st.Code != CodePolicyBlocked {
		t.Fatalf("running triage: pending %v, code %q; want provisional and blocked", res.Pending, st.Code)
	}
	if reads != 1 {
		t.Fatalf("checks read %d times; want once", reads)
	}
	var always *Need
	for _, n := range st.Needs() {
		if n.Always {
			always = &n
		}
	}
	if always == nil {
		t.Fatalf("needs %+v; want the floor's LGTM marked always", st.Needs())
	}

	// The result arrives: a new input, so the script runs again and the
	// verdict settles.
	res, st = run(map[string]policyscript.CheckResult{"triage": {State: policyscript.CheckDone, Outcome: "pass", Labels: []string{"docs-only"}}}, &reads)
	if len(res.Pending) != 0 || st.Code == CodePolicyBlocked {
		t.Fatalf("done triage: pending %v, code %q; want settled and not blocked", res.Pending, st.Code)
	}
	for _, n := range st.Needs() {
		if n.Name == "Needs an LGTM" && !n.Always {
			t.Fatalf("floor need %+v lost its always mark", n)
		}
	}

	t.Run("a read error is policy_unavailable", func(t *testing.T) {
		fns := ScriptFuncs(context.Background(), f, rev, change, nil, resolveTest, func(func() CheckPins) (map[string]policyscript.CheckResult, error) {
			return nil, errors.New("db down")
		})
		if _, err := fns.Script(); !errors.Is(err, ErrChangeUnavailable) {
			t.Fatalf("Script() = %v; want ErrChangeUnavailable", err)
		}
	})
}

// The reader is handed the builders the base branch's policy.star names
// for its per-review checks, learned with no r.checks, so a builder a
// review's own policy.star names never feeds r.checks; with no base
// script there is nothing to pin.
func TestScriptFuncsPinChecksToTheBaseScript(t *testing.T) {
	const src = `
def review(r):
    reqs = [check("triage", by = "triage-bot", per = "review", labels = ["docs-only"]), check("build")]
    if r.checks["triage"].state == "done":
        reqs.append(check("security", by = "late", per = "review"))
        r.checks["security"]
    else:
        reqs.extend([check("security", by = "sec", per = "review"), check("security", by = "sec2", per = "review")])
    return reqs
`
	f := fileWith(t, "", src)
	rev := &store.Review{ReviewID: "R1", AuthorULID: "author", BaseBranch: "main", BranchName: "feat",
		Patchsets: []store.Patchset{{Num: 1, TipSHA: "tip1"}}}
	change := func() (ReviewChange, error) {
		return ReviewChange{Change: policyscript.Change{Key: "R1-pins", Files: []policyscript.File{{Path: "README.md", Status: policyscript.StatusModified}}}}, nil
	}
	var calls []CheckPins
	fns := ScriptFuncs(context.Background(), f, rev, change, nil, resolveTest, func(pins func() CheckPins) (map[string]policyscript.CheckResult, error) {
		calls = append(calls, pins())
		return map[string]policyscript.CheckResult{"triage": {State: policyscript.CheckDone, Outcome: "pass"},
			"security": {State: policyscript.CheckRunning}}, nil
	})
	res, err := fns.Script()
	if err != nil {
		t.Fatal(err)
	}
	want := CheckPins{"triage": {"triage-bot"}, "security": {"sec", "sec2"}}
	// The run, triage done, asks "late" for security, which the pins
	// lacked: r.checks is read again with it, and the script runs once
	// more, pending on security.
	again := CheckPins{"triage": {"triage-bot"}, "security": {"sec", "sec2", "late"}}
	if len(calls) != 2 || fmt.Sprint(calls[0]) != fmt.Sprint(want) || fmt.Sprint(calls[1]) != fmt.Sprint(again) {
		t.Fatalf("pins = %v, want %v then %v (the batch check is not pinned)", calls, want, again)
	}
	if fmt.Sprint(res.Pending) != "[security]" {
		t.Fatalf("pending = %v, want [security]", res.Pending)
	}
	if p := fns.Pins(); fmt.Sprint(p) != fmt.Sprint(want) {
		t.Fatalf("fns.Pins() = %v, want %v", p, want)
	}

	none := File{}
	fns = ScriptFuncs(context.Background(), none, rev, change, nil, resolveTest, func(pins func() CheckPins) (map[string]policyscript.CheckResult, error) {
		calls = append(calls, pins())
		return nil, nil
	})
	if p := fns.Pins(); len(p) != 0 {
		t.Fatalf("no base script pinned %v", p)
	}
}
