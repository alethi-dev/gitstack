package server

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
)

// TestReviewChipStateMatchesBar runs the cases the bar's status tests run
// (ui/widgets/action-panel/headerChip.test.ts), so the header chip's first
// paint names the state the status button will.
func TestReviewChipStateMatchesBar(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../widgets/action-panel/fixtures/chip-states.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name      string              `json:"name"`
		Aggregate aggregate.Aggregate `json:"aggregate"`
		Want      string              `json:"want"`
		WantWord  string              `json:"want_word"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			got := reviewChipState(&c.Aggregate)
			if got != c.Want {
				t.Errorf("reviewChipState = %q, want %q", got, c.Want)
			}
			if word := reviewChipWord(&c.Aggregate, got); word != c.WantWord {
				t.Errorf("reviewChipWord = %q, want %q", word, c.WantWord)
			}
		})
	}
}

// TestReviewChipStateForReverted: only the server knows a landed review was
// reverted, so the page's chip says so over the bar's "landed".
func TestReviewChipStateForReverted(t *testing.T) {
	t.Parallel()
	landed := &aggregate.Aggregate{ReviewID: "R1", Status: "landed"}
	if got := reviewChipStateFor(landed, true); got != "reverted" {
		t.Errorf("reverted land = %q", got)
	}
	if got := reviewChipStateFor(landed, false); got != "landed" {
		t.Errorf("land = %q", got)
	}
	open := &aggregate.Aggregate{ReviewID: "R1", Status: "open"}
	if got := reviewChipStateFor(open, true); got == "reverted" {
		t.Errorf("an open review cannot read reverted")
	}
}
