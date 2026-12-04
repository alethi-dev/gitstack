package changelog

import (
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// TestEmbeddedEntries is the gate on every shipped entry: each file parses
// and validates, and no two share a slug. A bad entry fails here, not at
// deploy time.
func TestEmbeddedEntries(t *testing.T) {
	entries, err := Load(files)
	if err != nil {
		t.Fatalf("changelog entries are invalid:\n%v", err)
	}
	if len(entries) == 0 {
		t.Fatal("no changelog entries embedded")
	}
	for i := 1; i < len(entries); i++ {
		if entries[i].Date.After(entries[i-1].Date) {
			t.Errorf("entries not newest first: %s before %s", entries[i-1].File, entries[i].File)
		}
	}
	if got := All(); len(got) != len(entries) {
		t.Errorf("All() = %d entries, Load = %d", len(got), len(entries))
	}
}

const validEntry = `---
title: Stacks can land into any branch
date: 2026-10-01
summary: Start a stack on a release branch with --base.
surface: both
gs_version: 0.7.0
highlight: true
link: /docs/reviews
link_label: How retargeting works
---

Body text.
`

func TestParseValid(t *testing.T) {
	e, err := Parse("2026-10-01-stack-bases.md", []byte(validEntry))
	if err != nil {
		t.Fatal(err)
	}
	if e.Slug != "stack-bases" || e.Title != "Stacks can land into any branch" || e.GSVersion != "0.7.0" ||
		!e.Highlight || e.Surface != SurfaceBoth || e.Body != "Body text." || e.LinkLabel != "How retargeting works" {
		t.Fatalf("parsed entry = %+v", e)
	}
	if want := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC); !e.Date.Equal(want) {
		t.Errorf("date = %v, want %v", e.Date, want)
	}
	if e.Fix {
		t.Error("fix defaults to false")
	}
	if !e.Web() || !e.CLI() {
		t.Errorf("both entry: Web=%v CLI=%v", e.Web(), e.CLI())
	}
}

func TestParseRejects(t *testing.T) {
	cases := []struct {
		name, file, edit, from, want string
	}{
		{"bad file name", "stack-bases.md", "", "", "file name"},
		{"date mismatch", "2026-10-02-stack-bases.md", "", "", "does not match"},
		{"missing title", "", "title: Stacks can land into any branch\n", "", "missing title"},
		{"missing summary", "", "summary: Start a stack on a release branch with --base.\n", "", "missing summary"},
		{"long summary", "", "summary: Start a stack on a release branch with --base.", "summary: " + strings.Repeat("x", MaxSummary+1), "cap is 160"},
		{"cli without version", "", "gs_version: 0.7.0\n", "", "needs gs_version"},
		{"web with version", "", "surface: both", "surface: web", "only for cli"},
		{"bad version", "", "gs_version: 0.7.0", "gs_version: v0.7", "not X.Y.Z"},
		{"bad surface", "", "surface: both", "surface: mobile", "not web, cli, or both"},
		{"bad highlight", "", "highlight: true", "highlight: yes please", "true or false"},
		{"bad fix", "", "highlight: true", "highlight: true\nfix: maybe", "true or false"},
		{"bad quiet", "", "highlight: true", "highlight: false\nquiet: sometimes", "true or false"},
		{"quiet highlight", "", "highlight: true", "highlight: true\nquiet: true", "cannot both be set"},
		{"link without label", "", "link_label: How retargeting works\n", "", "go together"},
		{"unknown key", "", "highlight: true", "highlight: true\nauthor: joel", "unknown frontmatter key"},
		{"em dash in title", "", "title: Stacks can land into any branch", "title: Stacks — any branch", "em dash"},
		{"en dash in summary", "", "summary: Start a stack on a release branch with --base.", "summary: Bases – at last", "en dash"},
		{"em dash in link label", "", "link_label: How retargeting works", "link_label: How — it works", "em dash"},
		{"em dash in body", "", "Body text.", "Body — text.", "em dash"},
		{"no frontmatter", "", "---\n", "", "frontmatter"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := tc.file
			if file == "" {
				file = "2026-10-01-stack-bases.md"
			}
			raw := validEntry
			if tc.edit != "" {
				raw = strings.Replace(raw, tc.edit, tc.from, 1)
			}
			_, err := Parse(file, []byte(raw))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestEnDashBetweenDigitsAllowed(t *testing.T) {
	raw := strings.Replace(validEntry, "summary: Start a stack on a release branch with --base.", "summary: Pick 1–3 reviewers.", 1)
	if _, err := Parse("2026-10-01-stack-bases.md", []byte(raw)); err != nil {
		t.Fatal(err)
	}
}

func TestLoadSortsAndRejectsDuplicateSlugs(t *testing.T) {
	web := func(date, title string) string {
		return "---\ntitle: " + title + "\ndate: " + date + "\nsummary: s\nsurface: web\n---\n"
	}
	fsys := fstest.MapFS{
		"2026-09-01-a.md":   {Data: []byte(web("2026-09-01", "Older"))},
		"2026-10-01-b.md":   {Data: []byte(web("2026-10-01", "Newer"))},
		"2026-10-01-c.md":   {Data: []byte(web("2026-10-01", "Also newer"))},
		"2026-10-02-a.md":   {Data: []byte(web("2026-10-02", "Same slug"))},
		"README.md":         {Data: []byte("not an entry")},
		"2026-10-03-bad.md": {Data: []byte("no frontmatter")},
	}
	entries, err := Load(fsys)
	if err == nil || !strings.Contains(err.Error(), `slug "a"`) || !strings.Contains(err.Error(), "2026-10-03-bad.md") {
		t.Fatalf("Load error = %v, want the duplicate slug and the bad file", err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Title)
	}
	// Newest first; the two 2026-10-01 entries tie on date and sort by title.
	if want := "Also newer,Newer,Older"; strings.Join(got, ",") != want {
		t.Fatalf("order = %v, want %s", got, want)
	}
}

func TestUnreadAndHighlight(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 10, d, 0, 0, 0, 0, time.UTC) }
	entries := []Entry{
		{Slug: "c", Date: day(3)},
		{Slug: "b", Date: day(2), Highlight: true},
		{Slug: "a", Date: day(1), Highlight: true},
	}
	if n := UnreadCount(entries, day(1).Add(12*time.Hour)); n != 2 {
		t.Errorf("UnreadCount = %d, want 2", n)
	}
	if n := UnreadCount(entries, day(3)); n != 0 {
		t.Errorf("UnreadCount at the newest date = %d, want 0", n)
	}
	if e, ok := LatestHighlight(entries); !ok || e.Slug != "b" {
		t.Errorf("LatestHighlight = %v %v, want b", e.Slug, ok)
	}
	if _, ok := LatestHighlight(entries[:1]); ok {
		t.Error("LatestHighlight found one where none is marked")
	}
}

func TestQuietNeverUnread(t *testing.T) {
	seen := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	entries := []Entry{
		{Slug: "loud", Date: seen.AddDate(0, 0, 2)},
		{Slug: "quiet", Date: seen.AddDate(0, 0, 3), Quiet: true},
	}
	if n := UnreadCount(entries, seen); n != 1 {
		t.Errorf("UnreadCount = %d, want 1 (the quiet entry never counts)", n)
	}
	if entries[1].Unread(seen) {
		t.Error("quiet entry reported unread")
	}
	raw := strings.Replace(validEntry, "highlight: true", "quiet: true", 1)
	e, err := Parse("2026-10-01-stack-bases.md", []byte(raw))
	if err != nil || !e.Quiet || e.Highlight {
		t.Fatalf("Parse quiet entry = %+v, %v", e, err)
	}
}

func TestLatestGSVersion(t *testing.T) {
	entries := []Entry{
		{Slug: "web", Surface: SurfaceWeb},
		{Slug: "new", Surface: SurfaceBoth, GSVersion: "0.7.3"},
		{Slug: "old", Surface: SurfaceCLI, GSVersion: "0.7.2"},
	}
	if v := LatestGSVersion(entries); v != "0.7.3" {
		t.Errorf("LatestGSVersion = %q, want 0.7.3", v)
	}
	if v := LatestGSVersion(entries[:1]); v != "" {
		t.Errorf("LatestGSVersion with no CLI entry = %q, want empty", v)
	}
	if LatestGSVersion(All()) == "" {
		t.Error("no embedded entry names a gs version")
	}
}
