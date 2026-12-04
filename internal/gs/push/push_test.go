package push

import (
	"strings"
	"testing"
)

func TestParsePatchsetLines(t *testing.T) {
	out := `remote: Counting objects: 7, done.
remote: gs-patchset R1 1 initial P1
remote: gs-patchset R2 2 fast_forward P1
remote: success
`
	ps := parsePatchsetLines(out)
	if len(ps) != 2 {
		t.Fatalf("len = %d", len(ps))
	}
	if ps[0].ReviewID != "R1" || ps[0].Num != 1 || ps[0].Kind != "initial" || ps[0].PushID != "P1" {
		t.Errorf("ps[0] = %+v", ps[0])
	}
	if ps[1].ReviewID != "R2" || ps[1].Num != 2 || ps[1].Kind != "fast_forward" {
		t.Errorf("ps[1] = %+v", ps[1])
	}
}

func TestMergeUniqueDeduplicates(t *testing.T) {
	got := mergeUnique([]string{"a", "b"}, []string{"b", "c"})
	want := []string{"a", "b", "c"}
	if len(got) != 3 || got[0] != "a" || got[1] != "b" || got[2] != "c" {
		t.Errorf("got %v want %v", got, want)
	}
}

func TestParseResolveLines(t *testing.T) {
	out := `remote: Counting objects: 7, done.
remote: gs-patchset R1 2 force_push P4
remote: remote: gs-resolved 01KXNB24944WPT9SR89M1N2PEE
remote: gs-resolve-failed 01KXNB1JM0EFW5ZSB8NKTS7DS6 comment "01KXNB1JM0..." not found on any review
remote: success
`
	resolved, failures := parseResolveLines(out)
	if len(resolved) != 1 || resolved[0] != "01KXNB24944WPT9SR89M1N2PEE" {
		t.Errorf("resolved = %v", resolved)
	}
	if len(failures) != 1 {
		t.Fatalf("failures = %+v; want 1", failures)
	}
	if failures[0].ThreadID != "01KXNB1JM0EFW5ZSB8NKTS7DS6" {
		t.Errorf("failure thread = %q", failures[0].ThreadID)
	}
	if failures[0].Reason != `comment "01KXNB1JM0..." not found on any review` {
		t.Errorf("failure reason = %q", failures[0].Reason)
	}
	// No resolve lines → both nil (old servers).
	resolved, failures = parseResolveLines("remote: gs-patchset R1 1 initial P1\n")
	if resolved != nil || failures != nil {
		t.Errorf("unexpected outcomes: %v %+v", resolved, failures)
	}
}

// TestResolveOutcomeLines pins the plain-text rendering of drained --resolves
// outcomes used by callers without a renderer (sync, autostack) — issue #169.
func TestResolveOutcomeLines(t *testing.T) {
	res := &Result{
		Resolved:        []string{"01A"},
		ResolveFailures: []ResolveFailure{{ThreadID: "01B", Reason: "nope"}},
	}
	got := res.ResolveOutcomeLines()
	if want := "resolved thread 01A\n"; !strings.Contains(got, want) {
		t.Errorf("missing %q in %q", want, got)
	}
	if want := "warning: thread 01B was not resolved: nope\n"; !strings.Contains(got, want) {
		t.Errorf("missing %q in %q", want, got)
	}
	if got := (&Result{}).ResolveOutcomeLines(); got != "" {
		t.Errorf("empty Result rendered %q, want empty string", got)
	}
}

func TestParseRecordNotices(t *testing.T) {
	out := "remote: remote: the push is saved; its review records will be written shortly\r\n" +
		"remote: error: the push is saved, but its review records could not be written: boom; an operator can run `gsadmin reviews skip-push a/b feat`\n" +
		"remote: remote: error: recording the push failed: disk full\n" +
		"To https://example/a/b\n"
	got := parseRecordNotices(out)
	want := []string{
		"the push is saved; its review records will be written shortly",
		"the push is saved, but its review records could not be written: boom; an operator can run `gsadmin reviews skip-push a/b feat`",
		"recording the push failed: disk full",
	}
	if len(got) != len(want) {
		t.Fatalf("notices = %q; want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("notice %d = %q; want %q", i, got[i], want[i])
		}
	}
	if n := parseRecordNotices("remote: gs-patchset R1 1 initial P1\n"); n != nil {
		t.Errorf("notices in a recorded push: %q", n)
	}
}

func TestParseMirrorWarningLines(t *testing.T) {
	out := `remote: Counting objects: 7, done.
remote: gs-patchset R1 1 initial P1
remote: gs-mirror-failing refs/heads/main 2026-07-14T02:00:00Z git push mirror: exit status 1: ! [remote rejected] (permission denied)
remote: success
`
	ws := parseMirrorWarningLines(out)
	if len(ws) != 1 {
		t.Fatalf("len = %d; want 1", len(ws))
	}
	if ws[0].Ref != "refs/heads/main" || ws[0].At != "2026-07-14T02:00:00Z" {
		t.Errorf("ws[0] = %+v", ws[0])
	}
	if ws[0].Error != "git push mirror: exit status 1: ! [remote rejected] (permission denied)" {
		t.Errorf("error = %q", ws[0].Error)
	}
	// Doubled "remote: " prefix (hook already prefixes once) still parses.
	doubled := "remote: remote: gs-mirror-failing refs/heads/dev - boom\n"
	ws = parseMirrorWarningLines(doubled)
	if len(ws) != 1 || ws[0].Ref != "refs/heads/dev" || ws[0].At != "-" || ws[0].Error != "boom" {
		t.Errorf("doubled prefix parse = %+v", ws)
	}
	// No warning lines → nil.
	if ws := parseMirrorWarningLines("remote: gs-patchset R1 1 initial P1\n"); ws != nil {
		t.Errorf("unexpected warnings: %+v", ws)
	}
}
