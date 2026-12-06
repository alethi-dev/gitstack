package policy

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// funcsInput is an ApprovalInput for author's R1 whose script funcs read
// change, counting the reads in *reads.
func funcsInput(t *testing.T, f File, change func() (ReviewChange, error), reads *int, state map[string]projection.LGTM) ApprovalInput {
	t.Helper()
	rev := &store.Review{ReviewID: "R1", AuthorULID: "author", BaseBranch: "main", BranchName: "feat"}
	counted := change
	if change != nil {
		counted = func() (ReviewChange, error) {
			*reads++
			return change()
		}
	}
	in := ApprovalInput{Repo: approvalsRepo, Review: rev, LGTMs: state, ResolveUser: resolveTest}
	in = ScriptFuncs(context.Background(), f, rev, counted, nil, resolveTest).Into(in)
	return in
}

func TestScriptFuncs(t *testing.T) {
	writer := &Approver{ULID: "author"}
	touching := func(body string) func() (ReviewChange, error) {
		return func() (ReviewChange, error) {
			rc := ReviewChange{TouchesScript: true}
			if body != "" {
				rc.NewScript = []byte(body)
			}
			return rc, nil
		}
	}
	t.Run("the script sees the change, once", func(t *testing.T) {
		f := fileWith(t, "", "def review(r):\n    if r.touches(\"db/**\"):\n        return [block(\"db\")]\n    return []\n")
		reads := 0
		in := funcsInput(t, f, func() (ReviewChange, error) {
			return ReviewChange{Change: policyscript.Change{Files: []policyscript.File{{Path: "db/q.sql", Status: policyscript.StatusAdded}}}}, nil
		}, &reads, nil)
		st, err := EvaluateApprovals(f, in, writer)
		if err != nil || st.Code != CodePolicyBlocked || st.Summary() != "db" {
			t.Fatalf("status = %+v, %v; want policy_blocked db", st, err)
		}
		if _, err := in.Script(); err != nil || reads != 1 {
			t.Errorf("second Script() = %v after %d reads; want the memoized result after 1", err, reads)
		}
	})
	// The signed() file is owner-controlled; whether the review changes it
	// comes from the change facts the script ran on, never from a changed
	// files list the surface may not have read (the land plan lists none
	// beside a script; the review page reads an unlisted one as unknown).
	for _, tt := range []struct {
		name    string
		file    policyscript.File
		listing func() ([]string, error)
		code    string
	}{
		{name: "editing the signed() file at the land gate", file: policyscript.File{Path: "CLA.md", Status: policyscript.StatusModified},
			listing: func() ([]string, error) { return nil, nil }, code: CodeOwnersApproval},
		{name: "renaming the signed() file away", file: policyscript.File{Path: "OLD.md", OldPath: "CLA.md", Status: policyscript.StatusRenamed},
			listing: func() ([]string, error) { return nil, nil }, code: CodeOwnersApproval},
		{name: "another file on the review page", file: policyscript.File{Path: "main.go", Status: policyscript.StatusModified},
			listing: func() ([]string, error) { return nil, errors.New("changed files not listed") }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := fileWith(t, "", scriptOf(`lgtms(1), signed("CLA.md")`))
			in := funcsInput(t, f, func() (ReviewChange, error) {
				return ReviewChange{Change: policyscript.Change{Files: []policyscript.File{tt.file}}}, nil
			}, new(int), lgtms("w1"))
			in.ChangedFiles = tt.listing
			st, err := EvaluateApprovals(f, in, writer)
			if err != nil || st.Code != tt.code || st.OwnerLGTMNeeded != (tt.code != "") {
				t.Fatalf("status = %+v, %v; want code %q", st, err, tt.code)
			}
		})
	}
	t.Run("a read error is policy_unavailable", func(t *testing.T) {
		f := fileWith(t, "", scriptOf("lgtms(1)"))
		reads := 0
		in := funcsInput(t, f, func() (ReviewChange, error) { return ReviewChange{}, errors.New("git died") }, &reads, nil)
		st, err := EvaluateApprovals(f, in, writer)
		if err != nil || st.Code != CodePolicyUnavailable {
			t.Fatalf("status = %+v, %v; want policy_unavailable", st, err)
		}
		if _, err := in.Script(); !errors.Is(err, ErrChangeUnavailable) {
			t.Errorf("Script() err = %v; want ErrChangeUnavailable", err)
		}
	})
	t.Run("no change func under a script is policy_unavailable", func(t *testing.T) {
		f := fileWith(t, "", scriptOf("lgtms(1)"))
		in := funcsInput(t, f, nil, new(int), nil)
		if st, _ := EvaluateApprovals(f, in, writer); st.Code != CodePolicyUnavailable {
			t.Fatalf("code = %q; want policy_unavailable", st.Code)
		}
	})
	t.Run("no script and nothing to read: no funcs", func(t *testing.T) {
		in := funcsInput(t, DefaultFile(), nil, new(int), nil)
		if in.Script != nil || in.NewScript != nil {
			t.Fatal("funcs built for a review with nothing to run")
		}
	})
	t.Run("a review adding a broken policy.star blocks itself", func(t *testing.T) {
		in := funcsInput(t, DefaultFile(), touching("def review(r):\n    return [lgtms(\n"), new(int), lgtms("owner"))
		st, err := EvaluateApprovals(DefaultFile(), in, writer)
		if err != nil || st.Code != CodePolicyBlocked || len(st.Unmet) != 1 || st.Unmet[0].Requirement != nil {
			t.Fatalf("status = %+v, %v; want the self-check's policy_blocked", st, err)
		}
		if got := st.RequiredAction(); got != "fix the review's "+policyscript.Path {
			t.Errorf("required action = %q", got)
		}
	})
	t.Run("a review adding a good policy.star passes the self-check", func(t *testing.T) {
		in := funcsInput(t, DefaultFile(), touching(scriptOf("lgtms(1)")), new(int), lgtms("owner"))
		if st, err := EvaluateApprovals(DefaultFile(), in, writer); err != nil || st.Code != "" {
			t.Fatalf("status = %+v, %v; want approved", st, err)
		}
	})
	t.Run("a review deleting policy.star has no new script", func(t *testing.T) {
		in := funcsInput(t, DefaultFile(), touching(""), new(int), nil)
		if _, has, err := in.NewScript(); has || err != nil {
			t.Fatalf("NewScript() has = %v, err = %v; want none", has, err)
		}
	})
	t.Run("a read error under the self-check is policy_unavailable", func(t *testing.T) {
		in := funcsInput(t, DefaultFile(), func() (ReviewChange, error) { return ReviewChange{}, errors.New("git died") }, new(int), nil)
		if st, _ := EvaluateApprovals(DefaultFile(), in, writer); st.Code != CodePolicyUnavailable {
			t.Fatalf("code = %q; want policy_unavailable", st.Code)
		}
	})
}

func TestScriptChecks(t *testing.T) {
	for _, tt := range []struct {
		name, toml string
		script     bool
		required   []string
		want       []string
		enabled    bool
		dispatch   string
	}{
		{name: "no script keeps [checks]", toml: "[checks]\nrequired = [\"a\"]\nenabled = true\n", required: []string{"x"}, want: []string{"a"}, enabled: true},
		{name: "script asks for none", script: true},
		{name: "script asks for some", script: true, required: []string{"b", "a", "b"}, want: []string{"a", "b"}, enabled: true},
		{name: "enabled = false wins", toml: "[checks]\nenabled = false\n", script: true, required: []string{"a"}, want: []string{"a"}},
		{name: "enabled = true with none fails closed", toml: "[checks]\nenabled = true\n", script: true, enabled: true},
		{name: "dispatch is kept", toml: "[checks]\ndispatch = \"ci.yml\"\n", script: true, required: []string{"a"}, want: []string{"a"}, enabled: true, dispatch: "ci.yml"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bodies := map[string][]byte{}
			if tt.toml != "" {
				bodies[PolicyPath] = []byte(tt.toml)
			}
			if tt.script {
				bodies[policyscript.Path] = []byte(scriptOf(""))
			}
			f, err := FileFromConfig(bodies, unlinkedRepo)
			if err != nil || f.Invalid != nil {
				t.Fatalf("FileFromConfig: %v, %v", err, f.Invalid)
			}
			p := f.ScriptChecks(tt.required)
			if p.Enabled != tt.enabled || !reflect.DeepEqual(p.Required, tt.want) || p.Dispatch != tt.dispatch {
				t.Errorf("ScriptChecks(%v) = %+v; want enabled %v, required %v, dispatch %q", tt.required, p, tt.enabled, tt.want, tt.dispatch)
			}
		})
	}
}

// A change handed over without its diffs (Full set) runs the script on
// the whole change, read once, only when the result is not memoized by the
// change's Key; a memoized result costs no read, and a failed read is
// policy_unavailable, never a broken script.
func TestScriptFuncsReadsTheFullChangeOnAMiss(t *testing.T) {
	f := File{Script: []byte("def review(r):\n    return [warn(l) for f in r.files for l in f.diff().added_lines]\n")}
	rev := &store.Review{ReviewID: "R1", AuthorULID: "author", BaseBranch: "main", BranchName: "feat"}
	key := "full-change-" + t.Name()
	light := policyscript.Change{Key: key, Files: []policyscript.File{{Path: "a", Status: policyscript.StatusAdded}}}
	whole := light
	whole.Diffs = map[string]policyscript.Diff{"a": {Added: []string{"hello"}}}
	fulls := 0
	var fullErr error
	run := func() (policyscript.Result, error) {
		change := func() (ReviewChange, error) {
			return ReviewChange{Change: light, Full: func() (policyscript.Change, error) { fulls++; return whole, fullErr }}, nil
		}
		fns := ScriptFuncs(context.Background(), f, rev, change, nil, resolveTest)
		res, err := fns.Script()
		if again, err2 := fns.Script(); !reflect.DeepEqual(again, res) || !errors.Is(err2, err) {
			t.Errorf("second call = %v, %v; want the first", again, err2)
		}
		return res, err
	}
	fullErr = errors.New("git gone")
	if _, err := run(); !errors.Is(err, ErrChangeUnavailable) || fulls != 1 {
		t.Fatalf("failed full read: err %v after %d reads; want ErrChangeUnavailable after 1", err, fulls)
	}
	fullErr, fulls = nil, 0
	res, err := run()
	if err != nil || len(res.Requirements) != 1 || res.Requirements[0].Message != "hello" || fulls != 1 {
		t.Fatalf("miss = %v, %v after %d reads; want the warning from the diff after 1", res, err, fulls)
	}
	fulls = 0
	if again, err := run(); err != nil || !reflect.DeepEqual(again, res) || fulls != 0 {
		t.Errorf("hit = %v, %v after %d reads; want the memoized result after none", again, err, fulls)
	}
}

// countingEvaluator runs scripts in process, counting evaluations and
// their inputs.
type countingEvaluator struct{ calls, inputs int }

func (c *countingEvaluator) Evaluate(ctx context.Context, src []byte, ins []policyscript.Input) (policyscript.Evaluation, error) {
	c.calls++
	c.inputs += len(ins)
	p, err := policyscript.Compile(src)
	if err != nil {
		return policyscript.Evaluation{Compile: err}, nil
	}
	ev := policyscript.Evaluation{}
	for _, in := range ins {
		res, err := p.Run(ctx, in)
		ev.Outcomes = append(ev.Outcomes, policyscript.Outcome{Result: res, Err: err})
	}
	return ev, nil
}

// PrimeScripts evaluates the reviews not memoized in one batch, reading a
// change handed over without its diffs whole; their Script funcs then
// find the results memoized.
func TestPrimeScripts(t *testing.T) {
	c := &countingEvaluator{}
	useEvaluator(t, c)
	f := fileWith(t, "", "def review(r):\n    return [warn(r.id + \":\" + \",\".join([l for d in r.files for l in d.diff().added_lines]))]\n# prime\n")
	compiles := c.calls
	var fns []ScriptFns
	fulls := 0
	for i, id := range []string{"R1", "R2", "R3"} {
		rev := &store.Review{ReviewID: id, AuthorULID: "author", BaseBranch: "main", BranchName: "feat"}
		files := []policyscript.File{{Path: "a.go", Status: policyscript.StatusModified, Added: 1}}
		key := "prime-" + id
		change := func() (ReviewChange, error) {
			rc := ReviewChange{Change: policyscript.Change{Key: key, Files: files}}
			rc.Full = func() (policyscript.Change, error) {
				fulls++
				return policyscript.Change{Key: key, Files: files, Diffs: map[string]policyscript.Diff{"a.go": {Added: []string{id + "-line"}}}}, nil
			}
			return rc, nil
		}
		if i == 2 {
			// A review whose change can't be read is left to its Script.
			change = func() (ReviewChange, error) { return ReviewChange{}, errors.New("git down") }
		}
		fns = append(fns, ScriptFuncs(context.Background(), f, rev, change, nil, resolveTest))
	}
	PrimeScripts(context.Background(), f, fns)
	if c.calls != compiles+1 || c.inputs != 2 || fulls != 2 {
		t.Fatalf("prime: %d calls (%d before), %d inputs, %d full reads", c.calls, compiles, c.inputs, fulls)
	}
	for i, want := range []string{"R1:R1-line", "R2:R2-line"} {
		res, err := fns[i].Script()
		if err != nil || len(res.Requirements) != 1 || res.Requirements[0].Message != want {
			t.Errorf("Script %d = %+v, %v; want %q", i, res, err, want)
		}
	}
	if _, err := fns[2].Script(); !errors.Is(err, ErrChangeUnavailable) {
		t.Errorf("unreadable change = %v", err)
	}
	if c.calls != compiles+1 || fulls != 2 {
		t.Errorf("after the Scripts: %d calls, %d full reads", c.calls, fulls)
	}
	// Primed again: everything is memoized, nothing runs.
	PrimeScripts(context.Background(), f, fns)
	if c.calls != compiles+1 {
		t.Errorf("second prime ran %d evaluations", c.calls-compiles-1)
	}
}
