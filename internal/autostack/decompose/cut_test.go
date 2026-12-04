package decompose

import "testing"

func changes(paths ...string) []FileChange {
	out := make([]FileChange, len(paths))
	for i, p := range paths {
		out[i] = FileChange{Path: p, Status: Modified}
	}
	return out
}

func TestCutValidate(t *testing.T) {
	all := changes("a.go", "b.go", "c.go")
	cases := []struct {
		name    string
		cut     Cut
		wantErr bool
	}{
		{"happy: full partition", Cut{Units: []Unit{
			{Title: "u1", Files: []string{"a.go"}},
			{Title: "u2", Files: []string{"b.go", "c.go"}},
		}}, false},
		{"missing file", Cut{Units: []Unit{
			{Title: "u1", Files: []string{"a.go", "b.go"}},
		}}, true},
		{"unknown file", Cut{Units: []Unit{
			{Title: "u1", Files: []string{"a.go", "b.go", "c.go", "z.go"}},
		}}, true},
		{"duplicate file across units", Cut{Units: []Unit{
			{Title: "u1", Files: []string{"a.go", "b.go"}},
			{Title: "u2", Files: []string{"b.go", "c.go"}},
		}}, true},
		{"empty unit", Cut{Units: []Unit{
			{Title: "u1", Files: []string{"a.go", "b.go", "c.go"}},
			{Title: "u2", Files: []string{}},
		}}, true},
		{"untitled unit", Cut{Units: []Unit{
			{Title: "", Files: []string{"a.go", "b.go", "c.go"}},
		}}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.cut.Validate(all)
			if (err != nil) != c.wantErr {
				t.Fatalf("Validate() err = %v, wantErr = %v", err, c.wantErr)
			}
		})
	}
}
