package main

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

func TestReadyLineSummary(t *testing.T) {
	for _, tt := range []struct {
		line           reviewclient.ReadyLine
		id             string
		ready, verbose bool
		want           string
	}{
		{reviewclient.ReadyLine{ReadyThrough: "R14", NewlyReady: []string{"R12", "R13", "R14"},
			Notified: []reviewclient.NotifiedReview{{ReviewID: "R12", Reviewers: []string{"dev2"}}, {ReviewID: "R13", Reviewers: []string{"dev2", "dev3"}}}},
			"R14", true, false, "R12 to R14 ready; 2 reviewers notified\n"},
		{reviewclient.ReadyLine{ReadyThrough: "R14", NewlyReady: []string{"R13", "R14"}, Restored: []string{"R14"},
			Notified: []reviewclient.NotifiedReview{{ReviewID: "R13", Reviewers: []string{"dev2"}}}},
			"R14", true, true, "R13 to R14 ready; 1 reviewer notified\n  R13  notified dev2\n  R14  ready again, no one notified again\n"},
		{reviewclient.ReadyLine{ReadyThrough: "R2", NewlyReady: []string{"R2"}}, "R2", true, true, "R2 ready; no reviewers notified\n  R2  no requested reviewers\n"},
		{reviewclient.ReadyLine{ReadyThrough: "R1", NoLongerReady: []string{"R2", "R3"}}, "R2", false, true, "R2 to R3 back to draft\n  R2  draft\n  R3  draft\n"},
		{reviewclient.ReadyLine{ReadyThrough: "R3"}, "R2", true, false, "R2 already ready\n"},
		{reviewclient.ReadyLine{}, "R2", false, false, "R2 already a draft\n"},
	} {
		if got := readyLineSummary(tt.line, tt.id, tt.ready, tt.verbose); got != tt.want {
			t.Errorf("readyLineSummary(%+v) = %q, want %q", tt.line, got, tt.want)
		}
	}
}
