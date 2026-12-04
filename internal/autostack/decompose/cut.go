package decompose

import "fmt"

// Unit is one entry in the proposed stack: a titled group of whole files.
type Unit struct {
	Title string   `json:"title"`
	Files []string `json:"files"`
}

// Cut is an ordered partition of the changed files into stacked units.
// Units[0] is the bottom of the stack.
type Cut struct {
	Units []Unit `json:"units"`
}

// Validate checks that the cut is a well-formed partition of changed: every
// changed path appears in exactly one unit, no unit references an unknown
// path, every unit is non-empty, and every unit is titled.
func (c Cut) Validate(changed []FileChange) error {
	if len(c.Units) == 0 {
		return fmt.Errorf("cut has no units")
	}
	known := make(map[string]bool, len(changed))
	for _, fc := range changed {
		known[fc.Path] = true
	}
	seen := make(map[string]string) // path -> unit title that claimed it
	for _, u := range c.Units {
		if u.Title == "" {
			return fmt.Errorf("unit with no title")
		}
		if len(u.Files) == 0 {
			return fmt.Errorf("unit %q has no files", u.Title)
		}
		for _, f := range u.Files {
			if !known[f] {
				return fmt.Errorf("unit %q references unknown file %q", u.Title, f)
			}
			if prev, dup := seen[f]; dup {
				return fmt.Errorf("file %q assigned to both %q and %q", f, prev, u.Title)
			}
			seen[f] = u.Title
		}
	}
	if len(seen) != len(known) {
		var missing []string
		for p := range known {
			if _, ok := seen[p]; !ok {
				missing = append(missing, p)
			}
		}
		return fmt.Errorf("cut omits %d changed file(s): %v", len(missing), missing)
	}
	return nil
}
