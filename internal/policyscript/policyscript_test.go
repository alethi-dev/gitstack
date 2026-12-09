package policyscript

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// designExample is the script at the top of
// docs/design/2026-12-03-policy-star.md.
const designExample = `SECURITY = group("alice", "bob")

def review(r):
    reqs = [lgtms(1)]
    if r.touches("internal/server/review/**"):
        reqs.append(lgtms(2, by = OWNERS, reason = "review engine"))
    if r.agent:
        reqs.append(lgtms(1, by = HUMANS))
    if r.touches("**/queries/*.sql") and not r.adds("**/migrations/*.sql"):
        reqs.append(block("Schema queries changed without a migration"))
    if r.touches("internal/auth/**"):
        reqs.append(any_of(lgtms(2), lgtms(1, by = SECURITY)))
    reqs.append(check("build-and-test"))
    if r.is_lane:
        reqs.append(signed("CLA.md"))
    return reqs
`

var (
	writers  = []Group{{Builtin: GroupWriters}}
	owners   = []Group{{Builtin: GroupOwners}}
	humans   = []Group{{Builtin: GroupHumans}}
	security = []Group{{Handles: []string{"alice", "bob"}}}
)

func run(t *testing.T, src string, in Input) (Result, error) {
	t.Helper()
	p, err := Compile([]byte(src))
	if err != nil {
		return Result{}, err
	}
	return p.Run(context.Background(), in)
}

func mustRun(t *testing.T, src string, in Input) Result {
	t.Helper()
	res, err := run(t, src, in)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	return res
}

func TestDesignExample(t *testing.T) {
	for _, tt := range []struct {
		name string
		in   Input
		want []Requirement
	}{
		{
			name: "plain",
			in:   Input{Change: Change{Files: []File{{Path: "README.md", Status: StatusModified}}}},
			want: []Requirement{
				{Kind: KindLGTMs, N: 1, By: writers},
				{Kind: KindCheck, Name: "build-and-test"},
			},
		},
		{
			name: "everything",
			in: Input{
				IsLane: true,
				Agent:  true,
				Change: Change{Files: []File{
					{Path: "internal/server/review/policy/policy.go", Status: StatusModified},
					{Path: "internal/db/queries/users.sql", Status: StatusModified},
					{Path: "internal/auth/token.go", Status: StatusAdded},
				}},
			},
			want: []Requirement{
				{Kind: KindLGTMs, N: 1, By: writers},
				{Kind: KindLGTMs, N: 2, By: owners, Reason: "review engine"},
				{Kind: KindLGTMs, N: 1, By: humans},
				{Kind: KindBlock, Message: "Schema queries changed without a migration"},
				{Kind: KindAnyOf, Children: []Requirement{
					{Kind: KindLGTMs, N: 2, By: writers},
					{Kind: KindLGTMs, N: 1, By: security},
				}},
				{Kind: KindCheck, Name: "build-and-test"},
				{Kind: KindSigned, Name: "CLA.md"},
			},
		},
		{
			name: "queries with a migration",
			in: Input{Change: Change{Files: []File{
				{Path: "internal/db/queries/users.sql", Status: StatusModified},
				{Path: "internal/db/migrations/0042_users.sql", Status: StatusAdded},
			}}},
			want: []Requirement{
				{Kind: KindLGTMs, N: 1, By: writers},
				{Kind: KindCheck, Name: "build-and-test"},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			res := mustRun(t, designExample, tt.in)
			if !reflect.DeepEqual(res.Requirements, tt.want) {
				t.Errorf("requirements:\n got %s\nwant %s", js(res.Requirements), js(tt.want))
			}
		})
	}
}

func js(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestBuiltins(t *testing.T) {
	for _, tt := range []struct {
		expr    string
		want    Requirement
		wantErr string
	}{
		{expr: `lgtms(1)`, want: Requirement{Kind: KindLGTMs, N: 1, By: writers}},
		{expr: `lgtms(0)`, want: Requirement{Kind: KindLGTMs, N: 0, By: writers}},
		{expr: `lgtms(10, reason = "max")`, want: Requirement{Kind: KindLGTMs, N: 10, By: writers, Reason: "max"}},
		{expr: `lgtms(n = 2, by = OWNERS)`, want: Requirement{Kind: KindLGTMs, N: 2, By: owners}},
		{expr: `lgtms(1, by = [OWNERS, HUMANS])`, want: Requirement{Kind: KindLGTMs, N: 1, By: []Group{{Builtin: GroupOwners}, {Builtin: GroupHumans}}}},
		{expr: `lgtms(1, by = (AGENTS,))`, want: Requirement{Kind: KindLGTMs, N: 1, By: []Group{{Builtin: GroupAgents}}}},
		{expr: `lgtms(1, by = WRITERS)`, want: Requirement{Kind: KindLGTMs, N: 1, By: writers}},
		{expr: `lgtms(1, by = group("carol", name = "sec"))`, want: Requirement{Kind: KindLGTMs, N: 1, By: []Group{{Name: "sec", Handles: []string{"carol"}}}}},
		{expr: `lgtms(1, by = HUMANS, self = True)`, want: Requirement{Kind: KindLGTMs, N: 1, By: humans, Self: true}},
		{expr: `lgtms(1, by = [OWNERS, HUMANS], self = True)`, want: Requirement{Kind: KindLGTMs, N: 1, By: []Group{{Builtin: GroupOwners}, {Builtin: GroupHumans}}, Self: true}},
		{expr: `lgtms(1, by = HUMANS, self = False)`, want: Requirement{Kind: KindLGTMs, N: 1, By: humans}},
		{expr: `lgtms(1, self = True)`, wantErr: "lgtms: self = True needs HUMANS in by"},
		{expr: `lgtms(1, by = OWNERS, self = True)`, wantErr: "lgtms: self = True needs HUMANS in by"},
		{expr: `lgtms(1, by = HUMANS, self = 1)`, wantErr: `lgtms: for parameter "self": got int, want bool`},
		{expr: `lgtms(11)`, wantErr: "lgtms: n must be 0 to 10, got 11"},
		{expr: `lgtms(-1)`, wantErr: "lgtms: n must be 0 to 10, got -1"},
		{expr: `lgtms("1")`, wantErr: "lgtms: for parameter n: got string, want int"},
		{expr: `lgtms()`, wantErr: "lgtms: missing argument for n"},
		{expr: `lgtms(1, by = [])`, wantErr: "lgtms: by is an empty list"},
		{expr: `lgtms(1, by = ["alice"])`, wantErr: "lgtms: by[0] is string, want a group"},
		{expr: `lgtms(1, by = "alice")`, wantErr: "lgtms: by is string, want a group or a list of groups"},
		{expr: `lgtms(1, from_ = OWNERS)`, wantErr: "unexpected keyword argument"},
		{expr: `reviewers()`, want: Requirement{Kind: KindReviewers}},
		{expr: `reviewers(reason = "asked")`, want: Requirement{Kind: KindReviewers, Reason: "asked"}},
		{expr: `reviewers(1)`, wantErr: "reviewers: for parameter reason: got int, want string"},
		{expr: `any_of(lgtms(2), reviewers())`, want: Requirement{Kind: KindAnyOf, Children: []Requirement{{Kind: KindLGTMs, N: 2, By: writers}, {Kind: KindReviewers}}}},
		{expr: `all_of(lgtms(1), any_of(lgtms(1, by = OWNERS), reviewers()), reason = "both")`, want: Requirement{Kind: KindAllOf, Reason: "both", Children: []Requirement{
			{Kind: KindLGTMs, N: 1, By: writers},
			{Kind: KindAnyOf, Children: []Requirement{{Kind: KindLGTMs, N: 1, By: owners}, {Kind: KindReviewers}}},
		}}},
		{expr: `any_of()`, wantErr: "any_of: needs at least one requirement"},
		{expr: `all_of(1)`, wantErr: "all_of: argument 1 is int, want a requirement"},
		{expr: `any_of(lgtms(1), check("ci"))`, wantErr: "any_of: check can't be nested; check, signed, block and warn are top level only"},
		{expr: `all_of(signed("CLA.md"))`, wantErr: "all_of: signed can't be nested"},
		{expr: `any_of(all_of(block("no")))`, wantErr: "all_of: block can't be nested"},
		{expr: `any_of(warn("hm"))`, wantErr: "any_of: warn can't be nested"},
		{expr: `check("build")`, want: Requirement{Kind: KindCheck, Name: "build"}},
		{expr: `check("build", reason = "ci")`, want: Requirement{Kind: KindCheck, Name: "build", Reason: "ci"}},
		{expr: `check("build", per = "batch")`, want: Requirement{Kind: KindCheck, Name: "build"}},
		{expr: `check("lint", by = "gha")`, want: Requirement{Kind: KindCheck, Name: "lint", Builder: "gha"}},
		{expr: `check("triage", by = "bot", per = "review", labels = ["docs-only", "risky"])`,
			want: Requirement{Kind: KindCheck, Name: "triage", Builder: "bot", Per: PerReview, Labels: []string{"docs-only", "risky"}}},
		{expr: `check("triage", per = "review", labels = ("a",))`, want: Requirement{Kind: KindCheck, Name: "triage", Per: PerReview, Labels: []string{"a"}}},
		{expr: `check("triage", per = "review", labels = [])`, want: Requirement{Kind: KindCheck, Name: "triage", Per: PerReview}},
		{expr: `check("triage", per = "nightly")`, wantErr: `check: per is "nightly", want "batch" or "review"`},
		{expr: `check("triage", labels = ["a"])`, wantErr: `check: labels need per = "review"`},
		{expr: `check("triage", per = "batch", labels = ["a"])`, wantErr: `check: labels need per = "review"`},
		{expr: `check("triage", per = "review", labels = "a")`, wantErr: "check: labels is string, want a list of strings"},
		{expr: `check("triage", per = "review", labels = [1])`, wantErr: "check: labels[0] is int, want a string"},
		{expr: `check("triage", per = "review", labels = ["a", ""])`, wantErr: "check: labels[1] is empty"},
		{expr: `check("triage", per = "review", labels = ["l%d" % i for i in range(21)])`, wantErr: "check: labels has 21 entries, over the limit of 20"},
		{expr: `check("triage", per = "review", labels = ["x" * 41])`, wantErr: "check: labels[0] is 41 bytes, over the limit of 40"},
		{expr: `check("e2e", on_fail = "rollback")`, wantErr: `check: on_fail is "rollback", want "revert" or none`},
		{expr: `check("e2e", by = 1)`, wantErr: `check: for parameter "by": got int, want string`},
		{expr: `check("")`, wantErr: "check: name is empty"},
		{expr: `check()`, wantErr: "check: missing argument for name"},
		{expr: `signed("CLA.md")`, want: Requirement{Kind: KindSigned, Name: "CLA.md"}},
		{expr: `signed(path = "legal/CLA.md", reason = "cla")`, want: Requirement{Kind: KindSigned, Name: "legal/CLA.md", Reason: "cla"}},
		{expr: `signed("/CLA.md")`, wantErr: `signed: path "/CLA.md" is repo-relative`},
		{expr: `block("nope")`, want: Requirement{Kind: KindBlock, Message: "nope"}},
		{expr: `block("")`, wantErr: "block: message is empty"},
		{expr: `block("a", reason = "b")`, wantErr: "unexpected keyword argument"},
		{expr: `warn("careful")`, want: Requirement{Kind: KindWarn, Message: "careful"}},
		{expr: `warn(1)`, wantErr: "warn: for parameter message: got int, want string"},
		{expr: `lgtms(1, by = group())`, wantErr: "group: needs at least one handle"},
		{expr: `lgtms(1, by = group(""))`, wantErr: "group: argument 1 is an empty handle"},
		{expr: `lgtms(1, by = group(1))`, wantErr: "group: argument 1 is int, want a handle string"},
		{expr: `lgtms(1, by = group("a", nme = "x"))`, wantErr: "unexpected keyword argument"},
	} {
		t.Run(tt.expr, func(t *testing.T) {
			res, err := run(t, "def review(r):\n    return ["+tt.expr+"]\n", Input{})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
				}
				// Builtin errors point at the call in policy.star.
				var pe *Error
				if !errors.As(err, &pe) || !strings.HasPrefix(pe.Pos, "2:") {
					t.Errorf("err = %#v, want *Error on line 2", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Requirements) != 1 || !reflect.DeepEqual(res.Requirements[0], tt.want) {
				t.Errorf("got %s, want %s", js(res.Requirements), js(tt.want))
			}
		})
	}
}

func TestGroupValues(t *testing.T) {
	src := `
SEC = group("alice", "bob", name = "security")
def review(r):
    return [warn(str(OWNERS)), warn(str(SEC)), warn(type(SEC)), warn(str(lgtms(2, by = [SEC, HUMANS]))), warn(type(lgtms(1)))]
`
	res := mustRun(t, src, Input{})
	got := messages(res)
	want := []string{
		"OWNERS",
		`group("alice", "bob", name = "security")`,
		"group",
		`lgtms(2, by = [group("alice", "bob", name = "security"), HUMANS])`,
		"requirement",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func messages(res Result) []string {
	var out []string
	for _, r := range res.Requirements {
		out = append(out, r.Message)
	}
	return out
}

func sampleInput() Input {
	return Input{
		ID:          "R12",
		Title:       "Fix the thing",
		Description: "A stack that fixes it",
		Base:        "main",
		Branch:      "@alice/fix",
		IsLane:      true,
		Agent:       true,
		Author:      Author{Handle: "alice", Agent: true},
		Authors:     []Author{{Handle: "alice", Agent: true}, {Handle: ""}},
		Change: Change{
			Files: []File{
				{Path: "a/new.go", Status: StatusAdded, Added: 3, Size: 40},
				{Path: "a/mod.go", Status: StatusModified, Added: 1, Removed: 2, Size: 100},
				{Path: "a/gone.go", Status: StatusDeleted, Removed: 5},
				{Path: "b/moved.go", OldPath: "old/moved.go", Status: StatusRenamed, Size: 7},
				{Path: "img/logo.png", Status: StatusModified, Size: 2048, Binary: true},
			},
			StackFiles: []File{
				{Path: "a/new.go", Status: StatusAdded, Added: 3, Size: 40},
				{Path: "lower/x.sql", OldPath: "lower/y.sql", Status: StatusRenamed},
			},
			Commits: []Commit{{
				SHA:         "abc123",
				Subject:     "Fix it",
				Message:     "Fix it\n\nBody.\n\nCo-authored-by: Bob <b@x>\nSigned-off-by: A <a@x>\n",
				AuthorEmail: "alice@example.com",
				Trailers: map[string][]string{
					"Signed-off-by":  {"A <a@x>"},
					"Co-authored-by": {"Bob <b@x>", "Carol <c@x>"},
				},
			}},
			Diffs: map[string]Diff{
				"a/new.go": {Added: []string{"package a", "", "func New() {}"}},
				"a/mod.go": {Added: []string{"x := 2"}, Removed: []string{"x := 1", "y := 1"}},
			},
		},
	}
}

func TestInputFields(t *testing.T) {
	for _, tt := range []struct {
		expr, want string
	}{
		{`r.id`, "R12"},
		{`r.title`, "Fix the thing"},
		{`r.description`, "A stack that fixes it"},
		{`r.base`, "main"},
		{`r.branch`, "@alice/fix"},
		{`str(r.is_lane)`, "True"},
		{`str(r.agent)`, "True"},
		{`r.author.handle`, "alice"},
		{`str(r.author.agent)`, "True"},
		{`type(r.author)`, "author"},
		{`str([(a.handle, a.agent) for a in r.authors])`, `[("alice", True), ("", False)]`},
		{`type(r)`, "review"},
		{`str(len(r.commits))`, "1"},
		{`r.commits[0].sha`, "abc123"},
		{`r.commits[0].subject`, "Fix it"},
		{`r.commits[0].message.splitlines()[2]`, "Body."},
		{`r.commits[0].author_email`, "alice@example.com"},
		{`str(r.commits[0].trailers)`, `{"Co-authored-by": ["Bob <b@x>", "Carol <c@x>"], "Signed-off-by": ["A <a@x>"]}`},
		{`str(r.commits[0].trailers.get("Signed-off-by", []))`, `["A <a@x>"]`},
		{`type(r.commits[0])`, "commit"},
		{`",".join([f.path for f in r.files])`, "a/new.go,a/mod.go,a/gone.go,b/moved.go,img/logo.png"},
		{`",".join([f.status for f in r.files])`, "added,modified,deleted,renamed,modified"},
		{`r.files[3].old_path`, "old/moved.go"},
		{`repr(r.files[0].old_path)`, `""`},
		{`str([(f.added, f.removed) for f in r.files])`, "[(3, 0), (1, 2), (0, 5), (0, 0), (0, 0)]"},
		{`str([f.size for f in r.files])`, "[40, 100, 0, 7, 2048]"},
		{`str([f.binary for f in r.files])`, "[False, False, False, False, True]"},
		{`type(r.files[0])`, "file"},
		{`str(r.files[0])`, `file(added = 3, binary = False, old_path = "", path = "a/new.go", removed = 0, size = 40, status = "added")`},
		{`",".join([f.path for f in r.stack_files])`, "a/new.go,lower/x.sql"},
		{`r.stack_files[1].old_path`, "lower/y.sql"},
		{`str(r.files[0].diff().added_lines)`, `["package a", "", "func New() {}"]`},
		{`str(r.files[0].diff().removed_lines)`, `[]`},
		{`str(r.files[1].diff().removed_lines)`, `["x := 1", "y := 1"]`},
		{`type(r.files[1].diff())`, "diff"},
		{`str(r.files[4].diff().added_lines)`, `[]`},
		{`str(dir(r.files[0]))`, `["added", "binary", "diff", "old_path", "path", "removed", "size", "status"]`},
		{`str(hasattr(r, "touches"))`, "True"},
	} {
		t.Run(tt.expr, func(t *testing.T) {
			res := mustRun(t, "def review(r):\n    return [warn("+tt.expr+" or \"(empty)\")]\n", sampleInput())
			want := tt.want
			if want == "" {
				want = "(empty)"
			}
			if got := res.Requirements[0].Message; got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

func TestInputIsReadOnly(t *testing.T) {
	for _, expr := range []string{
		`r.files.append(1)`,
		`r.authors.clear()`,
		`r.commits[0].trailers.pop("Signed-off-by")`,
		`r.files[0].diff().added_lines.append("x")`,
	} {
		t.Run(expr, func(t *testing.T) {
			_, err := run(t, "def review(r):\n    "+expr+"\n    return None\n", sampleInput())
			if err == nil || !strings.Contains(err.Error(), "frozen") {
				t.Errorf("err = %v, want a frozen error", err)
			}
		})
	}
	_, err := run(t, "def review(r):\n    r.id = 'x'\n", sampleInput())
	if err == nil {
		t.Error("assigning r.id: want an error")
	}
}

func TestGlobHelpers(t *testing.T) {
	for _, tt := range []struct {
		expr string
		want bool
	}{
		{`r.touches("a/*.go")`, true},
		{`r.touches("c/**")`, false},
		{`r.touches("c/**", "img/*")`, true},
		{`r.touches("**/*.png")`, true},
		{`r.touches("b/moved.go")`, true},
		{`r.touches("old/moved.go")`, true}, // a rename's old path
		{`r.touches("old/**")`, true},
		{`r.touches("lower/**")`, false}, // stack files only
		{`r.adds("a/new.go")`, true},
		{`r.adds("a/mod.go")`, false},
		{`r.adds("a/gone.go")`, false},
		{`r.adds("b/moved.go")`, true},    // a rename adds its new path
		{`r.adds("old/moved.go")`, false}, // but not its old one
		{`r.deletes("a/gone.go")`, true},
		{`r.deletes("a/new.go")`, false},
		{`r.deletes("old/moved.go")`, true}, // a rename deletes its old path
		{`r.deletes("b/moved.go")`, false},
		{`r.stack_touches("lower/x.sql")`, true},
		{`r.stack_touches("lower/y.sql")`, true},
		{`r.stack_touches("a/mod.go")`, false},
		{`r.stack_touches("**")`, true},
		{`r.touches("a/[mn]*.go")`, true},
		{`r.touches("a/?.go")`, false},
	} {
		t.Run(tt.expr, func(t *testing.T) {
			res := mustRun(t, "def review(r):\n    return [warn(str("+tt.expr+"))]\n", sampleInput())
			if got, want := res.Requirements[0].Message, fmt.Sprint(map[bool]string{true: "True", false: "False"}[tt.want]); got != want {
				t.Errorf("got %s, want %s", got, want)
			}
		})
	}
	for _, tt := range []struct {
		expr, wantErr string
	}{
		{`r.touches()`, "touches: needs at least one glob"},
		{`r.adds("a/**", "/abs")`, `adds: malformed glob "/abs": paths are repo-relative`},
		{`r.deletes("a**b")`, "deletes: malformed glob"},
		{`r.stack_touches("a//b")`, "stack_touches: malformed glob"},
		{`r.touches("a/[")`, "touches: malformed glob"},
		{`r.touches(1)`, "touches: argument 1 is int, want a glob string"},
		{`r.touches(["a"])`, "touches: argument 1 is list, want a glob string"},
		{`r.touches("a", glob = "b")`, "touches: unexpected keyword argument"},
	} {
		t.Run(tt.expr, func(t *testing.T) {
			_, err := run(t, "def review(r):\n    return [warn(str("+tt.expr+"))]\n", sampleInput())
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
			if !strings.HasPrefix(err.Error(), Path+":2:") {
				t.Errorf("err = %v, want it at line 2", err)
			}
		})
	}
}

func TestDiffErrors(t *testing.T) {
	big := strings.Repeat("x", 1023)
	overLines := make([]string, MaxDiffBytes/1024+1)
	for i := range overLines {
		overLines[i] = big
	}
	for _, tt := range []struct {
		name    string
		expr    string
		in      func() Input
		wantErr string
	}{
		{"stack file", `r.stack_files[0].diff()`, sampleInput, "diff() is only available on r.files"},
		{"flagged over cap", `r.files[0].diff()`, func() Input {
			in := sampleInput()
			in.Diffs, in.DiffOverCap = nil, true
			return in
		}, "the review's diff is over the 1 MiB policy.star cap"},
		{"diffs over cap", `r.files[1].diff()`, func() Input {
			in := sampleInput()
			in.Diffs = map[string]Diff{"a/new.go": {Added: overLines}}
			return in
		}, "the review's diff is over the 1 MiB policy.star cap"},
		{"arguments", `r.files[0].diff(1)`, sampleInput, "diff: got 1 arguments, want 0"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := run(t, "def review(r):\n    x = 1\n    return [warn(str("+tt.expr+"))]\n", tt.in())
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
			if !strings.HasPrefix(err.Error(), Path+":3:") {
				t.Errorf("err = %v, want it at line 3", err)
			}
		})
	}
	// Just under the cap reads fine.
	in := sampleInput()
	in.Diffs = map[string]Diff{"a/new.go": {Added: overLines[:len(overLines)-1]}}
	if diffBytes(in.Diffs) > MaxDiffBytes {
		t.Fatalf("test diff is %d bytes, want at most %d", diffBytes(in.Diffs), MaxDiffBytes)
	}
	res := mustRun(t, "def review(r):\n    return [warn(str(len(r.files[0].diff().added_lines)))]\n", in)
	if got, want := res.Requirements[0].Message, fmt.Sprint(len(overLines)-1); got != want {
		t.Errorf("lines = %s, want %s", got, want)
	}
	// Other files still read their metadata when the diff is over the cap.
	in = sampleInput()
	in.DiffOverCap = true
	mustRun(t, "def review(r):\n    return [warn(str(r.files[0].added))]\n", in)
}

func TestReturnValues(t *testing.T) {
	for _, tt := range []struct {
		body    string
		want    int
		wantErr string
	}{
		{body: "return None", want: 0},
		{body: "pass", want: 0},
		{body: "return []", want: 0},
		{body: "return ()", want: 0},
		{body: "return (lgtms(1), check('ci'))", want: 2},
		{body: "return [lgtms(1)] + [warn('x')]", want: 2},
		{body: "return lgtms(1)", wantErr: "review(r) must return a list of requirements or None, got requirement"},
		{body: "return {}", wantErr: "got dict"},
		{body: "return 'lgtms(1)'", wantErr: "got string"},
		{body: "return True", wantErr: "got bool"},
		{body: "return [lgtms(1), 'x']", wantErr: "review(r) returned string at index 1, want a requirement"},
		{body: "return [[lgtms(1)]]", wantErr: "review(r) returned list at index 0, want a requirement"},
		{body: "return [None]", wantErr: "review(r) returned NoneType at index 0"},
		{body: "return [OWNERS]", wantErr: "review(r) returned group at index 0"},
	} {
		t.Run(tt.body, func(t *testing.T) {
			res, err := run(t, "X = 1\ndef review(r):\n    "+tt.body+"\n", Input{})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				// Points at review's def.
				if !strings.HasPrefix(err.Error(), Path+":2:") {
					t.Errorf("err = %v, want it at line 2", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Requirements) != tt.want {
				t.Errorf("got %d requirements, want %d", len(res.Requirements), tt.want)
			}
		})
	}
}

func TestCompileErrors(t *testing.T) {
	for _, tt := range []struct {
		name, src, want string
	}{
		{"syntax", "def review(r):\n    return [\n", Path + ":3:1: "},
		{"syntax message", "def review(r)\n    return []\n", "got newline, want ':'"},
		{"undefined", "def review(r):\n    return [lgtm(1)]\n", Path + ":2:13: undefined: lgtm"},
		{"no review", "X = 1\n", Path + ": review(r) is not defined"},
		{"empty file", "", Path + ": review(r) is not defined"},
		{"review not a function", "review = 1\n", Path + ": review must be a function, got int"},
		{"review arity", "def review(r, s):\n    pass\n", Path + ":1:1: review must take one parameter, review(r)"},
		{"review no params", "def review():\n    pass\n", "review must take one parameter"},
		{"review varargs", "def review(*r):\n    pass\n", "review must take one parameter"},
		{"load", "load(\"x.star\", \"y\")\ndef review(r):\n    pass\n", Path + ":1:6: load is not supported in policy.star"},
		{"while", "def review(r):\n    while True:\n        pass\n", Path + ":2:5: this Starlark dialect does not support while loops"},
		{"top-level if", "if True:\n    X = 1\ndef review(r):\n    pass\n", Path + ":1:1: if statement not within a function"},
		{"top-level for", "for x in []:\n    pass\ndef review(r):\n    pass\n", "for loop not within a function"},
		{"global reassign", "X = 1\nX = 2\ndef review(r):\n    pass\n", "cannot reassign global X"},
		{"top-level runtime", "X = 1 // 0\ndef review(r):\n    pass\n", Path + ":1:7: floored division by zero"},
		{"top-level builtin error", "G = group()\ndef review(r):\n    pass\n", Path + ":1:10: group: needs at least one handle"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Compile([]byte(tt.src))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			var pe *Error
			if !errors.As(err, &pe) {
				t.Errorf("err is %T, want *Error", err)
			}
		})
	}
}

func TestRuntimeErrorPositions(t *testing.T) {
	src := `def helper(f):
    return f.sizee

def check_all(r):
    for f in r.files:
        helper(f)

def review(r):
    if r.id == "boom":
        return [1 + "x"]
    check_all(r)
    return []
`
	_, err := run(t, src, sampleInput())
	if want := Path + ":2:13: file has no .sizee field or method (did you mean .size?)"; err == nil || err.Error() != want {
		t.Errorf("err = %v, want %s", err, want)
	}
	in := sampleInput()
	in.ID = "boom"
	_, err = run(t, src, in)
	if want := Path + ":10:19: unknown binary op: int + string"; err == nil || err.Error() != want {
		t.Errorf("err = %v, want %s", err, want)
	}
	// Recursion is off in this dialect.
	_, err = run(t, "def f(n):\n    return f(n)\ndef review(r):\n    f(1)\n", Input{})
	if err == nil || !strings.Contains(err.Error(), "called recursively") {
		t.Errorf("recursion: err = %v", err)
	}
	// Top-level values are frozen once the file has loaded.
	_, err = run(t, "SEEN = []\ndef review(r):\n    SEEN.append(r.id)\n", in)
	if want := Path + ":3:16: append: cannot append to frozen list"; err == nil || err.Error() != want {
		t.Errorf("frozen: err = %v, want %s", err, want)
	}
}

func TestStepBudget(t *testing.T) {
	src := "def review(r):\n    n = 0\n    for i in range(1000000000):\n        n += i\n    return []\n"
	_, err := run(t, src, Input{})
	want := fmt.Sprintf("%s:4:11: step budget exhausted (%d steps)", Path, DefaultMaxSteps)
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %s", err, want)
	}
	// At Compile, in a top-level comprehension.
	_, err = Compile([]byte("X = [i for i in range(1000000000)]\ndef review(r):\n    pass\n"))
	if err == nil || !strings.Contains(err.Error(), "step budget exhausted") || !strings.HasPrefix(err.Error(), Path+":1:") {
		t.Errorf("compile: err = %v", err)
	}
	// Glob matching is charged, so a loop of cheap-looking calls stops.
	in := Input{}
	for i := range 5000 {
		in.Files = append(in.Files, File{Path: fmt.Sprintf("a/b/c/f%d.go", i), Status: StatusModified})
	}
	_, err = run(t, "def review(r):\n    for i in range(1000000000):\n        r.touches(\"x/**\")\n", in)
	if err == nil || !strings.Contains(err.Error(), "step budget exhausted") {
		t.Errorf("globs: err = %v", err)
	}
	// A script within budget passes.
	mustRun(t, "def review(r):\n    for i in range(10000):\n        pass\n    return []\n", in)
}

func TestCancel(t *testing.T) {
	p, err := Compile([]byte("def review(r):\n    for i in range(1000000000):\n        pass\n"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = p.Run(ctx, Input{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled: err = %v, want context.Canceled", err)
	}
	var pe *Error
	if !errors.As(err, &pe) {
		t.Errorf("err is %T, want *Error", err)
	}

	ctx, cancel = context.WithCancel(context.Background())
	time.AfterFunc(5*time.Millisecond, cancel)
	_, err = p.Run(ctx, Input{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled mid-run: err = %v, want context.Canceled", err)
	}
	if want := Path + ": evaluation canceled: context canceled"; err.Error() != want {
		t.Errorf("err = %q, want %q", err, want)
	}
}

func TestPrints(t *testing.T) {
	src := "print('loading')\ndef review(r):\n    print('reviewing', r.id)\n    return []\n"
	p, err := Compile([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // top-level output starts every run's
		res, err := p.Run(context.Background(), Input{ID: "R1"})
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"loading", "reviewing R1"}; !reflect.DeepEqual(res.Prints, want) {
			t.Errorf("prints = %q, want %q", res.Prints, want)
		}
	}
	// Output is kept on a failing run too.
	res, err := run(t, "def review(r):\n    print('before')\n    return 1\n", Input{})
	if err == nil || !reflect.DeepEqual(res.Prints, []string{"before"}) {
		t.Errorf("failing run: prints = %q, err = %v", res.Prints, err)
	}
	// And capped, each line costing printLineCost beyond its bytes: 63
	// lines of 1 KiB fit in 64 KiB.
	res = mustRun(t, "def review(r):\n    for i in range(100):\n        print('x' * 1024)\n", Input{})
	if n := len(res.Prints); n != 64 || res.Prints[n-1] != "(print output truncated)" {
		t.Errorf("capped prints: %d lines, last %q", n, res.Prints[len(res.Prints)-1])
	}
}

func TestDeterministic(t *testing.T) {
	src := `def review(r):
    out = []
    for c in r.commits:
        for k, vs in c.trailers.items():
            out.append(warn(k + "=" + ",".join(vs)))
    s = set([f.path for f in r.files])
    out.append(warn(str(sorted(s)) + str(hash("x"))))
    return out
`
	in := sampleInput()
	in.Commits[0].Trailers = map[string][]string{}
	for i := range 50 {
		in.Commits[0].Trailers[fmt.Sprintf("K%02d", 49-i)] = []string{fmt.Sprint(i)}
	}
	first := mustRun(t, src, in)
	if got := first.Requirements[0].Message; got != "K00=49" {
		t.Errorf("first trailer = %q, want K00=49 (sorted keys)", got)
	}
	for range 20 {
		if again := mustRun(t, src, in); !reflect.DeepEqual(again, first) {
			t.Fatalf("results differ:\n%s\n%s", js(first), js(again))
		}
	}
}

func resetMemos() {
	programs = newMemo(programMemoMax, programMemoMaxBytes, func(c compiled) int { return c.size })
	results = newMemo(resultMemoMax, resultMemoMaxBytes, ran.size)
	checked = newMemo(programMemoMax, programMemoMaxBytes, func(c compileCheck) int { return c.size })
}

func TestRunMemo(t *testing.T) {
	resetMemos()
	src := []byte("def review(r):\n    print(r.id)\n    return [lgtms(1)] if r.agent else []\n")
	in := Input{ID: "R1", Agent: true}
	res, err := Run(context.Background(), src, in)
	if err != nil || len(res.Requirements) != 1 {
		t.Fatalf("Run = %v, %v", res, err)
	}
	// A result hit doesn't run the script: even a canceled context gets it.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	again, err := Run(canceledCtx, src, in)
	if err != nil || !reflect.DeepEqual(again, res) {
		t.Fatalf("memo hit = %v, %v; want %v", again, err, res)
	}
	// Results handed out are copies.
	again.Requirements[0].N = 9
	again.Requirements[0].By[0].Builtin = "x"
	if third, _ := Run(context.Background(), src, in); third.Requirements[0].N != 1 || third.Requirements[0].By[0].Builtin != GroupWriters {
		t.Errorf("memo changed through a copy: %s", js(third))
	}
	// A different input misses, and a canceled run is not memoized.
	in2 := Input{ID: "R2"}
	if _, err := Run(canceledCtx, src, in2); !errors.Is(err, context.Canceled) {
		t.Fatalf("miss on a canceled ctx: err = %v", err)
	}
	if res2, err := Run(context.Background(), src, in2); err != nil || len(res2.Requirements) != 0 || res2.Prints[0] != "R2" {
		t.Fatalf("after a canceled run: %v, %v", res2, err)
	}
	// The compiled program is reused across inputs.
	key := sha256.Sum256(src)
	p1, _ := program(src, key)
	p2, _ := program(src, key)
	if p1 == nil || p1 != p2 {
		t.Errorf("program not reused: %p %p", p1, p2)
	}
	if c, ok := programs.get(key); !ok || c.p != p1 {
		t.Error("program not in the memo")
	}
	if n := len(programs.m); n != 1 {
		t.Errorf("program memo holds %d entries, want 1", n)
	}
	// Errors are memoized, as copies.
	bad := []byte("def review(r):\n    return 1\n")
	_, err1 := Run(context.Background(), bad, in)
	_, err2 := Run(context.Background(), bad, in)
	var e1, e2 *Error
	if !errors.As(err1, &e1) || !errors.As(err2, &e2) || e1 == e2 || *e1 != *e2 {
		t.Errorf("memoized errors: %v (%p), %v (%p)", err1, e1, err2, e2)
	}
	broken := []byte("def review(r)\n")
	_, err1 = Run(context.Background(), broken, in)
	_, err2 = Run(context.Background(), broken, Input{ID: "other"})
	if err1 == nil || err2 == nil || err1.Error() != err2.Error() {
		t.Errorf("compile errors: %v, %v", err1, err2)
	}
}

func TestMemoBounded(t *testing.T) {
	m := newMemo(2, 1<<20, func(int) int { return 1 })
	m.put([32]byte{1}, 1)
	m.put([32]byte{2}, 2)
	m.put([32]byte{2}, 22) // a replace doesn't clear
	if v, ok := m.get([32]byte{1}); !ok || v != 1 {
		t.Fatal("cleared on replace")
	}
	m.put([32]byte{3}, 3)
	if _, ok := m.get([32]byte{1}); ok {
		t.Error("not cleared when full")
	}
	if v, ok := m.get([32]byte{3}); !ok || v != 3 {
		t.Error("new entry missing")
	}
	// Bounded by bytes too: an entry that would pass maxBytes clears the
	// rest, and a replace counts only its new size.
	// (Each entry stays within a sixteenth of the bound, which put needs.)
	b := newMemo(100, 160, func(v int) int { return v })
	b.put([32]byte{1}, 8)
	b.put([32]byte{2}, 8)
	b.put([32]byte{2}, 10)
	if _, ok := b.get([32]byte{1}); !ok || b.bytes != 18 {
		t.Fatalf("cleared under the byte bound: %d bytes", b.bytes)
	}
	for k := byte(3); k < 20; k++ {
		b.put([32]byte{k}, 10)
	}
	if _, ok := b.get([32]byte{1}); ok || b.bytes > 160 {
		t.Errorf("not cleared over the byte bound: %d bytes", b.bytes)
	}
}

func TestConcurrent(t *testing.T) {
	resetMemos()
	src := []byte(designExample)
	p, err := Compile(src)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for g := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 50 {
				in := Input{ID: fmt.Sprintf("R%d", i%7), Agent: (g+i)%2 == 0, Change: Change{Files: []File{{Path: "internal/auth/x.go", Status: StatusModified}}}}
				want := 3 // lgtms(1), any_of, check
				if in.Agent {
					want++
				}
				var res Result
				var err error
				if i%2 == 0 {
					res, err = p.Run(context.Background(), in)
				} else {
					res, err = Run(context.Background(), src, in)
				}
				if err != nil {
					errs <- err
					return
				}
				if len(res.Requirements) != want {
					errs <- fmt.Errorf("got %d requirements, want %d", len(res.Requirements), want)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestLabel(t *testing.T) {
	for _, tt := range []struct {
		req  Requirement
		want string
	}{
		{Requirement{Kind: KindLGTMs, N: 1, By: writers}, ""},
		{Requirement{Kind: KindLGTMs, N: 1, By: writers, Reason: "core"}, "core"},
		{Requirement{Kind: KindLGTMs, N: 2, By: owners}, "owners"},
		{Requirement{Kind: KindLGTMs, N: 2, By: owners, Reason: "review engine"}, "review engine"},
		{Requirement{Kind: KindLGTMs, N: 1, By: humans}, "humans"},
		{Requirement{Kind: KindLGTMs, N: 1, By: humans, Self: true}, "humans"},
		{Requirement{Kind: KindLGTMs, N: 1, By: []Group{{Builtin: GroupOwners}, {Builtin: GroupHumans}}}, "owners, humans"},
		{Requirement{Kind: KindLGTMs, N: 1, By: []Group{{Builtin: GroupWriters}, {Builtin: GroupAgents}}}, "agents"},
		{Requirement{Kind: KindLGTMs, N: 1, By: security}, "alice, bob"},
		{Requirement{Kind: KindLGTMs, N: 1, By: []Group{{Name: "security", Handles: []string{"alice"}}}}, "security"},
		{Requirement{Kind: KindReviewers}, ""},
		{Requirement{Kind: KindAnyOf, Children: []Requirement{{Kind: KindLGTMs, N: 1, By: owners}}}, ""},
		{Requirement{Kind: KindAnyOf, Reason: "either", Children: []Requirement{{Kind: KindLGTMs, N: 1, By: owners}}}, "either"},
		{Requirement{Kind: KindCheck, Name: "ci"}, ""},
	} {
		if got := tt.req.Label(); got != tt.want {
			t.Errorf("%s: Label() = %q, want %q", tt.req, got, tt.want)
		}
	}
}

func TestRequirementString(t *testing.T) {
	src := `def review(r):
    return [
        lgtms(1),
        lgtms(2, by = OWNERS, reason = "review engine"),
        lgtms(1, by = [OWNERS, HUMANS]),
        lgtms(1, by = group("alice", "bob")),
        lgtms(1, by = HUMANS, self = True),
        reviewers(),
        any_of(lgtms(2), all_of(lgtms(1, by = OWNERS), reviewers(reason = "x")), reason = "auth"),
        check("build-and-test"),
        check("triage", by = "bot", per = "review", labels = ["docs-only", "risky"], reason = "agent review"),
        signed("CLA.md"),
        block("Schema \"queries\""),
        warn("careful"),
    ]
`
	res := mustRun(t, src, Input{})
	want := []string{
		`lgtms(1)`,
		`lgtms(2, by = OWNERS, reason = "review engine")`,
		`lgtms(1, by = [OWNERS, HUMANS])`,
		`lgtms(1, by = group("alice", "bob"))`,
		`lgtms(1, by = HUMANS, self = True)`,
		`reviewers()`,
		`any_of(lgtms(2), all_of(lgtms(1, by = OWNERS), reviewers(reason = "x")), reason = "auth")`,
		`check("build-and-test")`,
		`check("triage", by = "bot", per = "review", labels = ["docs-only", "risky"], reason = "agent review")`,
		`signed("CLA.md")`,
		`block("Schema \"queries\"")`,
		`warn("careful")`,
	}
	for i, r := range res.Requirements {
		if got := r.String(); got != want[i] {
			t.Errorf("String() = %s, want %s", got, want[i])
		}
	}
	// And they compile back to the same requirements.
	again := mustRun(t, "def review(r):\n    return ["+strings.Join(want, ", ")+"]\n", Input{})
	if !reflect.DeepEqual(again.Requirements, res.Requirements) {
		t.Errorf("round trip:\n got %s\nwant %s", js(again.Requirements), js(res.Requirements))
	}
}

func TestRequirementJSON(t *testing.T) {
	r := Requirement{Kind: KindAnyOf, Reason: "auth", Children: []Requirement{
		{Kind: KindLGTMs, N: 2, By: writers},
		{Kind: KindLGTMs, N: 1, By: []Group{{Name: "sec", Handles: []string{"alice"}}}},
	}}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"kind":"any_of","reason":"auth","children":[{"kind":"lgtms","n":2,"by":[{"builtin":"writers"}]},{"kind":"lgtms","n":1,"by":[{"name":"sec","handles":["alice"]}]}]}`
	if string(b) != want {
		t.Errorf("json:\n got %s\nwant %s", b, want)
	}
	var back Requirement
	if err := json.Unmarshal(b, &back); err != nil || !reflect.DeepEqual(back, r) {
		t.Errorf("round trip: %+v, %v", back, err)
	}
}

func TestErrorString(t *testing.T) {
	if got := (&Error{Pos: "14:3", Msg: "undefined: f.sizee"}).Error(); got != ".gitstack/policy.star:14:3: undefined: f.sizee" {
		t.Errorf("got %q", got)
	}
	if got := (&Error{Msg: "review(r) is not defined"}).Error(); got != ".gitstack/policy.star: review(r) is not defined" {
		t.Errorf("got %q", got)
	}
}

func TestResultsDontShareProgramState(t *testing.T) {
	p, err := Compile([]byte(designExample))
	if err != nil {
		t.Fatal(err)
	}
	in := Input{Change: Change{Files: []File{{Path: "internal/auth/x.go", Status: StatusModified}}}}
	res, err := p.Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	res.Requirements[1].Children[1].By[0].Handles[0] = "mallory"
	again, err := p.Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.Requirements[1].Children[1].By[0].Handles[0]; got != "alice" {
		t.Errorf("a result's change reached the program: handle %q", got)
	}
}

// A change with a Key keys its result on the Key in place of its content:
// the same Key finds the result with the diffs left out (Cached), another
// Key or another non-change field misses, and a change with no Key is
// keyed on its content.
func TestRunMemoByChangeKey(t *testing.T) {
	resetMemos()
	src := []byte("def review(r):\n    return [warn(l) for f in r.files for l in f.diff().added_lines]\n")
	full := Input{ID: "R1", Change: Change{Key: "k1", Files: []File{{Path: "a", Status: StatusAdded}},
		Diffs: map[string]Diff{"a": {Added: []string{"hello"}}}}}
	light := full
	light.Diffs = nil
	if _, _, ok := Cached(src, light); ok {
		t.Fatal("Cached hit before any run")
	}
	res, err := Run(context.Background(), src, full)
	if err != nil || len(res.Requirements) != 1 || res.Requirements[0].Message != "hello" {
		t.Fatalf("Run = %v, %v", res, err)
	}
	if got, err, ok := Cached(src, light); !ok || err != nil || !reflect.DeepEqual(got, res) {
		t.Fatalf("Cached by key without the diffs = %v, %v, %v; want %v", got, err, ok, res)
	}
	other := light
	other.Key = "k2"
	if _, _, ok := Cached(src, other); ok {
		t.Error("another key hit")
	}
	retitled := light
	retitled.Title = "new title"
	if _, _, ok := Cached(src, retitled); ok {
		t.Error("another title hit")
	}
	unkeyed := light
	unkeyed.Key = ""
	if _, _, ok := Cached(src, unkeyed); ok {
		t.Error("Cached hit with no key")
	}
	if res, err := Run(context.Background(), src, Input{ID: "R1", Change: Change{Files: full.Files}}); err != nil || len(res.Requirements) != 0 {
		t.Errorf("unkeyed run without diffs = %v, %v; want its own result", res, err)
	}
}

// BenchmarkRunMemoHit is a memoized run on a review with a 1 MiB diff:
// what a page view costs once the script has judged the review.
func BenchmarkRunMemoHit(b *testing.B) {
	for _, keyed := range []bool{false, true} {
		b.Run(fmt.Sprint("keyed=", keyed), func(b *testing.B) {
			resetMemos()
			src := []byte("def review(r):\n    return []\n")
			lines := make([]string, 1024)
			for i := range lines {
				lines[i] = strings.Repeat("x", 1023)
			}
			in := Input{ID: "R1", Change: Change{Files: []File{{Path: "big", Status: StatusAdded}}, Diffs: map[string]Diff{"big": {Added: lines}}}}
			if keyed {
				in.Key = "k"
			}
			if _, err := Run(context.Background(), src, in); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if _, err := Run(context.Background(), src, in); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// TestResultGroups: a run lists every named group the script defines at
// its top level, used or not, and the named groups its requirements use;
// a group with no name is not listed.
func TestResultGroups(t *testing.T) {
	src := `
SEC = group("alice", "bob", name = "security")
PAY = group("carol", name = "payments")
ANON = group("dave")
def review(r):
    return [lgtms(1, by = SEC), any_of(lgtms(1, by = group("erin", name = "infra")), lgtms(1, by = ANON))]
`
	res := mustRun(t, src, Input{})
	want := []Group{
		{Name: "infra", Handles: []string{"erin"}},
		{Name: "payments", Handles: []string{"carol"}},
		{Name: "security", Handles: []string{"alice", "bob"}},
	}
	if !reflect.DeepEqual(res.Groups, want) {
		t.Errorf("groups = %s, want %s", js(res.Groups), js(want))
	}
	if g, ok := res.NamedGroup("payments"); !ok || g.Handles[0] != "carol" {
		t.Errorf("NamedGroup(payments) = %v, %v", g, ok)
	}
}
