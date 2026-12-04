package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gsadmin/adminclient"
)

func TestRenderFeedbackListShowsStatusColumn(t *testing.T) {
	var buf bytes.Buffer
	renderFeedbackList(&buf, []adminclient.FeedbackItem{
		{ID: "F1", Kind: "bug", Title: "Broken thing", Status: "resolved", CreatedAt: "2026-06-01T00:00:00Z"},
		{ID: "F2", Kind: "feature", Title: "Nice idea", Status: "", CreatedAt: "2026-06-02T00:00:00Z"},
	})
	out := buf.String()
	if !strings.Contains(out, "STATUS") {
		t.Errorf("missing STATUS header; out=%s", out)
	}
	if !strings.Contains(out, "resolved") {
		t.Errorf("missing resolved status; out=%s", out)
	}
	// A legacy row with no status renders a dash placeholder in the STATUS column.
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "F2") {
			continue
		}
		// Columns: ID KIND STATUS TITLE ...; ID and KIND are single tokens, so
		// STATUS is field index 2. If the placeholder regressed to "", the column
		// collapses and fields[2] becomes the titles first word, not "-".
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[2] != "-" {
			t.Errorf("legacy row should render dash in STATUS column; line=%q fields=%v", line, fields)
		}
	}
}

func TestRenderFeedbackDetailShowsStatusAndArchive(t *testing.T) {
	var buf bytes.Buffer
	renderFeedbackDetail(&buf, &adminclient.FeedbackDetail{
		FeedbackItem: adminclient.FeedbackItem{
			ID: "F1", Kind: "bug", Title: "Broken", Status: "resolved",
			ArchivedAt: "2026-06-01T00:00:00Z", CreatedAt: "2026-05-01T00:00:00Z",
		},
	})
	out := buf.String()
	if !strings.Contains(out, "status:") || !strings.Contains(out, "resolved") {
		t.Errorf("missing status line; out=%s", out)
	}
	if !strings.Contains(out, "archived:") || !strings.Contains(out, "2026-06-01T00:00:00Z") {
		t.Errorf("missing archived line; out=%s", out)
	}
}

// An active (unarchived) item omits the archived line entirely.
func TestRenderFeedbackDetailOmitsArchivedWhenActive(t *testing.T) {
	var buf bytes.Buffer
	renderFeedbackDetail(&buf, &adminclient.FeedbackDetail{
		FeedbackItem: adminclient.FeedbackItem{
			ID: "F1", Kind: "feature", Title: "Idea", Status: "open", CreatedAt: "2026-05-01T00:00:00Z",
		},
	})
	if strings.Contains(buf.String(), "archived:") {
		t.Errorf("active item should not render archived line; out=%s", buf.String())
	}
}
