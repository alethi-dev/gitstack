package policy

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The cast: owner (repo owner), boss (owner collaborator), w1..w3
// (writers), rd (reader), and an author who is a writer.
var approvalsRepo = &registry.Repo{
	OwnerULID:    "owner",
	OwnerCollabs: []string{"boss"},
	WriteCollabs: []string{"author", "w1", "w2", "w3"},
	ReadCollabs:  []string{"rd"},
}

var handles = map[string]string{"owner": "owner", "boss": "boss", "author": "author", "w1": "dev1", "w2": "dev2", "w3": "dev3", "rd": "reader"}

func resolveTest(entry string) (string, string, bool) {
	if h, ok := handles[entry]; ok {
		return entry, h, true
	}
	for ulid, h := range handles {
		if strings.EqualFold(h, entry) {
			return ulid, h, true
		}
	}
	return "", "", false
}

func lgtms(reviewers ...string) map[string]projection.LGTM {
	m := map[string]projection.LGTM{}
	for _, r := range reviewers {
		status := "active"
		if name, ok := strings.CutPrefix(r, "-"); ok {
			r, status = name, "withdrawn"
		}
		m[r] = projection.LGTM{Reviewer: r, Status: status}
	}
	return m
}

func touches(v bool) func() (bool, error) { return func() (bool, error) { return v, nil } }

func TestEvaluateApprovals(t *testing.T) {
	writer := &Approver{ULID: "author"}
	owner := &Approver{ULID: "owner"}
	admin := &Approver{ULID: "someone", IsAdmin: true}
	def := DefaultFile()
	withApprovals := func(a Approvals) File { f := DefaultFile(); f.Approvals = a; f.HasApprovals = true; return f }
	one := withApprovals(Approvals{MinLGTMs: 1, OwnersBypass: true})
	two := withApprovals(Approvals{MinLGTMs: 2, OwnersBypass: true})
	strict := withApprovals(Approvals{MinLGTMs: 1, RequireRequestedReviewers: true, OwnersBypass: false})
	zero := withApprovals(Approvals{MinLGTMs: 0, OwnersBypass: true})
	invalid := DefaultFile()
	invalid.Invalid = errors.New(".gitstack/policy.toml: unknown key approvals.min_lgtm")

	for _, tt := range []struct {
		name      string
		file      File
		lgtms     map[string]projection.LGTM
		requested []string
		touches   bool
		caller    *Approver
		code      string
		bypassed  bool
		have      int
		waiting   []string
		ownerNeed bool
	}{
		// No file: no LGTM needed, owners bypass, policy files still need an owner.
		{name: "default: writer lands own review", file: def, caller: writer},
		{name: "default: automerge lands with no LGTM", file: def, caller: nil},
		{name: "default: LGTMs still counted", file: def, lgtms: lgtms("w1", "rd"), caller: writer, have: 1},
		{name: "default: owner bypasses", file: def, caller: owner, bypassed: true},
		{name: "default: policy change needs owner LGTM", file: def, lgtms: lgtms("w1"), touches: true, caller: writer, have: 1, code: CodeOwnersApproval, ownerNeed: true},
		{name: "default: policy change with owner LGTM", file: def, lgtms: lgtms("boss"), touches: true, caller: writer, have: 1},

		// min_lgtms = 1: the rule before the default dropped to 0.
		{name: "one: writer, no LGTM", file: one, caller: writer, code: CodeNoLGTM},
		{name: "one: writer, one LGTM", file: one, lgtms: lgtms("w1"), caller: writer, have: 1},
		{name: "one: author LGTM does not count", file: one, lgtms: lgtms("author"), caller: writer, code: CodeNoLGTM},
		{name: "one: reader LGTM does not count", file: one, lgtms: lgtms("rd"), caller: writer, code: CodeNoLGTM},
		{name: "one: withdrawn LGTM does not count", file: one, lgtms: lgtms("-w1"), caller: writer, code: CodeNoLGTM},
		{name: "one: owner bypasses", file: one, caller: owner, bypassed: true},
		{name: "one: owner bypasses a policy change", file: one, touches: true, caller: owner, bypassed: true},
		{name: "one: requested reviewers do not gate", file: one, lgtms: lgtms("w1"), requested: []string{"w2"}, caller: writer, have: 1},
		{name: "one: policy change needs owner LGTM", file: one, lgtms: lgtms("w1"), touches: true, caller: writer, have: 1, code: CodeOwnersApproval, ownerNeed: true},
		{name: "one: policy change with owner LGTM", file: one, lgtms: lgtms("boss"), touches: true, caller: writer, have: 1},
		{name: "one: automerge has no bypass", file: one, caller: nil, code: CodeNoLGTM},
		{name: "one: automerge with LGTM", file: one, lgtms: lgtms("owner"), caller: nil, have: 1},

		// min_lgtms = 2.
		{name: "two: one LGTM", file: two, lgtms: lgtms("w1"), caller: writer, have: 1, code: CodeNoLGTM},
		{name: "two: two LGTMs", file: two, lgtms: lgtms("w1", "boss"), caller: writer, have: 2},
		{name: "two: automerge one LGTM", file: two, lgtms: lgtms("w1"), caller: nil, have: 1, code: CodeNoLGTM},
		{name: "two: owner still bypasses", file: two, caller: owner, bypassed: true},

		// min_lgtms = 0.
		{name: "zero: writer lands own review", file: zero, caller: writer},
		{name: "zero: policy change still needs owner", file: zero, touches: true, caller: writer, code: CodeOwnersApproval, ownerNeed: true},

		// require_requested_reviewers, owners_bypass = false.
		{name: "strict: waiting on requested writer by handle", file: strict, lgtms: lgtms("w1"), requested: []string{"dev2"}, caller: writer, have: 1, code: CodeReviewersPending, waiting: []string{"dev2"}},
		{name: "strict: requested writer by ULID approved", file: strict, lgtms: lgtms("w2"), requested: []string{"w2"}, caller: writer, have: 1},
		{name: "strict: handle case-insensitive", file: strict, lgtms: lgtms("w2"), requested: []string{"DEV2"}, caller: writer, have: 1},
		{name: "strict: reader, unknown, author, dupes skipped", file: strict, lgtms: lgtms("w1"), requested: []string{"reader", "ghost", "author", "w1", "dev1"}, caller: writer, have: 1},
		{name: "strict: withdrawn requested LGTM waits", file: strict, lgtms: lgtms("w1", "-w2"), requested: []string{"w2", "w3"}, caller: writer, have: 1, code: CodeReviewersPending, waiting: []string{"dev2", "dev3"}},
		{name: "strict: no LGTM and waiting reports both", file: strict, requested: []string{"w2"}, caller: writer, code: CodeNoLGTM, waiting: []string{"dev2"}},
		{name: "strict: owner needs an LGTM", file: strict, caller: owner, code: CodeNoLGTM},
		{name: "strict: owner with LGTM", file: strict, lgtms: lgtms("w1"), caller: owner, have: 1},
		{name: "strict: owner's own policy change needs another owner", file: strict, lgtms: lgtms("w1"), touches: true, caller: owner, have: 1, code: CodeOwnersApproval, ownerNeed: true},
		{name: "strict: owner's LGTM on own review does not count as owner LGTM", file: withApprovals(Approvals{MinLGTMs: 0}), lgtms: lgtms("owner"), touches: true, caller: owner, code: CodeOwnersApproval, ownerNeed: true},
		{name: "strict: site admin keeps bypass", file: strict, caller: admin, bypassed: true},
		{name: "strict: automerge waits on requested", file: strict, lgtms: lgtms("w1"), requested: []string{"w3"}, caller: nil, have: 1, code: CodeReviewersPending, waiting: []string{"dev3"}},

		// Invalid file.
		{name: "invalid: writer refused", file: invalid, lgtms: lgtms("w1", "w2"), caller: writer, code: CodePolicyInvalid},
		{name: "invalid: automerge refused", file: invalid, lgtms: lgtms("w1", "w2"), caller: nil, code: CodePolicyInvalid},
		{name: "invalid: owner lands under defaults", file: invalid, caller: owner, bypassed: true},
		{name: "invalid: admin lands under defaults", file: invalid, caller: admin, bypassed: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			author := "author"
			if tt.caller != nil && tt.caller.ULID == "owner" {
				author = "owner"
			}
			rev := &store.Review{ReviewID: "R1", AuthorULID: author, ReviewerULIDs: tt.requested}
			in := ApprovalInput{Repo: approvalsRepo, Review: rev, LGTMs: tt.lgtms, ResolveUser: resolveTest, TouchesPolicy: touches(tt.touches)}
			got, err := EvaluateApprovals(tt.file, in, tt.caller)
			if err != nil {
				t.Fatal(err)
			}
			if got.Code != tt.code || got.Bypassed != tt.bypassed || got.OwnerLGTMNeeded != tt.ownerNeed || !reflect.DeepEqual(got.Waiting, tt.waiting) {
				t.Fatalf("status = %+v; want code %q bypassed %v waiting %v ownerNeed %v", got, tt.code, tt.bypassed, tt.waiting, tt.ownerNeed)
			}
			if tt.code != CodePolicyInvalid && got.LGTMs != tt.have {
				t.Fatalf("LGTMs = %d; want %d", got.LGTMs, tt.have)
			}
			if got.Approved() != (tt.code == "") {
				t.Fatalf("Approved() = %v with code %q", got.Approved(), got.Code)
			}
		})
	}
}

// Unmeetable: what the review lacks can come only from its author, so it
// can't be approved as the repo stands.
func TestEvaluateApprovalsUnmeetable(t *testing.T) {
	solo := &registry.Repo{OwnerULID: "owner", WriteCollabs: []string{"w1"}, ReadCollabs: []string{"rd"}}
	withMin := func(n int) File { f := DefaultFile(); f.Approvals.MinLGTMs = n; f.HasApprovals = true; return f }
	for _, tt := range []struct {
		name    string
		repo    *registry.Repo
		file    File
		author  string
		lgtms   map[string]projection.LGTM
		touches bool
		want    bool
	}{
		{"sole owner's policy change", solo, DefaultFile(), "owner", nil, true, true},
		{"policy change, another owner exists", approvalsRepo, DefaultFile(), "owner", nil, true, false},
		{"writer's policy change, the owner can approve", solo, DefaultFile(), "w1", nil, true, false},
		{"one LGTM, a writer left to give it", solo, withMin(1), "owner", nil, false, false},
		{"two LGTMs, one writer left", solo, withMin(2), "owner", nil, false, true},
		{"two LGTMs, one given, one owner left", solo, withMin(2), "author", lgtms("w1"), false, false},
		{"a reader's LGTM does not make it reachable", solo, withMin(2), "owner", lgtms("rd"), false, true},
		{"approved", solo, withMin(1), "owner", lgtms("w1"), false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in := ApprovalInput{Repo: tt.repo, Review: &store.Review{AuthorULID: tt.author}, LGTMs: tt.lgtms, TouchesPolicy: touches(tt.touches)}
			st, err := EvaluateApprovals(tt.file, in, nil)
			if err != nil {
				t.Fatal(err)
			}
			if st.Unmeetable != tt.want {
				t.Fatalf("Unmeetable = %v; want %v (status %+v)", st.Unmeetable, tt.want, st)
			}
		})
	}
}

func TestEvaluateApprovalsSkipsTouchesWhenBypassed(t *testing.T) {
	called := false
	in := ApprovalInput{Repo: approvalsRepo, Review: &store.Review{AuthorULID: "owner"},
		TouchesPolicy: func() (bool, error) { called = true; return true, nil }}
	if st, err := EvaluateApprovals(DefaultFile(), in, &Approver{ULID: "owner"}); err != nil || !st.Bypassed {
		t.Fatalf("owner = %+v, %v; want bypassed", st, err)
	}
	if called {
		t.Fatal("TouchesPolicy called for a bypassed owner")
	}
	in.TouchesPolicy = func() (bool, error) { return false, errors.New("boom") }
	if _, err := EvaluateApprovals(DefaultFile(), in, nil); err == nil {
		t.Fatal("TouchesPolicy error swallowed")
	}
}

// Bypasses is the evaluator's bypass rule on its own, for the surfaces that
// tell a viewer they may land past an unmet policy.
func TestBypasses(t *testing.T) {
	off := DefaultFile()
	off.Approvals.OwnersBypass = false
	invalid := off
	invalid.Invalid = errors.New("bad toml")
	unavailable := UnavailableFile(errors.New("git failed"))
	owner, collab, writer := &Approver{ULID: "owner"}, &Approver{ULID: "boss"}, &Approver{ULID: "author"}
	admin := &Approver{ULID: "someone", IsAdmin: true}
	for _, tt := range []struct {
		name   string
		f      File
		caller *Approver
		want   bool
	}{
		{"owner, default", DefaultFile(), owner, true},
		{"owner collaborator, default", DefaultFile(), collab, true},
		{"writer", DefaultFile(), writer, false},
		{"automerge", DefaultFile(), nil, false},
		{"owner, bypass off", off, owner, false},
		{"admin, bypass off", off, admin, true},
		{"owner, invalid policy", invalid, owner, true},
		{"owner, unreadable policy", unavailable, owner, false},
		{"admin, unreadable policy", unavailable, admin, false},
	} {
		if got := Bypasses(tt.f, approvalsRepo, tt.caller); got != tt.want {
			t.Errorf("%s: Bypasses = %v; want %v", tt.name, got, tt.want)
		}
	}
}

func TestApprovalStatusText(t *testing.T) {
	for _, tt := range []struct {
		name    string
		st      ApprovalStatus
		summary string
		message string
		action  string
	}{
		{"default no LGTM", ApprovalStatus{Code: CodeNoLGTM, Needed: 1},
			"needs an LGTM", "no active LGTM from a writer or owner", "ask a writer or owner to lgtm"},
		{"one of two", ApprovalStatus{Code: CodeNoLGTM, LGTMs: 1, Needed: 2},
			"needs 1 more LGTM (1 of 2)", "needs 1 more LGTM from a writer or owner (has 1 of 2)", "ask a writer or owner to lgtm"},
		{"none of three and waiting", ApprovalStatus{Code: CodeNoLGTM, Needed: 3, Waiting: []string{"dev2"}},
			"needs 3 more LGTMs (0 of 3); waiting on dev2", "needs 3 more LGTMs from a writer or owner (has 0 of 3); waiting on dev2", "ask a writer or owner to lgtm"},
		{"waiting", ApprovalStatus{Code: CodeReviewersPending, LGTMs: 1, Needed: 1, Waiting: []string{"dev2", "dev3"}},
			"waiting on dev2, dev3", "waiting on requested reviewers: dev2, dev3", "ask dev2, dev3 to lgtm, or remove them as reviewers"},
		{"waiting and owner", ApprovalStatus{Code: CodeReviewersPending, LGTMs: 1, Needed: 1, Waiting: []string{"dev2"}, OwnerLGTMNeeded: true},
			"waiting on dev2; needs an owner's LGTM", "waiting on requested reviewers: dev2; needs an owner's LGTM", "ask dev2 to lgtm, or remove them as reviewers"},
		{"owner", ApprovalStatus{Code: CodeOwnersApproval, LGTMs: 1, Needed: 1, OwnerLGTMNeeded: true},
			"needs an owner's LGTM", "changes to owner-controlled .gitstack policy require an owner LGTM", "ask a repo owner to lgtm"},
		{"owner, lane", ApprovalStatus{Code: CodeOwnersApproval, LGTMs: 1, Needed: 1, OwnerLGTMNeeded: true, PolicyFileChange: true, Lane: true},
			"needs an owner's LGTM", "changes to owner-controlled .gitstack policy or .github from a contributor's lane require an owner LGTM", "ask a repo owner to lgtm"},
		{"invalid", ApprovalStatus{Code: CodePolicyInvalid, Invalid: ".gitstack/policy.toml: unknown key x"},
			"the landing policy is invalid", ".gitstack/policy.toml: unknown key x; only a repo owner can land until it is fixed", "ask a repo owner to land a fix to .gitstack/policy.toml"},
		{"approved", ApprovalStatus{LGTMs: 2, Needed: 2}, "", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.st.Summary(); got != tt.summary {
				t.Errorf("Summary = %q; want %q", got, tt.summary)
			}
			if got := tt.st.Message(); got != tt.message {
				t.Errorf("Message = %q; want %q", got, tt.message)
			}
			if got := tt.st.RequiredAction(); got != tt.action {
				t.Errorf("RequiredAction = %q; want %q", got, tt.action)
			}
			for _, s := range []string{tt.st.Summary(), tt.st.Message(), tt.st.RequiredAction()} {
				if strings.ContainsRune(s, '—') {
					t.Errorf("em dash in %q", s)
				}
			}
		})
	}
	d := ApprovalStatus{Code: CodeReviewersPending, LGTMs: 1, Needed: 2, Waiting: []string{"dev2"}}.Details()
	if d["lgtms"] != 1 || d["lgtms_needed"] != 2 || !reflect.DeepEqual(d["waiting_on"], []string{"dev2"}) || d["owner_lgtm_needed"] != false {
		t.Fatalf("Details = %v", d)
	}
}

func TestEvaluateApprovalsUnavailablePolicyBlocksEveryone(t *testing.T) {
	f := UnavailableFile(errors.New("git: not a repository"))
	if !f.Checks.Enabled {
		t.Fatal("an unreadable policy must leave checks failing closed")
	}
	in := ApprovalInput{Repo: approvalsRepo, Review: &store.Review{AuthorULID: "author"}, LGTMs: lgtms("w1", "w2")}
	for _, caller := range []*Approver{nil, {ULID: "author"}, {ULID: "owner"}, {ULID: "x", IsAdmin: true}} {
		st, err := EvaluateApprovals(f, in, caller)
		if err != nil || st.Code != CodePolicyUnavailable || st.Summary() != "can't read the landing policy, try again" {
			t.Fatalf("caller %+v: status %+v, %v; want policy_unavailable", caller, st, err)
		}
	}
}

// The [[approvals.rules]] cases: each changed file takes the last rule
// matching it (else the top level), the review needs the most any file
// needs, and an owner when any file's rule says so.
func TestEvaluateApprovalsPathRules(t *testing.T) {
	writer := &Approver{ULID: "author"}
	owner := &Approver{ULID: "owner"}
	f := DefaultFile()
	f.HasApprovals = true
	f.Approvals = Approvals{MinLGTMs: 1, OwnersBypass: true}
	f.ApprovalRules = []ApprovalRule{
		{Paths: []string{"docs/**", "CHANGELOG.md"}, MinLGTMs: 0},
		{Paths: []string{"internal/server/review/**"}, MinLGTMs: 2, OwnerLGTM: true},
		// Later rules win: the review engine's tests need only one.
		{Paths: []string{"internal/server/review/**/*_test.go"}, MinLGTMs: 1},
		{Paths: []string{"ops/**"}, MinLGTMs: 3},
	}
	files := func(fs ...string) func() ([]string, error) { return func() ([]string, error) { return fs, nil } }
	failed := func() ([]string, error) { return nil, errors.New("git diff: boom") }

	for _, tt := range []struct {
		name      string
		files     func() ([]string, error)
		lgtms     map[string]projection.LGTM
		touches   bool
		caller    *Approver
		code      string
		needed    int
		rule      string
		ownerNeed bool
		ownerRule string
		unknown   bool
		bypassed  bool
		summary   string
	}{
		{name: "docs only lands with no LGTM", files: files("docs/a.md", "docs/x/b.md", "CHANGELOG.md"), caller: writer, needed: 0, rule: "docs/**"},
		{name: "unmatched file takes the default", files: files("main.go"), caller: writer, code: CodeNoLGTM, needed: 1, summary: "needs an LGTM"},
		{name: "docs plus code takes the max", files: files("docs/a.md", "main.go"), caller: writer, code: CodeNoLGTM, needed: 1, summary: "needs an LGTM"},
		{name: "no changed files takes the default", files: files(), caller: writer, code: CodeNoLGTM, needed: 1},
		{name: "guarded path needs two and an owner", files: files("docs/a.md", "internal/server/review/policy/approvals.go"), lgtms: lgtms("w1"), caller: writer,
			code: CodeNoLGTM, needed: 2, rule: "internal/server/review/**", ownerNeed: true, ownerRule: "internal/server/review/**",
			summary: "needs 1 more LGTM (1 of 2, internal/server/review/**); needs an owner's LGTM (internal/server/review/**)"},
		{name: "two writers still need an owner", files: files("internal/server/review/store/a.go"), lgtms: lgtms("w1", "w2"), caller: writer,
			code: CodeOwnersApproval, needed: 2, rule: "internal/server/review/**", ownerNeed: true, ownerRule: "internal/server/review/**",
			summary: "needs an owner's LGTM (internal/server/review/**)"},
		{name: "owner LGTM counts toward the two", files: files("internal/server/review/store/a.go"), lgtms: lgtms("w1", "boss"), caller: writer,
			needed: 2, rule: "internal/server/review/**"},
		{name: "last match wins", files: files("internal/server/review/store/a_test.go"), caller: writer,
			code: CodeNoLGTM, needed: 1, rule: "internal/server/review/**/*_test.go", summary: "needs an LGTM (internal/server/review/**/*_test.go)"},
		{name: "max across files names the deciding rule", files: files("internal/server/review/store/a_test.go", "ops/deploy.sh", "main.go"), lgtms: lgtms("w1"), caller: writer,
			code: CodeNoLGTM, needed: 3, rule: "ops/**", summary: "needs 2 more LGTMs (1 of 3, ops/**)"},
		{name: "rename out of a guarded dir is guarded", files: files("internal/server/review/old.go", "pkg/new.go"), lgtms: lgtms("w1", "boss"), caller: writer,
			needed: 2, rule: "internal/server/review/**"},
		{name: "diff failure applies the strictest rule", files: failed, lgtms: lgtms("w1"), caller: writer,
			code: CodeNoLGTM, needed: 3, ownerNeed: true, unknown: true,
			summary: "needs 2 more LGTMs (1 of 3, changed files unknown); needs an owner's LGTM (changed files unknown)"},
		{name: "no file lister is unknown too", files: nil, lgtms: lgtms("w1", "w2", "boss"), caller: writer, needed: 3, unknown: true},
		{name: "policy file change keeps its own owner reason", files: files(".gitstack/policy.toml", "internal/server/review/a.go"), lgtms: lgtms("w1", "w2"), touches: true, caller: writer,
			code: CodeOwnersApproval, needed: 2, rule: "internal/server/review/**", ownerNeed: true, summary: "needs an owner's LGTM"},
		{name: "owner bypasses rules", files: files("ops/x"), caller: owner, needed: 3, rule: "ops/**", bypassed: true},
		{name: "automerge has no bypass", files: files("ops/x"), lgtms: lgtms("w1", "w2"), caller: nil, code: CodeNoLGTM, needed: 3, rule: "ops/**"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			author := "author"
			if tt.caller != nil && tt.caller.ULID == "owner" {
				author = "owner"
			}
			in := ApprovalInput{Repo: approvalsRepo, Review: &store.Review{ReviewID: "R1", AuthorULID: author}, LGTMs: tt.lgtms,
				ResolveUser: resolveTest, TouchesPolicy: touches(tt.touches), ChangedFiles: tt.files}
			got, err := EvaluateApprovals(f, in, tt.caller)
			if err != nil {
				t.Fatal(err)
			}
			if got.Code != tt.code || got.Needed != tt.needed || got.Rule != tt.rule || got.OwnerLGTMNeeded != tt.ownerNeed ||
				got.OwnerRule != tt.ownerRule || got.FilesUnknown != tt.unknown || got.Bypassed != tt.bypassed {
				t.Fatalf("status = %+v; want code %q needed %d rule %q ownerNeed %v ownerRule %q unknown %v bypassed %v",
					got, tt.code, tt.needed, tt.rule, tt.ownerNeed, tt.ownerRule, tt.unknown, tt.bypassed)
			}
			if tt.summary != "" && got.Summary() != tt.summary {
				t.Fatalf("Summary = %q; want %q", got.Summary(), tt.summary)
			}
		})
	}
}

// Rules only matter for a valid policy: an invalid one held to the
// defaults for an owner never lists files, and a policy without rules
// never asks for them.
func TestEvaluateApprovalsListsFilesOnlyForRules(t *testing.T) {
	called := false
	in := ApprovalInput{Repo: approvalsRepo, Review: &store.Review{AuthorULID: "author"}, LGTMs: lgtms("w1"),
		ChangedFiles: func() ([]string, error) { called = true; return nil, errors.New("boom") }}
	one := DefaultFile()
	one.Approvals = Approvals{MinLGTMs: 1}
	if st, _ := EvaluateApprovals(one, in, nil); !st.Approved() || called || st.FilesUnknown {
		t.Fatalf("no rules: %+v, called %v", st, called)
	}
	invalid := DefaultFile()
	invalid.Invalid = errors.New("bad")
	invalid.ApprovalRules = []ApprovalRule{{Paths: []string{"**"}, MinLGTMs: 5}}
	if st, _ := EvaluateApprovals(invalid, in, &Approver{ULID: "owner"}); !st.Bypassed || called || st.Needed != 0 {
		t.Fatalf("invalid, owner: %+v, called %v", st, called)
	}
}

func TestApprovalStatusRuleText(t *testing.T) {
	for _, tt := range []struct {
		name             string
		st               ApprovalStatus
		summary, message string
	}{
		{"rule, none of one", ApprovalStatus{Code: CodeNoLGTM, Needed: 1, Rule: "src/**"},
			"needs an LGTM (src/**)", "no active LGTM from a writer or owner (src/**)"},
		{"rule, one of two", ApprovalStatus{Code: CodeNoLGTM, LGTMs: 1, Needed: 2, Rule: "src/**"},
			"needs 1 more LGTM (1 of 2, src/**)", "needs 1 more LGTM from a writer or owner (has 1 of 2, src/**)"},
		{"owner rule", ApprovalStatus{Code: CodeOwnersApproval, LGTMs: 2, Needed: 2, OwnerLGTMNeeded: true, OwnerRule: "src/**"},
			"needs an owner's LGTM (src/**)", "changes to src/** require an owner LGTM"},
		{"policy file", ApprovalStatus{Code: CodeOwnersApproval, LGTMs: 1, Needed: 1, OwnerLGTMNeeded: true, PolicyFileChange: true, FilesUnknown: true},
			"needs an owner's LGTM", "changes to owner-controlled .gitstack policy require an owner LGTM"},
		{"unknown files, owner", ApprovalStatus{Code: CodeOwnersApproval, LGTMs: 3, Needed: 3, OwnerLGTMNeeded: true, FilesUnknown: true},
			"needs an owner's LGTM (changed files unknown)", "can't list the review's changed files, so the strictest path rule applies and it requires an owner LGTM"},
		{"unknown files, lgtms", ApprovalStatus{Code: CodeNoLGTM, Needed: 3, FilesUnknown: true},
			"needs 3 more LGTMs (0 of 3, changed files unknown)", "needs 3 more LGTMs from a writer or owner (has 0 of 3, changed files unknown)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.st.Summary(); got != tt.summary {
				t.Errorf("Summary = %q; want %q", got, tt.summary)
			}
			if got := tt.st.Message(); got != tt.message {
				t.Errorf("Message = %q; want %q", got, tt.message)
			}
		})
	}
	d := ApprovalStatus{Code: CodeOwnersApproval, Needed: 2, Rule: "a/**", OwnerRule: "b/**", FilesUnknown: false}.Details()
	if d["lgtm_rule"] != "a/**" || d["owner_lgtm_rule"] != "b/**" || d["changed_files_unknown"] != nil {
		t.Fatalf("Details = %v", d)
	}
	if d := (ApprovalStatus{FilesUnknown: true}).Details(); d["changed_files_unknown"] != true {
		t.Fatalf("Details = %v", d)
	}
}

// TestApprovers lists who the policy counts an LGTM from: owner, owner
// collaborators, writers, then org members, once each, and never a reader.
func TestApprovers(t *testing.T) {
	got := Approvers(approvalsRepo, nil)
	want := []string{"owner", "boss", "author", "w1", "w2", "w3"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Approvers = %v; want %v", got, want)
	}
	dup := &registry.Repo{OwnerULID: "o", OwnerCollabs: []string{"o", "b"}, WriteCollabs: []string{"b", ""}}
	if got := Approvers(dup, []string{"m", "b", "o", ""}); !reflect.DeepEqual(got, []string{"o", "b", "m"}) {
		t.Errorf("Approvers with repeats = %v; want [o b m]", got)
	}
	if got := Approvers(nil, []string{"m"}); got != nil {
		t.Errorf("Approvers(nil) = %v; want nil", got)
	}
	in := ApprovalInput{Repo: approvalsRepo, OrgMembers: []string{"m1"}}
	for _, ulid := range Approvers(approvalsRepo, in.OrgMembers) {
		if !in.counts(ulid) {
			t.Errorf("%s is listed but its LGTM would not count", ulid)
		}
	}
}
