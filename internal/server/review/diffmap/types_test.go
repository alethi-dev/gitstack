package diffmap

import "testing"

func TestDisplayStatusConstants(t *testing.T) {
	cases := map[DisplayStatus]string{
		StatusActive:     "active",
		StatusOutdated:   "outdated",
		StatusStale:      "stale",
		StatusAnchorLost: "anchor_lost",
	}
	for got, want := range cases {
		if string(got) != want {
			t.Errorf("status %q != %q", got, want)
		}
	}
}

func TestDisplayPositionZeroValueIsEmpty(t *testing.T) {
	var p DisplayPosition
	if p.Status != "" {
		t.Errorf("zero DisplayPosition.Status = %q; want empty", p.Status)
	}
}
