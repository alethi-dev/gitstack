package feedback

import "testing"

func TestItemDeletableBy(t *testing.T) {
	item := Item{ID: "f1", AuthorULID: "author"}
	cases := []struct {
		name  string
		user  string
		admin bool
		want  bool
	}{
		{"author", "author", false, true},
		{"other user", "someone-else", false, false},
		{"admin", "someone-else", true, true},
		{"nobody", "", false, false},
	}
	for _, tc := range cases {
		if got := item.DeletableBy(tc.user, tc.admin); got != tc.want {
			t.Errorf("%s: DeletableBy = %v; want %v", tc.name, got, tc.want)
		}
	}
	// An item with no recorded author is deletable by admins only.
	orphan := Item{ID: "f2"}
	if orphan.DeletableBy("", false) {
		t.Error("an authorless item must not be deletable by an anonymous caller")
	}
}

func TestComposeDetails(t *testing.T) {
	cases := []struct {
		name           string
		kind           Kind
		details, extra string
		want           string
	}{
		{"no extra", KindBug, " broke ", "", "broke"},
		{"bug extra", KindBug, "Land is greyed out.", " Land works. ", "Land is greyed out.\n\nExpected: Land works."},
		{"feature extra", KindFeature, "Find the blocker.", "A name on the badge", "Find the blocker.\n\nWould make it easier: A name on the badge"},
		{"extra only", KindBug, "  ", "It works", "Expected: It works"},
		{"both empty", KindFeature, "", " ", ""},
	}
	for _, tc := range cases {
		if got := ComposeDetails(tc.kind, tc.details, tc.extra); got != tc.want {
			t.Errorf("%s: ComposeDetails = %q; want %q", tc.name, got, tc.want)
		}
	}
}
