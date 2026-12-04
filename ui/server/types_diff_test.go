package server

import (
	"encoding/json"
	"testing"
)

func diffInt(i int) *int { return &i }

// TestFileDiff_JSONShape_TextFile pins the snake_case wire shape and the
// null-vs-number semantics for old_num/new_num (a "+" line has no old_num,
// a "-" line has no new_num). Matches spec §New JSON endpoints line 293.
func TestFileDiff_JSONShape_TextFile(t *testing.T) {
	t.Parallel()
	fd := FileDiff{
		Path:     "foo.go",
		OldPath:  nil,
		Status:   "modified",
		Binary:   false,
		TooLarge: false,
		Hunks: []DiffHunk{{
			OldStart: 1, OldLines: 2, NewStart: 1, NewLines: 3,
			Lines: []DiffLine{
				{Kind: "context", Content: "package foo", OldNum: diffInt(1), NewNum: diffInt(1)},
				{Kind: "del", Content: "old", OldNum: diffInt(2), NewNum: nil},
				{Kind: "add", Content: "new", OldNum: nil, NewNum: diffInt(2)},
			},
		}},
		TipSHA:      "abc",
		BaseSHA:     "def",
		BaseTreeSHA: "ghi",
	}
	b, err := json.Marshal(fd)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	want := `{"path":"foo.go","old_path":null,"status":"modified","binary":false,"too_large":false,"hunks":[{"old_start":1,"old_lines":2,"new_start":1,"new_lines":3,"lines":[{"kind":"context","content":"package foo","old_num":1,"new_num":1},{"kind":"del","content":"old","old_num":2,"new_num":null},{"kind":"add","content":"new","old_num":null,"new_num":2}]}],"tip_sha":"abc","base_sha":"def","base_tree_sha":"ghi"}`
	if string(b) != want {
		t.Fatalf("shape mismatch\n got: %s\nwant: %s", string(b), want)
	}
}

// TestFileDiff_JSONShape_Renamed pins old_path as a populated string on a
// rename (the only status where old_path is non-null).
func TestFileDiff_JSONShape_Renamed(t *testing.T) {
	t.Parallel()
	op := "old_name.go"
	fd := FileDiff{Path: "new_name.go", OldPath: &op, Status: "renamed", TipSHA: "a", BaseSHA: "b", BaseTreeSHA: "c", Hunks: []DiffHunk{}}
	b, _ := json.Marshal(fd)
	want := `{"path":"new_name.go","old_path":"old_name.go","status":"renamed","binary":false,"too_large":false,"hunks":[],"tip_sha":"a","base_sha":"b","base_tree_sha":"c"}`
	if string(b) != want {
		t.Fatalf("rename shape mismatch\n got: %s\nwant: %s", string(b), want)
	}
}

// TestFileDiff_JSONShape_Binary pins binary → null hunks.
func TestFileDiff_JSONShape_Binary(t *testing.T) {
	t.Parallel()
	fd := FileDiff{Path: "logo.png", Status: "modified", Binary: true, TipSHA: "a", BaseSHA: "b", BaseTreeSHA: "c"}
	b, _ := json.Marshal(fd)
	want := `{"path":"logo.png","old_path":null,"status":"modified","binary":true,"too_large":false,"hunks":null,"tip_sha":"a","base_sha":"b","base_tree_sha":"c"}`
	if string(b) != want {
		t.Fatalf("binary shape mismatch\n got: %s\nwant: %s", string(b), want)
	}
}
