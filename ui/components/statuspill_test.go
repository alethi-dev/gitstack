package components

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/a-h/templ"
	"github.com/alethi-dev/gitstack/ui/snaptest"
)

// TestStatusPillTonesSnapshot pins the rendered markup of every pill tone in
// one golden file so a color-scheme change is an explicit, reviewed diff.
func TestStatusPillTonesSnapshot(t *testing.T) {
	var buf bytes.Buffer
	for _, tone := range []StatusTone{ToneNeutral, ToneBlue, ToneLanded, ToneAdd, ToneDel, ToneAmber} {
		if err := StatusPill(tone, string(tone)).Render(context.Background(), &buf); err != nil {
			t.Fatalf("render %s: %v", tone, err)
		}
		buf.WriteByte('\n')
	}
	snaptest.AssertSnapshot(t, bytes.TrimSpace(buf.Bytes()), "status_pills.html")
}

func TestReviewStatusTone(t *testing.T) {
	cases := map[string]StatusTone{
		"landed":    ToneLanded,
		"abandoned": ToneDel,
		"open":      ToneNeutral,
		"":          ToneNeutral,
		"weird":     ToneNeutral,
	}
	for status, want := range cases {
		if got := ReviewStatusTone(status); got != want {
			t.Errorf("ReviewStatusTone(%q) = %s, want %s", status, got, want)
		}
	}
}

func TestEmptyState(t *testing.T) {
	render := func(testID string, child templ.Component) string {
		var buf bytes.Buffer
		c := templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
			return EmptyState(testID).Render(templ.WithChildren(ctx, child), w)
		})
		if err := c.Render(context.Background(), &buf); err != nil {
			t.Fatalf("render: %v", err)
		}
		return buf.String()
	}

	out := render("commits-empty", templ.Raw("No commits yet."))
	if !strings.Contains(out, `data-testid="commits-empty"`) || !strings.Contains(out, "No commits yet.") {
		t.Fatalf("empty state missing testid or message:\n%s", out)
	}
	if !strings.Contains(out, "border-dashed") {
		t.Fatalf("empty state lost its dashed border:\n%s", out)
	}
	if got := render("", templ.Raw("x")); strings.Contains(got, "data-testid") {
		t.Fatalf("data-testid rendered for empty testID:\n%s", got)
	}
}
