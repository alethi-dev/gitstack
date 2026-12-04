package views

import (
	"strings"
	"testing"
)

// TestCountLimitNotes_NeverClaimAFreeze is what enforces CountUsage's
// not-a-freeze rule on the copy itself. Every note must name the action its
// own gate refuses and say plainly that what already exists keeps working,
// and none of them may borrow the freeze vocabulary.
//
// The guard runs over the UNENFORCED notes too, because those are the ones
// that actually ship: GITSTACK_PLAN_ENFORCE is off everywhere, so the
// enforced strings below are currently unreachable outside this test. One
// rule applies to one side only. The reassurance half is demanded of the
// ENFORCED notes alone: an unenforced note claims nothing is lost, so it has
// nothing to reassure about and requiring it would push that copy back toward
// a refusal claim. Conversely an unenforced note must never say "refus", the
// one claim it is not allowed to make on a server that refuses nothing.
func TestCountLimitNotes_NeverClaimAFreeze(t *testing.T) {
	atLimit := CountUsage{Known: true, Used: "5", Limit: "5", AtLimit: true, Enforced: true}
	unenforcedAtLimit := CountUsage{Known: true, Used: "5", Limit: "5", AtLimit: true}
	enforced := map[string]string{
		"repos":   repoCountNote(atLimit),
		"members": memberCountNote(atLimit),
	}
	unenforced := map[string]string{
		"repos":   repoCountNote(unenforcedAtLimit),
		"members": memberCountNote(unenforcedAtLimit),
	}
	for _, notes := range []map[string]string{enforced, unenforced} {
		for rail, note := range notes {
			if note == "" {
				t.Fatalf("%s note is empty at the ceiling", rail)
			}
			for _, banned := range []string{"read-only", "read only", "frozen", "freeze", "locked", "restore writes"} {
				if strings.Contains(strings.ToLower(note), banned) {
					t.Errorf("%s note borrows the freeze vocabulary (%q), which CountUsage's rule bans on this surface\nnote: %s", rail, banned, note)
				}
			}
			if strings.ContainsAny(note, "!") || strings.Contains(note, "—") {
				t.Errorf("%s note breaks the house copy rules (no exclamation points, no em-dashes): %s", rail, note)
			}
		}
		if notes["repos"] == notes["members"] {
			t.Error("repo and member notes are identical; each must name the action ITS gate refuses")
		}
	}
	// An enforced note may not STOP at the refusal. The sentence after it is
	// what separates "one action is refused" from "the namespace is frozen",
	// the confusion this surface exists to prevent, so the contract is a real
	// one. It is asserted by SHAPE rather than by any single literal word:
	// there must be a sentence past the refusal, it must not itself claim a
	// refusal, and it must name something that continues. "Repos you already
	// have keep working" and "Everyone who has access retains it" both pass,
	// so copy can be rewritten without touching this test.
	for rail, note := range enforced {
		rest := strings.TrimSpace(strings.Join(noteSentences(note)[1:], " "))
		if rest == "" {
			t.Errorf("%s note stops at the refusal and never says what still works, which is the half users need: %s", rail, note)
			continue
		}
		if strings.Contains(strings.ToLower(rest), "refus") {
			t.Errorf("%s note only restates the refusal instead of naming what survives it: %s", rail, note)
		}
		if !containsAnyFold(rest, []string{"keep", "retain", "continue", "stay", "still", "unchanged", "unaffected"}) {
			t.Errorf("%s note names nothing that goes on working past the ceiling: %s", rail, rest)
		}
	}
	for rail, note := range unenforced {
		if strings.Contains(strings.ToLower(note), "refus") {
			t.Errorf("%s note claims a refusal on a server that refuses nothing: %s", rail, note)
		}
	}
}

// noteSentences splits a limit note into its sentences. The notes are short,
// full-stop-terminated console copy, so splitting after ". " is enough and
// keeps the guard above readable. A single-sentence note yields one element,
// which is exactly the "stops at the refusal" case the caller checks for.
func noteSentences(note string) []string {
	parts := strings.SplitAfter(note, ". ")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

// containsAnyFold reports whether s contains any of subs, case-insensitively.
func containsAnyFold(s string, subs []string) bool {
	low := strings.ToLower(s)
	for _, sub := range subs {
		if strings.Contains(low, sub) {
			return true
		}
	}
	return false
}

// TestCountLimitNotes_EnforcedCopy is the ONE place the enforced sentences are
// pinned character for character. Every other layer asserts the note's data
// hook instead (the page tests, the handler tests), so rewording a note edits
// one test rather than several, and a note that
// stops rendering still fails everywhere.
func TestCountLimitNotes_EnforcedCopy(t *testing.T) {
	atLimit := CountUsage{Known: true, Used: "5", Limit: "5", AtLimit: true, Enforced: true}
	for _, tc := range []struct {
		rail, got, want string
	}{
		{"repos", repoCountNote(atLimit),
			"New repositories are refused until you delete one. Email dev@alethi.dev to raise the limit. Repos you already have keep working."},
		{"members", memberCountNote(atLimit),
			"New access to private repos is refused until you remove someone or upgrade. Everyone who has access now keeps it."},
	} {
		if tc.got != tc.want {
			t.Errorf("%s note = %q; want %q", tc.rail, tc.got, tc.want)
		}
	}
}

// TestCountLimitNote_UnenforcingServerStatesTheFactOnly is the other half of
// truthfulness. "New repositories are refused" is simply false on a server
// that refuses nothing, so an unenforcing server states the position and
// stops.
func TestCountLimitNote_UnenforcingServerStatesTheFactOnly(t *testing.T) {
	note := repoCountNote(CountUsage{Known: true, Used: "5", Limit: "5", AtLimit: true})
	if note != "At the plan limit. Delete a repository, or email dev@alethi.dev to raise the limit." {
		t.Errorf("unenforced note = %q; want the bare fact with no refusal claim", note)
	}
	if strings.Contains(note, "refused") {
		t.Error("a server that enforces nothing must not tell a user an action is refused")
	}
}

// TestCountFigure pins both shapes: "7 of 10" with a cap, a bare "7" without.
func TestCountFigure(t *testing.T) {
	if got := countFigure(CountUsage{Known: true, Used: "7", Limit: "10"}); got != "7 of 10" {
		t.Errorf("countFigure with a cap = %q; want %q", got, "7 of 10")
	}
	if got := countFigure(CountUsage{Known: true, Used: "7"}); got != "7" {
		t.Errorf("countFigure without a cap = %q; want %q", got, "7")
	}
}
