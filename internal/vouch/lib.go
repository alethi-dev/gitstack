package vouch

import "strings"

// Status is someone's standing in a trust list.
type Status string

const (
	StatusVouched   Status = "vouched"
	StatusDenounced Status = "denounced"
	StatusUnknown   Status = "unknown"
)

// DefaultPlatform is the platform Vouch's GitHub commands give an entry
// that names none: a bare "alice" is GitHub's alice.
const DefaultPlatform = "github"

// Find returns the first entry, in file order, that names h, as Vouch's
// check-user finds it. An entry or handle with no platform takes
// defaultPlatform ("" for none); two platforms match when either is
// missing or they are equal.
func Find(lines []Line, h Handle, defaultPlatform string) (Line, bool) {
	for _, l := range lines {
		if l.IsEntry() && matches(l, h, defaultPlatform) {
			return l, true
		}
	}
	return Line{}, false
}

// Check is h's status in lines: the first entry naming h decides it.
func Check(lines []Line, h Handle, defaultPlatform string) Status {
	l, ok := Find(lines, h, defaultPlatform)
	switch {
	case !ok:
		return StatusUnknown
	case l.Kind == Denounced:
		return StatusDenounced
	default:
		return StatusVouched
	}
}

// Add vouches for h: every entry naming h is removed, a vouch with details
// ("" for none) is appended, and the table is sorted, as Vouch's add-user
// does.
func Add(lines []Line, h Handle, defaultPlatform, details string) []Line {
	return appendSorted(Remove(lines, h, defaultPlatform), Line{Kind: Vouched, Platform: h.Platform, HasPlatform: h.HasPlatform, Username: h.Username, Details: details})
}

// Denounce denounces h with reason ("" for none), as Vouch's
// denounce-user does.
func Denounce(lines []Line, h Handle, defaultPlatform, reason string) []Line {
	return appendSorted(Remove(lines, h, defaultPlatform), Line{Kind: Denounced, Platform: h.Platform, HasPlatform: h.HasPlatform, Username: h.Username, Details: reason})
}

// Remove drops every entry naming h, keeping comments and blanks, as
// Vouch's remove-user does. It does not sort.
func Remove(lines []Line, h Handle, defaultPlatform string) []Line {
	out := make([]Line, 0, len(lines))
	for _, l := range lines {
		if l.IsEntry() && matches(l, h, defaultPlatform) {
			continue
		}
		out = append(out, l)
	}
	return out
}

func appendSorted(lines []Line, l Line) []Line {
	return sortTable(append(lines, l))
}

// matches is the comparison check-user and remove-user share.
func matches(l Line, h Handle, defaultPlatform string) bool {
	if !strings.EqualFold(l.Username, h.Username) {
		return false
	}
	def, hasDef := strings.ToLower(defaultPlatform), defaultPlatform != ""
	entry, hasEntry := strings.ToLower(l.Platform), l.HasPlatform
	if !hasEntry {
		entry, hasEntry = def, hasDef
	}
	check, hasCheck := strings.ToLower(h.Platform), h.HasPlatform
	if !hasCheck {
		check, hasCheck = def, hasDef
	}
	return !hasCheck || !hasEntry || entry == check
}
