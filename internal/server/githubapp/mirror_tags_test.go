package githubapp

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// RecordTags records a tag conflict as a failing row, clears it once the
// two sides agree, drops it once GitHub lacks the tag, and adds no row for
// a tag that was never in conflict.
func TestRecordTags(t *testing.T) {
	m, rec, _, _, base := leaseRepo(t)
	ctx := context.Background()
	gh, local := "1111111111111111111111111111111111111111", base
	record := func(acts ...gitserver.TagAction) { m.RecordTags(ctx, rec, acts, m.MarkOutcomes(ctx, rec)) }

	record(gitserver.TagAction{Tag: "v1", Local: base, GitHub: base, Action: gitserver.TagCreated})
	if st, ok := refRow(t, m, "refs/tags/v1"); ok {
		t.Fatalf("a tag in sync got a row: %+v", st)
	}

	record(gitserver.TagAction{Tag: "v2", Local: local, GitHub: gh, Action: gitserver.TagConflict})
	st, ok := refRow(t, m, "refs/tags/v2")
	if !ok || st.SHA != gh || !IsTagConflict(st.Error) {
		t.Fatalf("conflict row = %+v (found %v); want GitHub's %s and a tag conflict", st, ok, gh)
	}
	if want := TagConflictError("v2", gh, local); st.Error != want {
		t.Errorf("error = %q; want %q", st.Error, want)
	}

	// GitHub's copy is deleted and GitStack's pushed: in sync, row cleared.
	record(gitserver.TagAction{Tag: "v2", Local: local, GitHub: local, Action: gitserver.TagUpToDate})
	if st, _ := refRow(t, m, "refs/tags/v2"); st.Error != "" || st.SHA != local {
		t.Fatalf("row after agreeing = %+v; want clean at %s", st, local)
	}

	// A conflict, then GitHub deletes its tag: the row goes.
	record(gitserver.TagAction{Tag: "v3", Local: local, GitHub: gh, Action: gitserver.TagConflict})
	record(gitserver.TagAction{Tag: "v3", Local: local, Action: gitserver.TagLocalOnly})
	if st, ok := refRow(t, m, "refs/tags/v3"); ok {
		t.Fatalf("conflict row survived GitHub's delete: %+v", st)
	}
	// A clean row (the outbound mirror's) is not dropped for local-only.
	record(gitserver.TagAction{Tag: "v2", Local: local, Action: gitserver.TagLocalOnly})
	if _, ok := refRow(t, m, "refs/tags/v2"); !ok {
		t.Fatal("local-only dropped a row that was no conflict")
	}
}
