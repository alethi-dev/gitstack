package ops

import (
	"encoding/json"
	"testing"
)

func TestAnchorMarshalLine(t *testing.T) {
	a := Anchor{
		Kind:      AnchorLine,
		Patchset:  3,
		File:      "auth.go",
		StartLine: 42,
		EndLine:   42,
	}
	body, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"kind":"line","patchset":3,"file":"auth.go","start_line":42,"end_line":42}`
	if string(body) != want {
		t.Errorf("got  %s\nwant %s", body, want)
	}
}

func TestAnchorSideRoundTrip(t *testing.T) {
	// Absent side stays absent on the wire (every anchor written before
	// sides existed), and an old side survives a round trip.
	body, _ := json.Marshal(Anchor{Kind: AnchorLine, CommitSHA: "abc", File: "a.go", StartLine: 2, EndLine: 2})
	if want := `{"kind":"line","commit_sha":"abc","file":"a.go","start_line":2,"end_line":2}`; string(body) != want {
		t.Errorf("no side: got %s, want %s", body, want)
	}
	var a Anchor
	if err := json.Unmarshal([]byte(`{"kind":"line","commit_sha":"abc","file":"a.go","start_line":2,"end_line":2,"side":"old"}`), &a); err != nil {
		t.Fatal(err)
	}
	if !a.IsOld() {
		t.Errorf("side old did not decode: %+v", a)
	}
	if (Anchor{Side: SideNew}).IsOld() || (Anchor{}).IsOld() {
		t.Error("new or absent side reads as old")
	}
}

func TestAnchorMarshalChangeOmitsFile(t *testing.T) {
	a := Anchor{Kind: AnchorChange}
	body, _ := json.Marshal(a)
	if string(body) != `{"kind":"change"}` {
		t.Errorf("got %s", body)
	}
}

func TestAnchorValidate(t *testing.T) {
	cases := []struct {
		name string
		a    Anchor
		ok   bool
	}{
		{"line ok", Anchor{Kind: AnchorLine, Patchset: 1, File: "a.go", StartLine: 1, EndLine: 1}, true},
		{"line start>end", Anchor{Kind: AnchorLine, Patchset: 1, File: "a.go", StartLine: 5, EndLine: 1}, false},
		{"range ok", Anchor{Kind: AnchorRange, Patchset: 1, File: "a.go", StartLine: 1, EndLine: 5}, true},
		{"range start==end", Anchor{Kind: AnchorRange, Patchset: 1, File: "a.go", StartLine: 5, EndLine: 5}, false},
		{"file ok", Anchor{Kind: AnchorFile, Patchset: 1, File: "a.go"}, true},
		{"file missing path", Anchor{Kind: AnchorFile, Patchset: 1}, false},
		{"change ok", Anchor{Kind: AnchorChange}, true},
		{"unknown kind", Anchor{Kind: "weird"}, false},
		{"line missing file", Anchor{Kind: AnchorLine, Patchset: 1, StartLine: 1, EndLine: 1}, false},
		{"line missing patchset", Anchor{Kind: AnchorLine, File: "a.go", StartLine: 1, EndLine: 1}, false},
		{"line with commit_sha ok", Anchor{Kind: AnchorLine, CommitSHA: "abc", File: "a.go", StartLine: 1, EndLine: 1}, true},
		{"file with commit_sha ok", Anchor{Kind: AnchorFile, CommitSHA: "abc", File: "a.go"}, true},
		{"range with commit_sha ok", Anchor{Kind: AnchorRange, CommitSHA: "abc", File: "a.go", StartLine: 1, EndLine: 5}, true},
		{"review ok", Anchor{Kind: AnchorReview}, true},
		{"line new side ok", Anchor{Kind: AnchorLine, CommitSHA: "abc", File: "a.go", StartLine: 1, EndLine: 1, Side: SideNew}, true},
		{"line old side ok", Anchor{Kind: AnchorLine, CommitSHA: "abc", File: "a.go", StartLine: 1, EndLine: 1, Side: SideOld}, true},
		{"range old side ok", Anchor{Kind: AnchorRange, CommitSHA: "abc", File: "a.go", StartLine: 1, EndLine: 3, Side: SideOld}, true},
		{"old side needs commit_sha", Anchor{Kind: AnchorLine, Patchset: 1, File: "a.go", StartLine: 1, EndLine: 1, Side: SideOld}, false},
		{"file old side refused", Anchor{Kind: AnchorFile, CommitSHA: "abc", File: "a.go", Side: SideOld}, false},
		{"review old side refused", Anchor{Kind: AnchorReview, Side: SideOld}, false},
		{"unknown side", Anchor{Kind: AnchorLine, CommitSHA: "abc", File: "a.go", StartLine: 1, EndLine: 1, Side: "left"}, false},
	}
	for _, c := range cases {
		err := c.a.Validate()
		if c.ok && err != nil {
			t.Errorf("%s: validate err = %v; want nil", c.name, err)
		}
		if !c.ok && err == nil {
			t.Errorf("%s: validate accepted; want error", c.name)
		}
	}
}
