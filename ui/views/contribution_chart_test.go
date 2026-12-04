package views

import (
	"context"
	"strings"
	"testing"
)

// The skeleton renders the fold the viewer left the chart in: collapsed is
// the card's (taller) header bar alone, with no chart or patterns.
func TestContributionChartSkeletonState(t *testing.T) {
	for _, collapsed := range []bool{false, true} {
		var b strings.Builder
		if err := contributionChartSkeleton(collapsed, false).Render(context.Background(), &b); err != nil {
			t.Fatal(err)
		}
		html := b.String()
		want := map[bool]string{false: `data-contribution-skeleton="expanded"`, true: `data-contribution-skeleton="collapsed"`}[collapsed]
		if !strings.Contains(html, want) {
			t.Errorf("collapsed=%v: missing %s in %s", collapsed, want, html)
		}
		if body := strings.Contains(html, "h-[250px]") && strings.Contains(html, "h-[153px]"); body == collapsed {
			t.Errorf("collapsed=%v: chart and patterns rendered = %v", collapsed, body)
		}
	}
}
