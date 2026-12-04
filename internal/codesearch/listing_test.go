package codesearch

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestValidSHA(t *testing.T) {
	for _, s := range []string{strings.Repeat("a", 40), strings.Repeat("0", 64), "0123456789abcdef0123456789abcdef01234567"} {
		if !ValidSHA(s) {
			t.Errorf("ValidSHA(%q) = false", s)
		}
	}
	for _, s := range []string{
		"", "main", "HEAD", strings.Repeat("a", 39), strings.Repeat("a", 41), strings.Repeat("A", 40),
		"--open-files-in-pager=touch", "-" + strings.Repeat("a", 39), strings.Repeat("a", 39) + "\n",
		strings.Repeat("g", 40), strings.Repeat("a", 63),
	} {
		if ValidSHA(s) {
			t.Errorf("ValidSHA(%q) = true", s)
		}
	}
}

func TestParseLsTree(t *testing.T) {
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	out := "100644 blob " + a + "      12\tsrc/main.go\x00" +
		"160000 commit " + b + "       -\tvendor/sub\x00" +
		"120000 blob " + b + "       7\tlink\x00" +
		"100755 blob " + b + "     300\tweird\nname\twith tab\x00"
	l, err := parseLsTree(strings.NewReader(out), 100)
	if err != nil {
		t.Fatal(err)
	}
	want := []Entry{
		{Path: "link", Blob: b, Size: 7, Mode: "120000"},
		{Path: "src/main.go", Blob: a, Size: 12, Mode: "100644"},
		{Path: "weird\nname\twith tab", Blob: b, Size: 300, Mode: "100755"},
	}
	if len(l.Entries) != len(want) {
		t.Fatalf("entries = %+v", l.Entries)
	}
	for i := range want {
		if l.Entries[i] != want[i] {
			t.Errorf("entry %d = %+v; want %+v", i, l.Entries[i], want[i])
		}
	}
	if l.Truncated {
		t.Error("truncated")
	}

	l, err = parseLsTree(strings.NewReader(out), 1)
	if err != nil || len(l.Entries) != 1 || !l.Truncated {
		t.Fatalf("limit 1: %+v, %v", l, err)
	}

	for _, bad := range []string{
		"100644 blob " + a + " 12 no-tab\x00",
		"100644 blob not-hex-at-all-" + strings.Repeat("x", 30) + " 12\tp\x00",
		"100644 blob " + a + " -3\tp\x00",
		"100644 blob\tp\x00",
	} {
		if _, err := parseLsTree(strings.NewReader(bad), 10); err == nil {
			t.Errorf("parseLsTree(%q) accepted", bad)
		}
	}
}

func TestListing(t *testing.T) {
	gitDir, sha := newTestRepo(t,
		testFile{path: "b/two.go", body: "package b\n"},
		testFile{path: "a.txt", body: "hello\n"},
		testFile{path: "odd\nname.txt", body: "x"},
	)
	rec := &argvRecorder{}
	e := New(Options{Command: rec.command})
	defer e.Close()
	l, err := e.Listing(context.Background(), gitDir, sha)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, ent := range l.Entries {
		paths = append(paths, ent.Path)
		if !ValidSHA(ent.Blob) {
			t.Errorf("blob id %q", ent.Blob)
		}
	}
	if got := strings.Join(paths, ","); got != "a.txt,b/two.go,odd\nname.txt" {
		t.Fatalf("paths = %q", got)
	}
	if l.Entries[0].Size != 6 {
		t.Errorf("a.txt size = %d", l.Entries[0].Size)
	}
	// Cached: a second call runs no git.
	if _, err := e.Listing(context.Background(), gitDir, sha); err != nil {
		t.Fatal(err)
	}
	if n := len(rec.snapshot()); n != 1 {
		t.Fatalf("git calls = %d; want 1", n)
	}
	assertOnlySafeArgv(t, rec, gitDir)
}

func TestListing_RejectsUnresolvedRevisions(t *testing.T) {
	gitDir, _ := newTestRepo(t, testFile{path: "a", body: "a"})
	rec := &argvRecorder{}
	e := New(Options{Command: rec.command})
	for _, rev := range []string{"main", "HEAD", "--output=/tmp/x", "-O", "$(id)", "a;b", "HEAD\n", "HEAD\x00", strings.Repeat("A", 40)} {
		if _, err := e.Listing(context.Background(), gitDir, rev); !errors.Is(err, ErrBadRevision) {
			t.Errorf("Listing(%q) err = %v; want ErrBadRevision", rev, err)
		}
	}
	if n := len(rec.snapshot()); n != 0 {
		t.Fatalf("an unresolved revision reached git: %+v", rec.snapshot())
	}
}

func TestListing_UnknownCommit(t *testing.T) {
	gitDir, _ := newTestRepo(t, testFile{path: "a", body: "a"})
	e := New(Options{})
	if _, err := e.Listing(context.Background(), gitDir, strings.Repeat("1", 40)); err == nil {
		t.Fatal("listing of a missing commit succeeded")
	}
}

func TestListing_TruncatesAtCap(t *testing.T) {
	gitDir, sha := newTestRepo(t,
		testFile{path: "a", body: "a"}, testFile{path: "b", body: "b"}, testFile{path: "c", body: "c"})
	e := New(Options{MaxListingEntries: 2})
	l, err := e.Listing(context.Background(), gitDir, sha)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Entries) != 2 || !l.Truncated {
		t.Fatalf("listing = %+v", l)
	}
}

// A commit id that exists in one repo is looked up per repo: another
// repo's cached listing is never served for it.
func TestListing_CacheIsPerRepo(t *testing.T) {
	private, sha := newTestRepo(t, testFile{path: "secret.txt", body: "hunter2"})
	public, _ := newTestRepo(t, testFile{path: "readme.txt", body: "hi"})
	e := New(Options{})
	if _, err := e.Listing(context.Background(), private, sha); err != nil {
		t.Fatal(err)
	}
	if l, err := e.Listing(context.Background(), public, sha); err == nil {
		t.Fatalf("public repo listed the private commit: %+v", l)
	}
}

func TestLRU(t *testing.T) {
	c := newLRU[string, int](10)
	c.put("a", 1, 4)
	c.put("b", 2, 4)
	c.get("a") // a is now most recent
	c.put("c", 3, 4)
	if _, ok := c.get("b"); ok {
		t.Error("b survived eviction")
	}
	if _, ok := c.get("a"); !ok {
		t.Error("a was evicted")
	}
	c.put("huge", 9, 11)
	if _, ok := c.get("huge"); ok {
		t.Error("over-budget entry stored")
	}
	if n, cost := c.size(); n != 2 || cost != 8 {
		t.Errorf("size = %d, %d", n, cost)
	}
}
