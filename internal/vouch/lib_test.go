package vouch

import (
	"slices"
	"sort"
	"strings"
	"testing"
)

// The cases of Vouch's tests/lib.nu for check-user, add-user,
// denounce-user and remove-user, under the Nushell tests' names.
// parse-comment is not ported: GitStack takes no comment keywords.

const sampleTD = "# Comment\nmitchellh\ngithub:alice\n-github:badguy\n-github:spammer Reason here"

func sampleRecords() []Line { return Parse([]byte(sampleTD)) }

func TestCheckUser(t *testing.T) {
	cases := []struct {
		name            string
		user            string
		defaultPlatform string
		want            Status
	}{
		{"check-user finds vouched user", "mitchellh", "", StatusVouched},
		{"check-user finds vouched user with platform", "github:alice", "", StatusVouched},
		{"check-user finds denounced user", "github:badguy", "", StatusDenounced},
		{"check-user returns unknown for missing user", "nobody", "", StatusUnknown},
		{"check-user is case insensitive", "MitchellH", "", StatusVouched},
		{"check-user matches with default platform", "alice", "github", StatusVouched},
		{"check-user denounced with default platform", "badguy", "github", StatusDenounced},
		// Beyond Vouch's tests: the platform rules GitStack leans on.
		{"bare entry is github's under the github default", "gitstack:mitchellh", "github", StatusUnknown},
		{"bare entry matches any platform with no default", "gitstack:mitchellh", "", StatusVouched},
		{"other platform never matches github's entry", "gitstack:alice", "github", StatusUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Check(sampleRecords(), ParseHandle(tc.user), tc.defaultPlatform); got != tc.want {
				t.Errorf("Check(%q, default %q) = %s, want %s", tc.user, tc.defaultPlatform, got, tc.want)
			}
		})
	}
}

func TestCheckUserFirstEntryWins(t *testing.T) {
	lines := Parse([]byte("alice\n-github:alice\n"))
	if got := Check(lines, ParseHandle("github:alice"), "github"); got != StatusVouched {
		t.Errorf("first entry in file order: got %s, want vouched", got)
	}
}

func TestAddUser(t *testing.T) {
	cases := []struct {
		name  string
		add   string
		check string
		want  Status
	}{
		{"add-user adds new user", "newuser", "newuser", StatusVouched},
		{"add-user adds user with platform", "github:newuser", "github:newuser", StatusVouched},
		{"add-user replaces denounced user", "github:badguy", "github:badguy", StatusVouched},
		{"add-user roundtrips through td format", "newuser", "newuser", StatusVouched},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Parse(Format(Add(sampleRecords(), ParseHandle(tc.add), "", "")))
			if s := Check(got, ParseHandle(tc.check), ""); s != tc.want {
				t.Errorf("after Add(%q): Check(%q) = %s, want %s", tc.add, tc.check, s, tc.want)
			}
		})
	}
	t.Run("add-user preserves comments", func(t *testing.T) {
		if n := countKind(Add(sampleRecords(), ParseHandle("newuser"), "", ""), Comment); n != 1 {
			t.Errorf("comments = %d, want 1", n)
		}
	})
	t.Run("add-user result is sorted", func(t *testing.T) {
		names := usernames(Add(sampleRecords(), ParseHandle("zzz"), "", ""))
		sorted := slices.Clone(names)
		sort.SliceStable(sorted, func(i, j int) bool { return strings.ToLower(sorted[i]) < strings.ToLower(sorted[j]) })
		if !slices.Equal(names, sorted) {
			t.Errorf("entries = %v, want sorted %v", names, sorted)
		}
	})
	t.Run("add-user writes details", func(t *testing.T) {
		got := Add(sampleRecords(), ParseHandle("github:newuser"), "github", "first PR")
		if l, ok := Find(got, ParseHandle("newuser"), "github"); !ok || l.Details != "first PR" {
			t.Errorf("entry = %#v, %v", l, ok)
		}
	})
}

func TestDenounceUser(t *testing.T) {
	t.Run("denounce-user denounces a user", func(t *testing.T) {
		if s := Check(Denounce(sampleRecords(), ParseHandle("newbad"), "", ""), ParseHandle("newbad"), ""); s != StatusDenounced {
			t.Errorf("status = %s", s)
		}
	})
	t.Run("denounce-user with reason", func(t *testing.T) {
		l, ok := Find(Denounce(sampleRecords(), ParseHandle("newbad"), "", "spam"), ParseHandle("newbad"), "")
		if !ok || l.Details != "spam" {
			t.Errorf("entry = %#v, %v", l, ok)
		}
	})
	t.Run("denounce-user replaces vouched user", func(t *testing.T) {
		if s := Check(Denounce(sampleRecords(), ParseHandle("mitchellh"), "", ""), ParseHandle("mitchellh"), ""); s != StatusDenounced {
			t.Errorf("status = %s", s)
		}
	})
	t.Run("denounce-user preserves comments", func(t *testing.T) {
		if n := countKind(Denounce(sampleRecords(), ParseHandle("newbad"), "", ""), Comment); n != 1 {
			t.Errorf("comments = %d, want 1", n)
		}
	})
	t.Run("denounce-user roundtrips through td format", func(t *testing.T) {
		got := Parse(Format(Denounce(sampleRecords(), ParseHandle("newbad"), "", "reason")))
		if s := Check(got, ParseHandle("newbad"), ""); s != StatusDenounced {
			t.Errorf("status = %s", s)
		}
	})
}

func TestRemoveUser(t *testing.T) {
	cases := []struct {
		name   string
		remove string
		check  string
		want   Status
	}{
		{"remove-user removes vouched user", "mitchellh", "mitchellh", StatusUnknown},
		{"remove-user removes denounced user", "github:badguy", "github:badguy", StatusUnknown},
		{"remove-user preserves other entries", "mitchellh", "github:alice", StatusVouched},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if s := Check(Remove(sampleRecords(), ParseHandle(tc.remove), ""), ParseHandle(tc.check), ""); s != tc.want {
				t.Errorf("after Remove(%q): Check(%q) = %s, want %s", tc.remove, tc.check, s, tc.want)
			}
		})
	}
	t.Run("remove-user preserves comments", func(t *testing.T) {
		if n := countKind(Remove(sampleRecords(), ParseHandle("mitchellh"), ""), Comment); n != 1 {
			t.Errorf("comments = %d, want 1", n)
		}
	})
	t.Run("remove-user noop for missing user", func(t *testing.T) {
		before := sampleRecords()
		if after := Remove(before, ParseHandle("nobody"), ""); len(after) != len(before) {
			t.Errorf("lines %d -> %d", len(before), len(after))
		}
	})
	t.Run("default platform keeps another platform's entry", func(t *testing.T) {
		lines := Parse([]byte("alice\ngitstack:alice\n"))
		got := Remove(lines, ParseHandle("github:alice"), "github")
		if len(got) != 1 || got[0].String() != "gitstack:alice" {
			t.Errorf("Remove = %v", got)
		}
	})
}

func countKind(lines []Line, k Kind) int {
	n := 0
	for _, l := range lines {
		if l.Kind == k {
			n++
		}
	}
	return n
}

func usernames(lines []Line) []string {
	var out []string
	for _, l := range Entries(lines) {
		out = append(out, l.Username)
	}
	return out
}
