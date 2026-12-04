package views

import (
	"bytes"
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
)

func renderAdminStorage(t *testing.T, d AdminStorageData) htmltest.Node {
	t.Helper()
	var buf bytes.Buffer
	head := AdminHeader{Rail: []SettingsRailItem{{Key: "storage", Label: "Storage", Href: "/admin/storage", Status: "cache 1% of budget", Tone: ToneGray}}}
	if err := AdminStoragePage(head, d).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	return htmltest.Parse(t, buf.String())
}

// TestAdminStorageProblemLabels pins the Problems cell: a toned label is
// a kit chip, its data token bold; an untoned one is plain text with its
// data in mono; none is a dash. The cell never truncates, and the full
// text is its tooltip.
func TestAdminStorageProblemLabels(t *testing.T) {
	rows := []AdminStorageRow{
		{Namespace: "dev", Name: "site", URL: "/admin/storage/dev/site", State: "matching"},
		{Namespace: "dev", Name: "api", URL: "/admin/storage/dev/api", State: "mismatched", ProblemKind: "check_failed", ProblemTone: "red",
			Problem: []SettingsRailPart{{Text: "Check failed"}}, ProblemTitle: "connectivity check: missing blob"},
		{Namespace: "dev", Name: "web", URL: "/admin/storage/dev/web", State: "behind", ProblemKind: "pushes_waiting", ProblemTone: "amber",
			Problem: []SettingsRailPart{{Text: "2", Strong: true}, {Text: "pushes waiting"}}},
		{ID: "01GONE", State: "deleted", ProblemKind: "purge_waiting",
			Problem: []SettingsRailPart{{Text: "Purge"}, {Text: "Dec 7", Strong: true}}, ProblemTitle: "Purge after 2026-12-07T03:31:31Z"},
	}
	doc := renderAdminStorage(t, AdminStorageData{Rows: rows, Total: len(rows)})
	for repo, want := range map[string]string{"dev/site": "-", "dev/api": "Check failed", "dev/web": "2 pushes waiting", "01GONE": "Purge Dec 7"} {
		doc.AssertText(`tr[data-admin-storage-repo="`+repo+`"] [data-admin-storage-problem]`, want)
	}
	doc.Assert(
		`[data-admin-storage-problem="check_failed"][title="connectivity check: missing blob"] .rounded-\[3px\].bg-console-del-bg`,
		`[data-admin-storage-problem="pushes_waiting"] .rounded-\[3px\].text-console-amber .font-semibold`,
		`[data-admin-storage-problem="purge_waiting"][title="Purge after 2026-12-07T03:31:31Z"] .font-console-mono`,
	)
	doc.AssertNone(`[data-admin-storage-problem="purge_waiting"] .rounded-\[3px\]`, `[data-admin-storage-problem].truncate`)
}

// TestAdminStorageStateGroup pins the repo page's State group: each row's
// value on the right or its text, wrapping, under the name; the state
// chip stays in the head alone.
func TestAdminStorageStateGroup(t *testing.T) {
	var buf bytes.Buffer
	data := AdminStorageRepoData{Namespace: "dev", Name: "api", State: "mismatched", StateRows: []AdminStorageStateRow{
		{Key: "check", Label: "Check", Value: "connectivity failing", Tone: "red"},
		{Key: "error", Label: "Error", Text: "missing blob 0123456789ab"},
	}}
	if err := AdminStorageRepoPage(AdminHeader{}, data).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	doc := htmltest.Parse(t, buf.String())
	doc.AssertNone(`#state [data-admin-storage-staterow="state"]`, `#state [data-admin-storage-state]`)
	doc.AssertText(`#state [data-admin-storage-staterow="check"] .bg-console-del-bg`, "connectivity failing")
	doc.AssertText(`#state [data-admin-storage-staterow="error"] [data-admin-row-sub].font-console-mono`, "missing blob 0123456789ab")
}
