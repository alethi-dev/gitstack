package views

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// TestHomePricingFollowsTrialSwitch: the pricing section mentions the trial
// of private repos only while the admin switch is on.
func TestHomePricingFollowsTrialSwitch(t *testing.T) {
	const trialRow = "14-day trial"
	const trialFAQ = "Private repos on Free are a 14-day trial"
	const plainFAQ = "The free plan doesn't expire because it isn't a trial"
	for _, on := range []bool{false, true} {
		var buf bytes.Buffer
		p := HomePricing{FreeMembers: "1", ProMembers: "50", PrivateTrial: on}
		if err := homePricing(p).Render(context.Background(), &buf); err != nil {
			t.Fatal(err)
		}
		html := buf.String()
		if got := strings.Contains(html, trialRow); got != on {
			t.Errorf("trial on=%v: comparison has %q = %v", on, trialRow, got)
		}
		if got := strings.Contains(html, trialFAQ); got != on {
			t.Errorf("trial on=%v: FAQ has the trial answer = %v", on, got)
		}
		if got := strings.Contains(html, plainFAQ); got == on {
			t.Errorf("trial on=%v: FAQ has the no-trial answer = %v", on, got)
		}
	}
}
