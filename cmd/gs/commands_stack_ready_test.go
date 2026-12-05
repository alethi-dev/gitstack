package main

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

func TestReadyLineSummary(t *testing.T) {
	for _, tt := range []struct {
		line  reviewclient.ReadyLine
		id    string
		ready bool
		want  string
	}{
		{reviewclient.ReadyLine{ReadyThrough: "R3", NewlyReady: []string{"R2", "R3"}}, "R3", true, "ready through R3: R2, R3 now ready for review"},
		{reviewclient.ReadyLine{ReadyThrough: "R1", NoLongerReady: []string{"R2", "R3"}}, "R2", false, "ready through R1: R2, R3 back to draft"},
		{reviewclient.ReadyLine{NoLongerReady: []string{"R1"}}, "R1", false, "nothing in the stack is ready: R1 back to draft"},
		{reviewclient.ReadyLine{ReadyThrough: "R3"}, "R2", true, "ready through R3: R2 was already ready"},
		{reviewclient.ReadyLine{}, "R2", false, "nothing in the stack is ready: R2 was already a draft"},
	} {
		if got := readyLineSummary(tt.line, tt.id, tt.ready); got != tt.want {
			t.Errorf("readyLineSummary(%+v) = %q, want %q", tt.line, got, tt.want)
		}
	}
}
