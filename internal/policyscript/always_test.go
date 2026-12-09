package policyscript

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// The script at the top of docs/design/2026-12-05-policy-star-checks.md,
// without push(p).
const checksDesignExample = `OWNERS_BYPASS = False

def always(r):
    reqs = [check("lint")]
    if r.touches("internal/auth/**", "**/migrations/**"):
        reqs.append(lgtms(1, by = HUMANS, reason = "auth or schema"))
    return reqs

def review(r):
    reqs = [check("triage", by = "triage-bot", per = "review", labels = ["docs-only"])]
    t = r.checks["triage"]
    if t.state == "done" and "docs-only" in t.labels:
        return reqs
    reqs.append(lgtms(1))
    reqs.append(check("build-and-test"))
    for f in t.findings:
        if f.severity == "high" and not f.dismissed:
            reqs.append(block(f.message, path = f.path, detail = f.detail))
    return reqs
`

func TestChecksDesignExample(t *testing.T) {
	triage := Requirement{Kind: KindCheck, Name: "triage", Builder: "triage-bot", Per: PerReview, Labels: []string{"docs-only"}}
	lint := Requirement{Kind: KindCheck, Name: "lint", Always: true}
	for _, tt := range []struct {
		name        string
		in          Input
		want        []Requirement
		wantPending []string
	}{
		{
			name:        "before triage",
			in:          Input{Change: Change{Files: []File{{Path: "internal/auth/x.go", Status: StatusModified}}}},
			want:        []Requirement{lint, {Kind: KindLGTMs, N: 1, By: humans, Reason: "auth or schema", Always: true}, triage, {Kind: KindLGTMs, N: 1, By: writers}, {Kind: KindCheck, Name: "build-and-test"}},
			wantPending: []string{"triage"},
		},
		{
			name: "docs only",
			in:   Input{Checks: map[string]CheckResult{"triage": {State: CheckDone, Outcome: "pass", Labels: []string{"docs-only"}}}},
			want: []Requirement{lint, triage},
		},
		{
			name: "a finding",
			in: Input{Checks: map[string]CheckResult{"triage": {State: CheckDone, Outcome: "fail", Findings: []Finding{
				{Key: "a", Severity: "high", Path: "db/q.go", Message: "SQL injection", Detail: "use a parameter"},
				{Key: "b", Severity: "high", Message: "dismissed", Dismissed: true},
				{Key: "c", Severity: "low", Message: "nit"},
			}}}},
			want: []Requirement{lint, triage, {Kind: KindLGTMs, N: 1, By: writers}, {Kind: KindCheck, Name: "build-and-test"},
				{Kind: KindBlock, Message: "SQL injection", Path: "db/q.go", Detail: "use a parameter"}},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			res := mustRun(t, checksDesignExample, tt.in)
			if !reflect.DeepEqual(res.Requirements, tt.want) {
				t.Errorf("requirements:\n got %s\nwant %s", js(res.Requirements), js(tt.want))
			}
			if !reflect.DeepEqual(res.Pending, tt.wantPending) {
				t.Errorf("pending = %q, want %q", res.Pending, tt.wantPending)
			}
			if res.OwnersBypass == nil || *res.OwnersBypass {
				t.Errorf("OwnersBypass = %v, want false", res.OwnersBypass)
			}
		})
	}
}

func TestAlways(t *testing.T) {
	// always(r) alone is a whole script.
	res := mustRun(t, "def always(r):\n    return [lgtms(1)]\n", Input{})
	if want := []Requirement{{Kind: KindLGTMs, N: 1, By: writers, Always: true}}; !reflect.DeepEqual(res.Requirements, want) {
		t.Errorf("always alone: %s", js(res.Requirements))
	}
	// It reads the review as review(r) does, and prints in order.
	src := "print('top')\ndef always(r):\n    print('always', r.id)\n    return [warn(str(r.touches('a/*.go')))]\ndef review(r):\n    print('review', r.id)\n    return None\n"
	res = mustRun(t, src, sampleInput())
	if res.Requirements[0].Message != "True" || !res.Requirements[0].Always || len(res.Requirements) != 1 {
		t.Errorf("always fields: %s", js(res))
	}
	if want := []string{"top", "always R12", "review R12"}; !reflect.DeepEqual(res.Prints, want) {
		t.Errorf("prints = %q, want %q", res.Prints, want)
	}
	// None and an empty list are no requirements.
	if res := mustRun(t, "def always(r):\n    pass\ndef review(r):\n    return []\n", Input{}); res.Requirements != nil {
		t.Errorf("empty: %s", js(res))
	}
	// One step budget covers both: always(r) can't hand review(r) a fresh
	// one.
	half := "def always(r):\n    for i in range(600000):\n        pass\ndef review(r):\n    for i in range(600000):\n        pass\n"
	if _, err := run(t, half, Input{}); err == nil || !strings.Contains(err.Error(), "step budget exhausted") {
		t.Errorf("shared budget: %v", err)
	}
	if _, err := run(t, "def review(r):\n    for i in range(600000):\n        pass\n", Input{}); err != nil {
		t.Fatalf("half the loop alone: %v", err)
	}
}

func TestAlwaysErrors(t *testing.T) {
	for _, tt := range []struct{ name, src, want string }{
		{"r.checks", "X = 1\ndef always(r):\n    return [warn(r.checks['x'].state)]\ndef review(r):\n    return []\n",
			Path + ":3:19: r.checks is not available in always(r)"},
		{"bad return", "def review(r):\n    return []\ndef always(r):\n    return 1\n",
			Path + ":3:1: always(r) must return a list of requirements or None, got int"},
		{"bad item", "def always(r):\n    return [OWNERS]\n", Path + ":1:1: always(r) returned group at index 0, want a requirement"},
		{"on_fail in always", "def always(r):\n    return [check('e2e', on_fail = 'revert')]\n",
			Path + `:1:1: always(r) returned check("e2e", on_fail = "revert") at index 0; on_fail is only for checks push(p) returns`},
		{"on_fail in review", "def always(r):\n    return []\n\ndef review(r):\n    return [lgtms(1), check('e2e', on_fail = 'revert')]\n",
			Path + `:4:1: review(r) returned check("e2e", on_fail = "revert") at index 1; on_fail is only for checks push(p) returns`},
		{"always fails first", "def always(r):\n    fail('floor')\ndef review(r):\n    fail('review')\n", Path + ":2:9: fail: floor"},
		{"total over the limit", "def always(r):\n    return [warn('a') for i in range(600)]\ndef review(r):\n    return [warn('b') for i in range(401)]\n",
			"always(r) and review(r) returned 1001 requirements, over the limit of 1000"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := run(t, tt.src, Input{})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			// The same through a child process.
			ev := evalOne(t, testChild(t), tt.src, Input{})
			if ev.Compile != nil || len(ev.Outcomes) != 1 || ev.Outcomes[0].Err == nil || !strings.Contains(ev.Outcomes[0].Err.Error(), tt.want) {
				t.Errorf("child: %s", js(ev))
			}
		})
	}
	for _, tt := range []struct{ name, src, want string }{
		{"neither", "def push(p):\n    return []\n", Path + ": review(r) is not defined"},
		{"always not a function", "always = [1]\ndef review(r):\n    pass\n", Path + ": always must be a function, got list"},
		{"always arity", "def always():\n    pass\n", Path + ":1:1: always must take one parameter, always(r)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Compile([]byte(tt.src)); err == nil || err.Error() != tt.want {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestOwnersBypass(t *testing.T) {
	for _, tt := range []struct {
		src  string
		want *bool
	}{
		{"def review(r):\n    pass\n", nil},
		{"OWNERS_BYPASS = True\ndef review(r):\n    pass\n", new(true)},
		{"OWNERS_BYPASS = False\ndef always(r):\n    pass\n", new(false)},
		{"_X = 1\nOWNERS_BYPASS = _X == 2\ndef review(r):\n    pass\n", new(false)},
	} {
		t.Run(tt.src, func(t *testing.T) {
			res := mustRun(t, tt.src, Input{})
			if !reflect.DeepEqual(res.OwnersBypass, tt.want) {
				t.Errorf("in process: OwnersBypass = %v, want %v", ptr(res.OwnersBypass), ptr(tt.want))
			}
			// A child sends false as false, not as unset.
			ev := evalOne(t, testChild(t), tt.src, Input{})
			if ev.Compile != nil || !reflect.DeepEqual(ev.Outcomes[0].Result.OwnersBypass, tt.want) {
				t.Errorf("child: OwnersBypass = %v, want %v", ptr(ev.Outcomes[0].Result.OwnersBypass), ptr(tt.want))
			}
		})
	}
	// A memoized result can't be changed through a copy handed out.
	resetMemos()
	src := []byte("OWNERS_BYPASS = True\ndef review(r):\n    pass\n")
	res, err := Run(context.Background(), src, Input{ID: "R1"})
	if err != nil {
		t.Fatal(err)
	}
	*res.OwnersBypass = false
	if again, _ := Run(context.Background(), src, Input{ID: "R1"}); !*again.OwnersBypass {
		t.Error("the memo's OwnersBypass changed through a copy")
	}
	for _, tt := range []struct{ src, want string }{
		{"OWNERS_BYPASS = 1\ndef review(r):\n    pass\n", Path + ":1:1: OWNERS_BYPASS must be True or False, got int"},
		{"def review(r):\n    pass\n\nOWNERS_BYPASS = \"no\"\n", Path + ":4:1: OWNERS_BYPASS must be True or False, got string"},
		{"OWNERS_BYPASS = None\ndef review(r):\n    pass\n", Path + ":1:1: OWNERS_BYPASS must be True or False, got NoneType"},
	} {
		_, err := Compile([]byte(tt.src))
		var e *Error
		if !errors.As(err, &e) || err.Error() != tt.want {
			t.Errorf("Compile(%q) = %v, want %s", tt.src, err, tt.want)
		}
	}
}

func TestAgentsBypass(t *testing.T) {
	for _, tt := range []struct {
		src  string
		want *bool
	}{
		{"def review(r):\n    pass\n", nil},
		{"AGENTS_BYPASS = True\ndef review(r):\n    pass\n", new(true)},
		{"AGENTS_BYPASS = False\ndef always(r):\n    pass\n", new(false)},
		{"OWNERS_BYPASS = True\nAGENTS_BYPASS = False\ndef review(r):\n    pass\n", new(false)},
	} {
		t.Run(tt.src, func(t *testing.T) {
			res := mustRun(t, tt.src, Input{})
			if !reflect.DeepEqual(res.AgentsBypass, tt.want) {
				t.Errorf("in process: AgentsBypass = %v, want %v", ptr(res.AgentsBypass), ptr(tt.want))
			}
			// A child sends false as false, not as unset, and keeps the
			// two constants apart.
			ev := evalOne(t, testChild(t), tt.src, Input{})
			if ev.Compile != nil || !reflect.DeepEqual(ev.Outcomes[0].Result.AgentsBypass, tt.want) {
				t.Errorf("child: AgentsBypass = %v, want %v", ptr(ev.Outcomes[0].Result.AgentsBypass), ptr(tt.want))
			}
			if !reflect.DeepEqual(ev.Outcomes[0].Result.OwnersBypass, res.OwnersBypass) {
				t.Errorf("child: OwnersBypass = %v, want %v", ptr(ev.Outcomes[0].Result.OwnersBypass), ptr(res.OwnersBypass))
			}
		})
	}
	// A memoized result can't be changed through a copy handed out.
	resetMemos()
	src := []byte("AGENTS_BYPASS = True\ndef review(r):\n    pass\n")
	res, err := Run(context.Background(), src, Input{ID: "R1"})
	if err != nil {
		t.Fatal(err)
	}
	*res.AgentsBypass = false
	if again, _ := Run(context.Background(), src, Input{ID: "R1"}); !*again.AgentsBypass {
		t.Error("the memo's AgentsBypass changed through a copy")
	}
	for _, tt := range []struct{ src, want string }{
		{"AGENTS_BYPASS = 0\ndef review(r):\n    pass\n", Path + ":1:1: AGENTS_BYPASS must be True or False, got int"},
		{"AGENTS_BYPASS = None\ndef review(r):\n    pass\n", Path + ":1:1: AGENTS_BYPASS must be True or False, got NoneType"},
	} {
		_, err := Compile([]byte(tt.src))
		var e *Error
		if !errors.As(err, &e) || err.Error() != tt.want {
			t.Errorf("Compile(%q) = %v, want %s", tt.src, err, tt.want)
		}
	}
}

func ptr(b *bool) string {
	if b == nil {
		return "nil"
	}
	return fmt.Sprint(*b)
}
