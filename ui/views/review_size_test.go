package views

import "testing"

func TestReviewSizeText(t *testing.T) {
	tcs := []struct {
		name  string
		files int
		code  ReviewLineSummary
		noise []ReviewNoiseFile
		want  string
	}{
		{
			name:  "code only omits zero parts",
			files: 2,
			code:  ReviewLineSummary{Added: 43, Modified: 21},
			want:  "2 files · +43 ~21",
		},
		{
			name:  "generated lines in words",
			files: 9,
			code:  ReviewLineSummary{Added: 43},
			noise: []ReviewNoiseFile{
				{Path: "a_templ.go", Kind: "generated", Lines: 12},
				{Path: "b_templ.go", Kind: "generated", Lines: 9},
			},
			want: "9 files · +43 · plus 21 lines in generated files",
		},
		{
			name:  "one lock file",
			files: 1,
			code:  ReviewLineSummary{Added: 3, Removed: 1},
			noise: []ReviewNoiseFile{{Path: "bun.lock", Kind: "lock file", Lines: 1}},
			want:  "1 file · +3 -1 · plus 1 line in a lock file",
		},
		{
			name:  "mixed kinds name the mix in a fixed order",
			files: 5,
			code:  ReviewLineSummary{Removed: 4},
			noise: []ReviewNoiseFile{
				{Path: "dev/state.sh", Kind: "state file", Lines: 2},
				{Path: "go.sum", Kind: "lock file", Lines: 6},
				{Path: "x_templ.go", Kind: "generated", Lines: 10},
			},
			want: "5 files · -4 · plus 18 lines in generated, lock and state files",
		},
		{
			name:  "only noise",
			files: 1,
			noise: []ReviewNoiseFile{{Path: "package.json", Kind: "dependency manifest", Lines: 2}},
			want:  "1 file · no code changes · 2 lines in a dependency file",
		},
		{
			name:  "nothing changed",
			files: 1,
			want:  "1 file · no line changes",
		},
		{
			name:  "a noise file without line changes is not mentioned",
			files: 2,
			code:  ReviewLineSummary{Added: 1},
			noise: []ReviewNoiseFile{{Path: "dist/logo.png", Kind: "generated"}},
			want:  "2 files · +1",
		},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			if got := reviewSizeText(tc.files, tc.code, tc.noise); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}

func TestReviewDeltaTitle(t *testing.T) {
	sum := ReviewLineSummary{Added: 43, Removed: 2}
	if got, want := reviewDeltaTitle(sum, nil), "Changed lines: 43 added, 2 removed"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	noise := []ReviewNoiseFile{{Path: "go.sum", Kind: "lock file", Lines: 4}}
	if got, want := reviewDeltaTitle(sum, noise), "Lines of code: 43 added, 2 removed"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestReviewNoiseTipFiles(t *testing.T) {
	noise := []ReviewNoiseFile{
		{Path: "ui/views/review_templ.go", Kind: "generated", Lines: 21},
		{Path: "dist/empty", Kind: "generated"},
		{Path: "bun.lock", Kind: "lock file", Lines: 1},
	}
	got := reviewNoiseTipFiles(noise)
	if len(got) != 2 || got[0].Path != "ui/views/review_templ.go" || got[1].Path != "bun.lock" {
		t.Fatalf("want the two files with changed lines, got %+v", got)
	}
	if more := reviewNoiseTipMore(noise); more != 0 {
		t.Fatalf("want no overflow, got %d", more)
	}

	var many []ReviewNoiseFile
	for range noiseTipMaxFiles + 3 {
		many = append(many, ReviewNoiseFile{Path: "x_templ.go", Kind: "generated", Lines: 1})
	}
	if got := len(reviewNoiseTipFiles(many)); got != noiseTipMaxFiles {
		t.Fatalf("want the list capped at %d, got %d", noiseTipMaxFiles, got)
	}
	if more := reviewNoiseTipMore(many); more != 3 {
		t.Fatalf("want 3 more, got %d", more)
	}
}

func TestReviewStackSizeLinesLeadsWithCode(t *testing.T) {
	all := ReviewLineSummary{Added: 90, Modified: 1, Files: 2}
	code := ReviewLineSummary{Added: 1, Modified: 1, Files: 1}
	if got := reviewStackSizeLines(OpenReviewRow{DiffSummary: all, CodeDiffSummary: code}); got != code {
		t.Fatalf("want the code lines, got %+v", got)
	}
	// A review of only lock or generated files still shows its size.
	onlyNoise := OpenReviewRow{DiffSummary: all}
	if got := reviewStackSizeLines(onlyNoise); got != all {
		t.Fatalf("want all lines when there is no code, got %+v", got)
	}
}
