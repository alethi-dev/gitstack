package diffmap

import (
	"reflect"
	"testing"
)

func TestParseRenamesFromNameStatus(t *testing.T) {
	in := "R100\x00auth.go\x00internal/auth.go\x00" +
		"M\x00other.go\x00" +
		"A\x00new.go\x00" +
		"D\x00gone.go\x00" +
		"R85\x00moved.go\x00dest/moved.go\x00" +
		"R90\x00draft.txt\x00naïve notes.txt\x00"
	got, err := ParseRenames([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"auth.go":   "internal/auth.go",
		"moved.go":  "dest/moved.go",
		"draft.txt": "naïve notes.txt",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v want %+v", got, want)
	}
}

func TestParseRenamesEmptyInput(t *testing.T) {
	got, err := ParseRenames(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("got %+v; want empty map", got)
	}
}

func TestParseRenamesRefusesMalformedOutput(t *testing.T) {
	if _, err := ParseRenames([]byte("R100\x00auth.go\x00")); err == nil {
		t.Error("a rename missing its new path parsed")
	}
}

func TestParseRenamesHandlesCopyAsRename(t *testing.T) {
	in := "C075\x00old.go\x00new.go\x00"
	got, _ := ParseRenames([]byte(in))
	if got["old.go"] != "new.go" {
		t.Errorf("got %+v; want C as rename", got)
	}
}
