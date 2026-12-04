package render

import (
	"strings"

	"github.com/fatih/color"
)

// paint wraps s in the given attributes when color is enabled, otherwise
// returns s unchanged. fatih/color's global NoColor is bypassed: the Renderer
// alone decides whether to color.
func (r *Renderer) paint(s string, attrs ...color.Attribute) string {
	if !r.colored || s == "" {
		return s
	}
	c := color.New(attrs...)
	c.EnableColor()
	return c.Sprint(s)
}

// Semantic, caller-directed helpers. Each is a no-op (identity) when color is
// disabled (plain, json, non-TTY, or NO_COLOR).

// OK colors s green (done / clean).
func (r *Renderer) OK(s string) string { return r.paint(s, color.FgGreen) }

// Warn colors s yellow (needs attention).
func (r *Renderer) Warn(s string) string { return r.paint(s, color.FgYellow) }

// Bad colors s red (problem).
func (r *Renderer) Bad(s string) string { return r.paint(s, color.FgRed) }

// ID colors s cyan (identifiers such as review ids).
func (r *Renderer) ID(s string) string { return r.paint(s, color.FgCyan) }

// Dim colors s faint/gray (secondary detail: SHAs, counts, hints).
func (r *Renderer) Dim(s string) string { return r.paint(s, color.Faint) }

// Bold colors s bold (the current branch / position).
func (r *Renderer) Bold(s string) string { return r.paint(s, color.Bold) }

// State colors a state word by its meaning, inferred from keywords:
// green for done/clean, yellow for needs-attention, red for problems. Unknown
// words are returned uncolored.
func (r *Renderer) State(name string) string {
	switch classify(name) {
	case classGood:
		return r.OK(name)
	case classWarn:
		return r.Warn(name)
	case classBad:
		return r.Bad(name)
	default:
		return name
	}
}

type stateClass int

const (
	classNeutral stateClass = iota
	classGood
	classWarn
	classBad
)

// classify maps a (possibly multi-word) state phrase to a color class by
// scanning its words, skipping leading counts like "2" in "2 reviews".
func classify(name string) stateClass {
	for _, f := range strings.Fields(strings.ToLower(name)) {
		if isCount(f) {
			continue
		}
		switch f {
		case "synced", "ready", "merged", "clean", "lgtm", "up", "date",
			"landed", "cleaned", "pushed", "committed", "amended",
			"submitted", "ok", "done", "approved":
			return classGood
		case "wip", "open", "behind", "unpushed", "thread", "threads",
			"review", "reviews", "draft", "pending", "ahead", "stale",
			"unsubmitted", "attention", "unknown":
			return classWarn
		case "conflict", "conflicts", "diverged", "rejected", "error",
			"errors", "failed", "abandoned", "blocked", "dirty":
			return classBad
		}
	}
	return classNeutral
}

func isCount(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			if r == '+' || r == '-' {
				continue
			}
			return false
		}
	}
	return true
}
