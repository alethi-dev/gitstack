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
