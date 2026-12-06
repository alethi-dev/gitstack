package policy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// scriptOf is a policy.star whose review(r) returns reqs, a Starlark list
// body: `lgtms(1), block("no")`.
func scriptOf(reqs string) string {
	return "def review(r):\n    return [" + reqs + "]\n"
}

// fileWith is the policy of unlinkedRepo with policy.toml body toml ("" for
// none) and policy.star script.
func fileWith(t *testing.T, toml, script string) File {
	t.Helper()
	bodies := map[string][]byte{policyscript.Path: []byte(script)}
	if toml != "" {
		bodies[PolicyPath] = []byte(toml)
	}
	f, err := FileFromConfig(bodies, unlinkedRepo)
	if err != nil {
		t.Fatalf("FileFromConfig: %v", err)
	}
	return f
}

func TestFileFromConfigScript(t *testing.T) {
	const good = "def review(r):\n    return [lgtms(1)]\n"
	for _, tt := range []struct {
		name    string
		toml    string
		checks  string
		script  string
		invalid []string // substrings of f.Invalid; none: valid
	}{
		{name: "script alone", script: good},
		{name: "script over the size cap", script: good + strings.Repeat("#", MaxConfigBytes), invalid: []string{policyscript.Path + ": the file is over the limit of 256 KiB"}},
		{name: "policy.toml over the size cap", toml: "# " + strings.Repeat("x", MaxConfigBytes), invalid: []string{PolicyPath + ": the file is over the limit of 256 KiB"}},
		{name: "syntax error names its place", script: "def review(r):\n    return [lgtms(1)\n", invalid: []string{policyscript.Path + ":3:"}},
		{name: "top-level runtime error names its place", script: "X = 1 // 0\ndef review(r):\n    return []\n", invalid: []string{policyscript.Path + ":1:", "division by zero"}},
		{name: "no review function", script: "X = 1\n", invalid: []string{"review(r) is not defined"}},
		{name: "min_lgtms beside it", toml: "[approvals]\nmin_lgtms = 1\n", script: good,
			invalid: []string{PolicyPath + ": approvals.min_lgtms is set beside " + policyscript.Path, "move it into policy.star"}},
		{name: "path rules beside it", toml: "[[approvals.rules]]\npaths = [\"src/**\"]\nmin_lgtms = 2\n", script: good,
			invalid: []string{"approvals.rules is set beside", "move it into policy.star"}},
		{name: "require_requested_reviewers beside it", toml: "[approvals]\nrequire_requested_reviewers = false\n", script: good,
			invalid: []string{"approvals.require_requested_reviewers is set beside"}},
		{name: "cla beside it", toml: "cla = \"CLA.md\"\n", script: good, invalid: []string{"cla is set beside"}},
		{name: "required checks beside it", toml: "[checks]\nrequired = [\"build\"]\n", script: good, invalid: []string{"checks.required is set beside"}},
		{name: "every conflict named", toml: "cla = \"CLA.md\"\n[approvals]\nmin_lgtms = 1\nrequire_requested_reviewers = true\n", script: good,
			invalid: []string{"approvals.min_lgtms, approvals.require_requested_reviewers, cla are set beside", "move them into policy.star"}},
		{name: "checks.toml beside it", checks: "required = [\"build\"]\n", script: good,
			invalid: []string{checkpolicy.ConfigPath + ": exists beside " + policyscript.Path, "check(...)"}},
		{name: "an invalid policy.toml is reported first", toml: "[approvals]\nmin_lgtm = 1\n", script: "def broken(\n",
			invalid: []string{"unknown key approvals.min_lgtm"}},
		{name: "non-rule settings stay", script: good, toml: `[approvals]
owners_bypass = false
[checks]
enabled = true
dispatch = "ci.yml"
[prune]
keep = ["release/*"]
[mirror]
github_managed = ["gh-pages"]
pull_requests = "close"
[ci]
branches = ["ci/*"]
[landing]
on_red = "notify"
[issues]
require_fixes = true
[vouch]
require = ["issues"]
`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bodies := map[string][]byte{policyscript.Path: []byte(tt.script)}
			if tt.toml != "" {
				bodies[PolicyPath] = []byte(tt.toml)
			}
			if tt.checks != "" {
				bodies[checkpolicy.ConfigPath] = []byte(tt.checks)
			}
			f, err := FileFromConfig(bodies, unlinkedRepo)
			if err != nil {
				t.Fatalf("FileFromConfig: %v", err)
			}
			if string(f.Script) != tt.script {
				t.Errorf("Script = %q, want the policy.star body", f.Script)
			}
			if len(tt.invalid) == 0 {
				if f.Invalid != nil {
					t.Fatalf("Invalid = %v, want a valid policy", f.Invalid)
				}
				return
			}
			if f.Invalid == nil {
				t.Fatalf("Invalid = nil, want %q", tt.invalid)
			}
			for _, want := range tt.invalid {
				if !strings.Contains(f.Invalid.Error(), want) {
					t.Errorf("Invalid = %q, want it to contain %q", f.Invalid, want)
				}
			}
			if f.OnRed != OnRedNotify || f.Approvals != DefaultApprovals() {
				t.Errorf("an invalid policy keeps rules: %+v", f)
			}
		})
	}

	// The non-rule settings beside a script are read as they are without one.
	f := fileWith(t, "[approvals]\nowners_bypass = false\n[checks]\nenabled = true\n[prune]\nkeep = [\"release/*\"]\n[landing]\non_red = \"notify\"\n", good)
	if f.Invalid != nil || f.Approvals.OwnersBypass || !f.Checks.Enabled || !f.PruneKeeps("release/1") || !f.HasLanding || f.ChecksSource != PolicyPath {
		t.Fatalf("settings beside policy.star = %+v", f)
	}
	// Without the script, the same TOML rules are fine, and FileFromBodies
	// reads no script.
	if f, _ := FileFromBodies([]byte("[approvals]\nmin_lgtms = 1\n"), nil, unlinkedRepo); f.Invalid != nil || f.Script != nil || f.Approvals.MinLGTMs != 1 {
		t.Fatalf("FileFromBodies = %+v", f)
	}
}

// Lenient readers (the GitHub-managed list) keep working under a broken
// script.
func TestBrokenScriptKeepsGitHubManaged(t *testing.T) {
	f := fileWith(t, "[mirror]\ngithub_managed = [\"gh-pages\"]\n", "def review(r:\n")
	if f.Invalid == nil || !f.GitHubManaged("gh-pages") {
		t.Fatalf("broken script: Invalid %v, gh-pages managed %v", f.Invalid, f.GitHubManaged("gh-pages"))
	}
}

func TestLoadFileReadsScript(t *testing.T) {
	bare := initBare(t)
	commitFile(t, bare, policyscript.Path, scriptOf("lgtms(1)"))
	f, err := LoadFile(context.Background(), bare, unlinkedRepo)
	if err != nil || f.Invalid != nil || string(f.Script) != scriptOf("lgtms(1)") {
		t.Fatalf("LoadFile = %+v, %v", f, err)
	}
	bodies, err := ReadConfigAt(context.Background(), bare, "refs/heads/main")
	if err != nil || len(bodies) != len(ConfigPaths) || bodies[slices.Index(ConfigPaths, policyscript.Path)] == nil {
		t.Fatalf("ReadConfigAt = %q, %v", bodies, err)
	}
	commitFile(t, bare, PolicyPath, "[approvals]\nmin_lgtms = 2\n")
	if f, err := LoadFile(context.Background(), bare, unlinkedRepo); err != nil || f.Invalid == nil {
		t.Fatalf("LoadFile with min_lgtms beside the script = %+v, %v; want invalid", f, err)
	}
}

func TestReviewTouchesOwnersFileDetectsPolicyStar(t *testing.T) {
	if !slices.Contains(OwnerControlledPaths, policyscript.Path) {
		t.Fatalf("OwnerControlledPaths = %v, missing %s", OwnerControlledPaths, policyscript.Path)
	}
	bare := initBare(t)
	commitFile(t, bare, "README.md", "hi\n")
	base := revParse(t, bare, "refs/heads/main")
	commitFile(t, bare, policyscript.Path, scriptOf(""))
	tip := revParse(t, bare, "refs/heads/main")
	rev := &store.Review{ReviewID: "R1", BaseBranch: "main", Patchsets: []store.Patchset{{Num: 1, BaseSHA: base, TipSHA: tip}}}
	if got, err := ReviewTouchesOwnersFile(context.Background(), bare, rev); err != nil || !got {
		t.Fatalf("ReviewTouchesOwnersFile = %v, %v; want true", got, err)
	}
}

// fakeEvaluator answers every evaluation with ev and err.
type fakeEvaluator struct {
	compile error
	run     error
	err     error
}

func (f fakeEvaluator) Evaluate(_ context.Context, _ []byte, ins []policyscript.Input) (policyscript.Evaluation, error) {
	if f.err != nil {
		return policyscript.Evaluation{}, f.err
	}
	ev := policyscript.Evaluation{Compile: f.compile}
	if f.compile == nil {
		for range ins {
			ev.Outcomes = append(ev.Outcomes, policyscript.Outcome{Err: f.run})
		}
	}
	return ev, nil
}

// useEvaluator installs e for the test. Each case uses its own script, so
// the process-wide memos never answer for another case.
func useEvaluator(t *testing.T, e policyscript.Evaluator) {
	t.Helper()
	policyscript.UseEvaluator(e)
	t.Cleanup(func() { policyscript.UseEvaluator(nil) })
}

// A script the evaluator runs out of memory or time on while compiling is
// a compile error (ScriptInvalid), judged as one; an evaluator that can't
// run leaves the policy unavailable, and a run it can't make is
// policy_unavailable too, never invalid or approved.
func TestScriptEvaluatorFailures(t *testing.T) {
	owner := &Approver{ULID: "owner"}
	rev := &store.Review{ReviewID: "R1", AuthorULID: "author"}
	oom := &policyscript.Error{Msg: "the script ran out of memory (limit 1024 MiB)"}

	useEvaluator(t, fakeEvaluator{compile: oom})
	f := fileWith(t, "", scriptOf("lgtms(1)")+"# oom at compile\n")
	if !f.ScriptInvalid() || f.HasScript() || f.Invalid.Error() != policyscript.Path+": the script ran out of memory (limit 1024 MiB)" {
		t.Fatalf("compile OOM: Invalid = %v", f.Invalid)
	}
	st, err := EvaluateApprovals(f, judgeInput(f, rev, nil), owner)
	if err != nil || st.Code != CodePolicyInvalid || !st.ScriptFailed {
		t.Fatalf("compile OOM, owner: %+v, %v", st, err)
	}
	in := judgeInput(f, rev, nil)
	in.ScriptFix = true
	if st, err := EvaluateApprovals(f, in, owner); err != nil || !st.Approved() || !st.Bypassed {
		t.Fatalf("compile OOM, the owner's fix: %+v, %v", st, err)
	}

	unavailable := fmt.Errorf("%w: start: no such file", policyscript.ErrUnavailable)
	useEvaluator(t, fakeEvaluator{err: unavailable})
	f = fileWith(t, "", scriptOf("lgtms(1)")+"# evaluator down\n")
	if f.Invalid != nil || !errors.Is(f.Unavailable, policyscript.ErrUnavailable) {
		t.Fatalf("evaluator down: Invalid = %v, Unavailable = %v", f.Invalid, f.Unavailable)
	}
	if st, err := EvaluateApprovals(f, judgeInput(f, rev, nil), owner); err != nil || st.Code != CodePolicyUnavailable {
		t.Fatalf("evaluator down: %+v, %v", st, err)
	}

	// Compiled, then the run fails to start, or runs out of memory.
	useEvaluator(t, fakeEvaluator{})
	good := fileWith(t, "", scriptOf("lgtms(1)")+"# runs fail\n")
	if !good.HasScript() || good.Unavailable != nil {
		t.Fatalf("good = %+v", good)
	}
	useEvaluator(t, fakeEvaluator{err: unavailable})
	in = judgeInput(good, &store.Review{ReviewID: "R2", AuthorULID: "author"}, nil)
	if st, err := EvaluateApprovals(good, in, nil); err != nil || st.Code != CodePolicyUnavailable {
		t.Fatalf("run can't start: %+v, %v", st, err)
	}
	useEvaluator(t, fakeEvaluator{run: oom})
	in = judgeInput(good, &store.Review{ReviewID: "R3", AuthorULID: "author"}, nil)
	if st, err := EvaluateApprovals(good, in, owner); err != nil || st.Code != CodePolicyInvalid || !st.ScriptFailed {
		t.Fatalf("run OOM: %+v, %v", st, err)
	}
}
