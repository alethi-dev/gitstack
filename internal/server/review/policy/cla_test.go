package policy

import (
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// policy.toml's cla key names the contributor agreement a lane's land
// asks for; a bad path makes the whole policy invalid, like any bad key.
func TestFileCLA(t *testing.T) {
	f, err := FileFromBodies([]byte(`cla = "CLA.md"`+"\n"), nil, unlinkedRepo)
	if err != nil || f.Invalid != nil || f.CLA != "CLA.md" {
		t.Fatalf("FileFromBodies = %+v, %v; want cla CLA.md", f, err)
	}
	if f, _ := FileFromBodies([]byte("[approvals]\nmin_lgtms = 1\n"), nil, unlinkedRepo); f.CLA != "" {
		t.Fatalf("no cla key read as %q", f.CLA)
	}
	for _, bad := range []string{`""`, `"/CLA.md"`, `"../CLA.md"`, `"docs/../CLA.md"`, `"docs/"`, `"a\\b"`} {
		if f, _ := FileFromBodies([]byte("cla = "+bad+"\n"), nil, unlinkedRepo); f.Invalid == nil || f.CLA != "" {
			t.Errorf("cla = %s: Invalid %v, CLA %q; want invalid", bad, f.Invalid, f.CLA)
		}
	}
	if got := CLAPath([]byte(`cla = "legal/CLA.md"` + "\n")); got != "legal/CLA.md" {
		t.Errorf("CLAPath = %q", got)
	}
	if got := CLAPath([]byte("not toml [")); got != "" {
		t.Errorf("CLAPath of an invalid file = %q", got)
	}
	if !NeedsChangedFiles([]byte(`cla = "CLA.md"`+"\n")) || NeedsChangedFiles([]byte("[approvals]\nmin_lgtms = 1\n")) {
		t.Error("NeedsChangedFiles does not follow the cla key")
	}
}

// The CLA file is owner-controlled: a review that changes it needs an
// owner's LGTM, like a change to policy.toml, and a review whose files
// could not be listed is held to that too.
func TestEvaluateApprovalsCLAFileIsOwnerControlled(t *testing.T) {
	f := DefaultFile()
	f.Approvals = Approvals{MinLGTMs: 1}
	f.CLA = "CLA.md"
	in := func(files func() ([]string, error), reviewers ...string) ApprovalInput {
		return ApprovalInput{Repo: approvalsRepo, Review: &store.Review{ReviewID: "R1", AuthorULID: "author"},
			LGTMs: lgtms(reviewers...), ResolveUser: resolveTest, ChangedFiles: files}
	}
	files := func(names ...string) func() ([]string, error) { return func() ([]string, error) { return names, nil } }
	writer := &Approver{ULID: "author"}
	if st, _ := EvaluateApprovals(f, in(files("CLA.md", "main.go"), "w1"), writer); st.Code != CodeOwnersApproval || !st.OwnerLGTMNeeded {
		t.Errorf("a change to the CLA with a writer's LGTM = %+v; want an owner's LGTM needed", st)
	}
	if st, _ := EvaluateApprovals(f, in(files("CLA.md"), "boss"), writer); !st.Approved() {
		t.Errorf("a change to the CLA with an owner's LGTM = %+v; want approved", st)
	}
	if st, _ := EvaluateApprovals(f, in(files("main.go"), "w1"), writer); !st.Approved() {
		t.Errorf("a change elsewhere = %+v; want approved", st)
	}
	failed := func() ([]string, error) { return nil, errors.New("boom") }
	if st, _ := EvaluateApprovals(f, in(failed, "w1"), writer); !st.OwnerLGTMNeeded {
		t.Errorf("unknown files = %+v; want an owner's LGTM needed", st)
	}
	none := DefaultFile()
	none.Approvals = Approvals{MinLGTMs: 1}
	if st, _ := EvaluateApprovals(none, in(files("CLA.md"), "w1"), writer); !st.Approved() {
		t.Errorf("no cla key, CLA.md changed = %+v; want approved", st)
	}
}
