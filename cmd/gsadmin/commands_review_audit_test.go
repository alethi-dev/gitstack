package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gsadmin/adminclient"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// runGsadmin runs the CLI in-process with stdout captured.
func runGsadmin(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	cmd := newCommand()
	cmd.Writer = &buf
	err := cmd.Run(context.Background(), append([]string{"gsadmin"}, args...))
	return buf.String(), err
}

func TestRenderReviewAuditListsForeignRefs(t *testing.T) {
	var buf bytes.Buffer
	renderReviewAudit(&buf, &adminstate.ReviewAuditReport{
		Namespace: "acme", Name: "api",
		AuditReport: store.AuditReport{
			Walked:      3,
			Invalid:     []store.AuditFinding{{ReviewID: "R3", Kind: store.AuditKindDecode, BlobSHA: "abcdef0123456789", Error: "invalid character"}},
			ForeignRefs: []string{"refs/pull/1/head"},
		},
	})
	out := buf.String()
	for _, want := range []string{"R3", "decode", "abcdef0", "invalid character", "foreign refs (1", "refs/pull/1/head"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestPruneInvalidReviewsYesMustMatchRepo(t *testing.T) {
	_, err := runGsadmin(t, "repo", "prune-invalid-reviews", "acme/api", "--yes", "acme/other")
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("err = %v; want the --yes mismatch refusal", err)
	}
}

func TestRenderPruneReportDistinguishesDryRun(t *testing.T) {
	rep := &adminclient.PruneInvalidReviewsReport{
		Repo: "acme/api", DryRun: true,
		Findings: []store.AuditFinding{{ReviewID: "R2", Kind: store.AuditKindValidation, Error: "base_sha bad"}},
		Refs:     []string{"refs/gitstack/reviews/R2/meta", "refs/reviews/R2/users/01J"},
	}
	var buf bytes.Buffer
	renderPruneReport(&buf, rep, "acme/api")
	out := buf.String()
	for _, want := range []string{"would delete 2 refs and 0 patchset rows for 1 findings", "R2", "base_sha bad", "would delete refs/reviews/R2/users/01J", "re-run with --yes acme/api"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry-run output missing %q:\n%s", want, out)
		}
	}

	rep.DryRun = false
	buf.Reset()
	renderPruneReport(&buf, rep, "acme/api")
	out = buf.String()
	if !strings.Contains(out, "deleted 2 refs") || strings.Contains(out, "would delete") || strings.Contains(out, "re-run") {
		t.Errorf("apply output should read as done:\n%s", out)
	}

	buf.Reset()
	renderPruneReport(&buf, &adminclient.PruneInvalidReviewsReport{Repo: "acme/api"}, "acme/api")
	if !strings.Contains(buf.String(), "nothing to prune") {
		t.Errorf("empty output:\n%s", buf.String())
	}
}

// Drift, where the records are not git refs, gets its own section; a
// record's version is shown whole.
func TestRenderReviewAuditShowsDrift(t *testing.T) {
	var buf bytes.Buffer
	renderReviewAudit(&buf, &adminstate.ReviewAuditReport{
		Namespace: "acme", Name: "api",
		AuditReport: store.AuditReport{
			Walked:  2,
			Invalid: []store.AuditFinding{{ReviewID: "R3", Kind: store.AuditKindValidation, BlobSHA: "v12345678", Error: "base sha bad"}},
			Drift: []store.AuditFinding{
				{Branch: "feat", Kind: store.AuditKindCatchUp, Error: "a push is owed a catch-up"},
				{ReviewID: "R2", Kind: store.AuditKindUnpinned, Patchset: 1, Error: "patchset 1 has no pin ref"},
			},
		},
	})
	out := buf.String()
	for _, want := range []string{"v12345678", "records out of step with git (2", "feat", "catch_up", "a push is owed a catch-up", "R2", "unpinned"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

// A prune that deletes records that are not git refs lists them.
func TestRenderPruneReportListsRecords(t *testing.T) {
	var buf bytes.Buffer
	renderPruneReport(&buf, &adminclient.PruneInvalidReviewsReport{
		Repo: "acme/api", DryRun: true, Records: []string{"R2"},
		Findings: []store.AuditFinding{{ReviewID: "R2", Kind: store.AuditKindValidation, Error: "base sha bad"}},
		Refs:     []string{"refs/gitstack/reviews/R2/patchsets/1"},
	}, "acme/api")
	out := buf.String()
	for _, want := range []string{"would delete 1 records, 1 refs and 0 patchset rows for 1 findings", "would delete record R2", "would delete refs/gitstack/reviews/R2/patchsets/1"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

// Only drift that puts data at risk fails the exit; manifest and catch-up
// drift is listed but exits 0, unless something else was found.
func TestAuditExit(t *testing.T) {
	drift := func(kinds ...string) *store.AuditReport {
		rep := &store.AuditReport{}
		for _, k := range kinds {
			rep.Drift = append(rep.Drift, store.AuditFinding{Kind: k})
		}
		return rep
	}
	for _, tc := range []struct {
		name string
		reps []*store.AuditReport
		want error
	}{
		{"clean", []*store.AuditReport{{}}, nil},
		{"manifest and catch-up drift", []*store.AuditReport{drift(store.AuditKindManifest, store.AuditKindCatchUp)}, nil},
		{"unpinned", []*store.AuditReport{drift(store.AuditKindManifest), drift(store.AuditKindUnpinned)}, errReviewAuditDrift},
		{"counter", []*store.AuditReport{drift(store.AuditKindCounter)}, errReviewAuditDrift},
		{"orphan pin", []*store.AuditReport{drift(store.AuditKindOrphanPin)}, errReviewAuditDrift},
		{"invalid record", []*store.AuditReport{drift(store.AuditKindOrphanPin), {Invalid: []store.AuditFinding{{ReviewID: "R1"}}}}, errReviewAuditFindings},
		{"foreign ref", []*store.AuditReport{{ForeignRefs: []string{"refs/pull/1/head"}}}, errReviewAuditFindings},
	} {
		if got := auditExit(tc.reps...); !errors.Is(got, tc.want) && got != tc.want {
			t.Errorf("%s: exit %v; want %v", tc.name, got, tc.want)
		}
	}
}
