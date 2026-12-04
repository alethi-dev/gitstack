package diffmap

import (
	"reflect"
	"testing"
)

func TestParseHunksHeaderShapes(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []Hunk
	}{
		{
			name: "implicit count of 1",
			in:   "@@ -42 +42 @@\n",
			want: []Hunk{{OldStart: 42, OldCount: 1, NewStart: 42, NewCount: 1}},
		},
		{
			name: "explicit counts",
			in:   "@@ -30,6 +33,6 @@\n",
			want: []Hunk{{OldStart: 30, OldCount: 6, NewStart: 33, NewCount: 6}},
		},
		{
			name: "pure insertion",
			in:   "@@ -0,0 +1,3 @@\n",
			want: []Hunk{{OldStart: 0, OldCount: 0, NewStart: 1, NewCount: 3}},
		},
		{
			name: "pure deletion",
			in:   "@@ -10,5 +9,0 @@\n",
			want: []Hunk{{OldStart: 10, OldCount: 5, NewStart: 9, NewCount: 0}},
		},
		{
			name: "two hunks",
			in: `@@ -0,0 +1,3 @@
+// header A
+// header B
+// header C
@@ -30,6 +33,6 @@
-line 30
-line 31
-line 32
-line 33
-line 34
-line 35
+modified line 30
+modified line 31
+modified line 32
+modified line 33
+modified line 34
+modified line 35
`,
			want: []Hunk{
				{OldStart: 0, OldCount: 0, NewStart: 1, NewCount: 3},
				{OldStart: 30, OldCount: 6, NewStart: 33, NewCount: 6},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseHunks([]byte(tc.in))
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v want %+v", got, tc.want)
			}
		})
	}
}

func TestParseHunksIgnoresFileHeaders(t *testing.T) {
	in := `diff --git a/auth.go b/auth.go
index abc..def 100644
--- a/auth.go
+++ b/auth.go
@@ -42 +42 @@
-old
+new
`
	got, err := ParseHunks([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].OldStart != 42 {
		t.Errorf("got %+v", got)
	}
}

func TestParseHunksRejectsMalformedHeader(t *testing.T) {
	if _, err := ParseHunks([]byte("@@ broken @@\n")); err == nil {
		t.Errorf("accepted malformed header")
	}
}

func TestParseHunksEmptyInputIsNoHunks(t *testing.T) {
	got, err := ParseHunks(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("got %+v; want empty", got)
	}
}
