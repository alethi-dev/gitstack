package store_test

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

func TestReadyCount(t *testing.T) {
	order := []string{"R1", "R5", "R3"}
	for _, tc := range []struct {
		line    string
		count   int
		through string
	}{
		{"", 0, ""},
		{"R1", 1, "R1"},
		{"R5", 2, "R5"},
		{"R3", 3, "R3"},
		// A line naming a review that left the stack readies nothing.
		{"R2", 0, ""},
	} {
		if got := store.ReadyCount(order, tc.line); got != tc.count {
			t.Errorf("ReadyCount(%q) = %d, want %d", tc.line, got, tc.count)
		}
		if got := store.ReadyThrough(order, tc.line); got != tc.through {
			t.Errorf("ReadyThrough(%q) = %q, want %q", tc.line, got, tc.through)
		}
	}
}

func TestRaisesReadyLine(t *testing.T) {
	order := []string{"R1", "R2", "R3"}
	for _, tc := range []struct {
		line, target string
		want         bool
	}{
		{"", "R1", true},
		{"R1", "R3", true},
		{"R2", "R2", false},
		{"R3", "R1", false},
		// A target outside the stack moves nothing; a line naming a
		// review that left it readies nothing, so any target raises it.
		{"R1", "R9", false},
		{"R9", "R1", true},
	} {
		if got := store.RaisesReadyLine(order, tc.line, tc.target); got != tc.want {
			t.Errorf("RaisesReadyLine(%q, %q) = %v, want %v", tc.line, tc.target, got, tc.want)
		}
	}
}

func TestReadyFlags(t *testing.T) {
	stack := []*store.Review{{ReviewID: "R1"}, {ReviewID: "R2"}, {ReviewID: "R3", Origin: "github-pr"}}
	got := store.ReadyFlags(stack, "R1")
	if len(got) != 3 || !got[0] || got[1] || !got[2] {
		t.Errorf("ReadyFlags(R1) = %v, want [true false true]", got)
	}
}
