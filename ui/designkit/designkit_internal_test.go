package designkit

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestRewriteCSS(t *testing.T) {
	in := `@font-face{font-family:"IBM Plex Sans";src:url("/static/fonts/IBMPlexSans-Regular.woff2?v=0123456789ab") format("woff2");font-display:optional}` +
		`@font-face{src:url(/static/fonts/InterTight-Bold.woff2)}`
	out, used := rewriteCSS(in)
	want := `@font-face{font-family:"IBM Plex Sans";src:url("../fonts/IBMPlexSans-Regular.woff2") format("woff2");font-display:swap}` +
		`@font-face{src:url(../fonts/InterTight-Bold.woff2)}`
	if out != want {
		t.Errorf("rewriteCSS:\n got %s\nwant %s", out, want)
	}
	if !reflect.DeepEqual(used, []string{"IBMPlexSans-Regular.woff2", "InterTight-Bold.woff2"}) {
		t.Errorf("fonts used = %v", used)
	}
}

func TestCardGroup(t *testing.T) {
	for _, tc := range []struct {
		in    string
		group string
		ok    bool
	}{
		{"<!-- @dsCard group=\"Console\" -->\n<!DOCTYPE html>", "Console", true},
		{"<!-- @dsCard group=\"Site\" -->", "Site", true},
		{"<!DOCTYPE html>\n<!-- @dsCard group=\"Console\" -->", "", false},
		{"<!-- @dsCard group=\"\" -->\n", "", false},
		{" <!-- @dsCard group=\"Console\" -->\n", "", false},
	} {
		group, ok := CardGroup([]byte(tc.in))
		if group != tc.group || ok != tc.ok {
			t.Errorf("CardGroup(%q) = %q, %v; want %q, %v", tc.in, group, ok, tc.group, tc.ok)
		}
	}
}

// A directory that is not a bundle is never wiped.
func TestResetDirRefusesForeignDir(t *testing.T) {
	dir := t.TempDir()
	keep := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(keep, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := resetDir(dir); err == nil {
		t.Fatal("resetDir emptied a directory without cards.json")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("file removed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, manifestFile), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := resetDir(dir); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("bundle dir not emptied: %v", entries)
	}
}
