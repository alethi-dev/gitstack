package server

import (
	"strconv"
	"time"

	"github.com/alethi-dev/gitstack/ui/views"
)

// Human dates for the /settings page. Every timestamp there renders as a
// relative phrase or a short calendar date, with the full UTC time in the
// title attribute for anyone who needs the exact moment. These are the long,
// sentence-friendly forms ("4 minutes ago", "Aug 2"); the compact console
// labels ("4m ago") live with the dashboard and review rows.

// settingsAbsFormat is the hover text: exact, unambiguous, UTC.
const settingsAbsFormat = "2006-01-02 15:04 UTC"

// parseSettingsTime reads a stored RFC3339 timestamp. ok is false for an
// empty or malformed value, which callers render as absent rather than as a
// misleading date.
func parseSettingsTime(raw string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, raw)
	return t, err == nil
}

// settingsAgo is t relative to now: "just now", "1 minute ago", "3 hours ago",
// "94 days ago", "2 years ago". Days run all the way to a year on purpose:
// "94 days ago" is what the 90-day idle rule is measured in.
func settingsAgo(t, now time.Time) views.TimeLabel {
	d := now.Sub(t)
	var text string
	switch {
	case d < time.Minute:
		text = "just now"
	case d < time.Hour:
		text = countLabel(int(d/time.Minute), "minute") + " ago"
	case d < 24*time.Hour:
		text = countLabel(int(d/time.Hour), "hour") + " ago"
	case d < 365*24*time.Hour:
		text = countLabel(int(d/(24*time.Hour)), "day") + " ago"
	default:
		text = countLabel(int(d/(365*24*time.Hour)), "year") + " ago"
	}
	return views.TimeLabel{Text: text, Title: t.UTC().Format(settingsAbsFormat)}
}

// settingsDate is t as a short calendar date: "Aug 2" within now's year,
// "Aug 2, 2025" otherwise.
func settingsDate(t, now time.Time) views.TimeLabel {
	t = t.UTC()
	text := t.Format("Jan 2")
	if t.Year() != now.UTC().Year() {
		text = t.Format("Jan 2, 2006")
	}
	return views.TimeLabel{Text: text, Title: t.Format(settingsAbsFormat)}
}

// countLabel is "1 minute" / "3 minutes".
func countLabel(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return strconv.Itoa(n) + " " + unit + "s"
}

// settingsSince is a "joined" style date: relative for the last week ("3
// days ago"), where the phrase reads better than a date, and a short
// calendar date after that ("Apr 18").
func settingsSince(t, now time.Time) views.TimeLabel {
	if now.Sub(t) < 7*24*time.Hour {
		return settingsAgo(t, now)
	}
	return settingsDate(t, now)
}
