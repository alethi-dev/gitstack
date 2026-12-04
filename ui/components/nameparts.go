package components

// NameTailRunes is how much of a long file name stays in view when it
// truncates: about an extension and the word before it.
const NameTailRunes = 12

// NameParts splits a long file name into the head that may truncate and
// the tail that stays in view, so a cramped name reads "some_long_na…
// handler.go" instead of losing its end; a short name is all head. It
// counts runes, so a split never lands inside a character. The diff
// viewer's file headers split names the same way (nameParts in
// ui/widgets/diff-viewer/renderer.tsx).
func NameParts(name string) (head, tail string) {
	r := []rune(name)
	if len(r) <= 2*NameTailRunes {
		return name, ""
	}
	return string(r[:len(r)-NameTailRunes]), string(r[len(r)-NameTailRunes:])
}
