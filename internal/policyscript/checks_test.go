package policyscript

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"go.starlark.net/starlark"
)

func checksInput() Input {
	return Input{ID: "R1", Checks: map[string]CheckResult{
		"triage": {
			State: CheckDone, Outcome: "pass", Labels: []string{"docs-only"},
			Findings: []Finding{
				{Key: "sqli:db/q.go:9f", Severity: "high", Path: "db/q.go", Line: 42, Message: "Query built from input", Detail: "use a parameter"},
				{Key: "nit:a.go", Severity: "low", Message: "Nit", Dismissed: true, DismissedAs: "accepted_risk", DismissedReason: "fine",
					DismissedBy: &Author{Handle: "bob", Agent: true}},
			},
			Summary: "Docs only; one finding", URL: "https://ci.test/1",
		},
		"lint":     {State: CheckRunning},
		"security": {State: CheckError, Summary: "timed out"},
	}}
}

func TestChecksFields(t *testing.T) {
	for _, tt := range []struct{ expr, want string }{
		{`r.checks["triage"].state`, "done"},
		{`r.checks["triage"].outcome`, "pass"},
		{`str(r.checks["triage"].labels)`, `["docs-only"]`},
		{`r.checks["triage"].summary`, "Docs only; one finding"},
		{`r.checks["triage"].url`, "https://ci.test/1"},
		{`type(r.checks["triage"])`, "check_result"},
		{`str(len(r.checks["triage"].findings))`, "2"},
		{`str([(f.key, f.severity, f.path, f.line) for f in r.checks["triage"].findings])`, `[("sqli:db/q.go:9f", "high", "db/q.go", 42), ("nit:a.go", "low", "", 0)]`},
		{`r.checks["triage"].findings[0].message + "|" + r.checks["triage"].findings[0].detail`, "Query built from input|use a parameter"},
		{`str(r.checks["triage"].findings[0].dismissed)`, "False"},
		{`str(r.checks["triage"].findings[0].dismissed_by)`, "None"},
		{`str(r.checks["triage"].findings[1].dismissed)`, "True"},
		{`r.checks["triage"].findings[1].dismissed_reason`, "fine"},
		{`r.checks["triage"].findings[1].dismissed_as`, "accepted_risk"},
		{`r.checks["triage"].findings[1].dismissed_by.handle`, "bob"},
		{`str(r.checks["triage"].findings[1].dismissed_by.agent)`, "True"},
		{`type(r.checks["triage"].findings[0])`, "finding"},
		{`r.checks["lint"].state`, "running"},
		{`r.checks["security"].state + ":" + r.checks["security"].summary`, "error:timed out"},
		// A name with no entry reads as none, with empty fields.
		{`r.checks["e2e"].state`, "none"},
		{`repr(r.checks["e2e"].outcome) + str(r.checks["e2e"].labels) + str(r.checks["e2e"].findings) + repr(r.checks["e2e"].summary) + repr(r.checks["e2e"].url)`, `""[][]""""`},
		{`str(r.checks.get("e2e"))`, "None"},
		{`str(r.checks.get("e2e", 7))`, "7"},
		{`r.checks.get("triage").state`, "done"},
		{`str("triage" in r.checks)`, "True"},
		{`str("e2e" in r.checks)`, "False"},
		{`str("e2e" not in r.checks)`, "True"},
		{`",".join([n for n in r.checks])`, "lint,security,triage"},
		{`str(len(r.checks))`, "3"},
		{`str(r.checks)`, "checks(lint, security, triage)"},
		{`type(r.checks)`, "checks"},
		{`str(dir(r.checks))`, `["get"]`},
	} {
		t.Run(tt.expr, func(t *testing.T) {
			res := mustRun(t, "def review(r):\n    return [warn("+tt.expr+" or \"(empty)\")]\n", checksInput())
			if got := res.Requirements[0].Message; got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
	// No checks at all: every name reads as none, and the mapping is empty.
	res := mustRun(t, "def review(r):\n    return [warn(r.checks[\"x\"].state + str(len(r.checks)) + str(bool(r.checks)))]\n", Input{})
	if got := res.Requirements[0].Message; got != "none0False" {
		t.Errorf("no checks: %q", got)
	}
}

func TestChecksReadOnly(t *testing.T) {
	for _, tt := range []struct{ expr, wantErr string }{
		{`r.checks["triage"] = 1`, "does not support item assignment"},
		{`r.checks["triage"].labels.append("x")`, "frozen"},
		{`r.checks["triage"].findings.clear()`, "frozen"},
		{`r.checks["e2e"].labels.append("x")`, "frozen"},
		{`r.checks[1]`, "checks are named by strings, got int"},
		{`r.checks.get(1)`, "get: checks are named by strings, got int"},
		{`1 in r.checks`, "checks are named by strings, got int"},
		{`r.checks.get()`, "get: got 0 arguments, want at least 1"},
		{`r.checks.keys()`, "checks has no .keys field or method"},
	} {
		t.Run(tt.expr, func(t *testing.T) {
			_, err := run(t, "def review(r):\n    x = 1\n    "+tt.expr+"\n    return None\n", checksInput())
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

// Every read of a result that hasn't finished, none included, of a check
// the script asks for per review makes the verdict provisional on it;
// finished ones don't, and neither do reads of checks it never asks for
// per review, which can never report.
func TestChecksPending(t *testing.T) {
	const ask = "\ndef review(r):\n    return body(r) + [check(n, per = \"review\") for n in (\"e2e\", \"lint\", \"security\", \"triage\", \"x\", \"zeta\")]\n"
	for _, tt := range []struct {
		body string
		want []string
	}{
		{"return []", nil},
		{"r.checks['triage']\n    r.checks['security']\n    return []", nil},
		{"r.checks['lint']\n    r.checks['lint']\n    return []", []string{"lint"}},
		{"r.checks['zeta']\n    r.checks.get('e2e')\n    r.checks['lint']\n    return []", []string{"e2e", "lint", "zeta"}},
		{"return [warn('x')] if 'e2e' in r.checks else []", []string{"e2e"}},
		{"return [warn('x')] if 'triage' in r.checks else []", nil},
		{"return [warn(n) for n in r.checks]", nil}, // names alone read no result
		{"return [warn(r.checks[n].state) for n in r.checks]", []string{"lint"}},
	} {
		t.Run(tt.body, func(t *testing.T) {
			res := mustRun(t, "def body(r):\n    "+tt.body+"\n"+ask, checksInput())
			if !reflect.DeepEqual(res.Pending, tt.want) {
				t.Errorf("Pending = %q, want %q", res.Pending, tt.want)
			}
		})
	}
	// A check the script never asks for, or asks for only per batch, is
	// never pending: no result can answer the read.
	for _, src := range []string{
		"def review(r):\n    r.checks['lint']\n    return []\n",
		"def review(r):\n    r.checks['lint']\n    return [check('lint')]\n",
		"def review(r):\n    r.checks['lint']\n    return [check('other', per = 'review')]\n",
	} {
		if res := mustRun(t, src, checksInput()); res.Pending != nil {
			t.Errorf("%q: Pending = %q, want none", src, res.Pending)
		}
	}
	// A failed run is no verdict, so nothing is pending.
	res, err := run(t, "def review(r):\n    r.checks['lint']\n    return 1\n", checksInput())
	if err == nil || res.Pending != nil {
		t.Errorf("failed run: Pending = %q, err = %v", res.Pending, err)
	}
	// An entry with no state reads as none.
	res = mustRun(t, "def review(r):\n    return [warn(r.checks['x'].state), check('x', per = 'review')]\n", Input{Checks: map[string]CheckResult{"x": {}}})
	if res.Requirements[0].Message != "none" || !reflect.DeepEqual(res.Pending, []string{"x"}) {
		t.Errorf("stateless entry: %s", js(res))
	}
}

// Reading a result charges for the objects it builds, once per name.
func TestChecksCharge(t *testing.T) {
	in := Input{Checks: map[string]CheckResult{"big": {State: CheckDone, Labels: []string{"a", "b"}, Findings: make([]Finding, 50)}}}
	th := &starlark.Thread{}
	c := newChecks(in.Checks, th)
	c.read("big")
	if want := uint64(1 + 2 + findingSteps*50); th.Steps != want {
		t.Errorf("steps = %d, want %d", th.Steps, want)
	}
	c.read("big")
	if want := uint64(1 + 2 + findingSteps*50); th.Steps != want {
		t.Errorf("second read charged again: %d steps", th.Steps)
	}
}

// The result of each readable check is part of the script's input, so a
// new result misses the memo and the verdict follows it.
func TestChecksMemoKey(t *testing.T) {
	resetMemos()
	src := []byte("def review(r):\n    t = r.checks['triage']\n    ask = [check('triage', per = 'review')]\n" +
		"    return ask + [lgtms(1)] if t.state != 'done' or 'docs-only' not in t.labels else ask\n")
	in := Input{ID: "R1"}
	res, err := Run(context.Background(), src, in)
	if err != nil || len(res.Requirements) != 2 || !reflect.DeepEqual(res.Pending, []string{"triage"}) {
		t.Fatalf("before the result: %s, %v", js(res), err)
	}
	in.Checks = map[string]CheckResult{"triage": {State: CheckDone, Outcome: "pass", Labels: []string{"docs-only"}}}
	res, err = Run(context.Background(), src, in)
	if err != nil || len(res.Requirements) != 1 || res.Pending != nil {
		t.Fatalf("after the result: %s, %v", js(res), err)
	}
	dismissed := in
	dismissed.Checks = map[string]CheckResult{"triage": {State: CheckDone, Labels: []string{"docs-only"},
		Findings: []Finding{{Key: "k", Dismissed: true, DismissedBy: &Author{Handle: "a"}}}}}
	k1, _ := resultKey([32]byte{}, in)
	k2, _ := resultKey([32]byte{}, dismissed)
	dismissed.Checks["triage"].Findings[0].DismissedBy.Agent = true
	k3, _ := resultKey([32]byte{}, dismissed)
	if k1 == k2 || k2 == k3 {
		t.Error("a finding or who dismissed it is not in the memo key")
	}
}

// r.checks reads the same through a child process, a dismissal's author
// included.
func TestChecksSubprocess(t *testing.T) {
	sp := testChild(t)
	src := `def review(r):
    t = r.checks["triage"]
    out = [warn("%s %s %s" % (t.state, t.labels, r.checks["e2e"].state)), check("e2e", per = "review")]
    for f in t.findings:
        out.append(warn("%s %s %s" % (f.key, f.dismissed, f.dismissed_by.handle if f.dismissed_by else "-")))
    return out
`
	in := checksInput()
	ev := evalOne(t, sp, src, in)
	want := mustRun(t, src, in)
	if ev.Compile != nil || len(ev.Outcomes) != 1 || ev.Outcomes[0].Err != nil || !reflect.DeepEqual(ev.Outcomes[0].Result, want) {
		t.Fatalf("child = %s; in process = %s", js(ev), js(want))
	}
	if !reflect.DeepEqual(want.Pending, []string{"e2e"}) || want.Requirements[3].Message != "nit:a.go True bob" {
		t.Errorf("result = %s", js(want))
	}
}

// A script can't make the server hold an unbounded list of pending names:
// only checks it asks for can be pending, and those are bounded with its
// requirements; reads of any number of others hold nothing, in the child
// as in this process.
func TestChecksPendingBounded(t *testing.T) {
	src := "def review(r):\n    for i in range(1001):\n        r.checks[\"c%d\" % i]\n    return []\n"
	if res, err := run(t, src, Input{}); err != nil || res.Pending != nil {
		t.Errorf("in process: %q, %v", res.Pending, err)
	}
	ev := evalOne(t, testChild(t), src, Input{})
	if len(ev.Outcomes) != 1 || ev.Outcomes[0].Err != nil || ev.Outcomes[0].Result.Pending != nil {
		t.Errorf("child: %s", js(ev))
	}
	// Long names count as text.
	long := "def review(r):\n    out = []\n    for i in range(900):\n        n = (\"%d\" % i) + \"x\" * 1000\n" +
		"        r.checks[n]\n        out.append(check(n, per = \"review\"))\n    return out\n"
	if _, err := run(t, long, Input{}); err == nil || !strings.Contains(err.Error(), "KiB of text") {
		t.Errorf("long names: %v", err)
	}
	// Pending names are tidied.
	res, err := Run(context.Background(), []byte("def review(r):\n    r.checks[\"a\\x1b[2J\"]\n    return [check(\"a\\x1b[2J\", per = \"review\")]\n"), Input{ID: fmt.Sprint("R", 1)})
	if err != nil || len(res.Pending) != 1 || res.Pending[0] != "a�[2J" {
		t.Errorf("tidied pending = %q, %v", res.Pending, err)
	}
}
