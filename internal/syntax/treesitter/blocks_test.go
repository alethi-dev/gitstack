package treesitter

import "testing"

// enclosingBlock is the smallest block range containing the 1-based line —
// the selection diff-context reveals apply to BlockRanges output; kept here
// to pin each language's query semantics.
func enclosingBlock(t *testing.T, langID, src string, line int) (LineRange, bool) {
	t.Helper()
	ranges, ok, err := BlockRanges(langID, []byte(src))
	if err != nil {
		t.Fatalf("BlockRanges(%q): %v", langID, err)
	}
	if !ok {
		return LineRange{}, false
	}
	best := LineRange{}
	found := false
	for _, r := range ranges {
		if line < r.StartLine || line > r.EndLine {
			continue
		}
		if !found || r.EndLine-r.StartLine < best.EndLine-best.StartLine {
			best, found = r, true
		}
	}
	return best, found
}

const goBlockSrc = `package b

func Alpha() int {
	x := 1
	y := 2
	return x + y
}

func Beta() {}
`

func TestBlockRanges_Go(t *testing.T) {
	// Line 5 (y := 2) sits inside Alpha, which spans lines 3-7.
	r, ok := enclosingBlock(t, "go", goBlockSrc, 5)
	if !ok {
		t.Fatal("expected a block for a line inside Alpha")
	}
	if r.StartLine != 3 || r.EndLine != 7 {
		t.Fatalf("block = %+v, want lines 3-7", r)
	}
	// Line 9 is Beta's single-line declaration.
	r, ok = enclosingBlock(t, "go", goBlockSrc, 9)
	if !ok || r.StartLine != 9 || r.EndLine != 9 {
		t.Fatalf("Beta block = %+v ok=%v, want 9-9", r, ok)
	}
	// Line 2 (blank, top level) is in no block.
	if _, ok := enclosingBlock(t, "go", goBlockSrc, 2); ok {
		t.Fatal("top-level blank line should have no enclosing block")
	}
	// Out-of-file lines are in no block.
	if _, ok := enclosingBlock(t, "go", goBlockSrc, 100); ok {
		t.Fatal("line past EOF should have no enclosing block")
	}
}

func TestBlockRanges_SmallestWins(t *testing.T) {
	src := `class C:
    def m(self):
        return 1

    def n(self):
        return 2
`
	// Line 2 is both in class C (1-6) and def m (2-3); the method wins.
	r, ok := enclosingBlock(t, "python", src, 2)
	if !ok {
		t.Fatal("expected a block for a line inside def m")
	}
	if r.StartLine != 2 || r.EndLine != 3 {
		t.Fatalf("block = %+v, want 2-3 (innermost def)", r)
	}
	// Line 4 (blank between methods) falls back to the class body.
	r, ok = enclosingBlock(t, "python", src, 4)
	if !ok || r.StartLine != 1 {
		t.Fatalf("block = %+v ok=%v, want class from line 1", r, ok)
	}
}

func TestBlockRanges_TypeScriptAndRust(t *testing.T) {
	ts := `export function f(): number {
  const x = 1;
  return x;
}
`
	r, ok := enclosingBlock(t, "typescript", ts, 2)
	if !ok || r.StartLine != 1 || r.EndLine != 4 {
		t.Fatalf("typescript block = %+v ok=%v, want 1-4", r, ok)
	}
	rs := `fn main() {
    let a = 1;
    println!("{}", a);
}
`
	r, ok = enclosingBlock(t, "rust", rs, 3)
	if !ok || r.StartLine != 1 || r.EndLine != 4 {
		t.Fatalf("rust block = %+v ok=%v, want 1-4", r, ok)
	}
}

func TestBlockRanges_TemplAndGsx(t *testing.T) {
	templSrc := "package v\n\ntempl Card(title string) {\n\t<div>\n\t\t{ title }\n\t</div>\n}\n"
	// Line 5 ({ title }) sits inside the Card component, lines 3-7.
	if r, ok := enclosingBlock(t, "templ", templSrc, 5); !ok || r.StartLine != 3 || r.EndLine != 7 {
		t.Fatalf("templ block = %+v ok=%v, want 3-7", r, ok)
	}
	gsxSrc := "package v\n\ntempl Card(title string) {\n\t<div>\n\t\t<span>{title}</span>\n\t</div>\n}\n"
	if r, ok := enclosingBlock(t, "gsx", gsxSrc, 5); !ok || r.StartLine != 3 || r.EndLine != 7 {
		t.Fatalf("gsx block = %+v ok=%v, want 3-7", r, ok)
	}
}

func TestSupportsBlocks(t *testing.T) {
	for _, lang := range []string{"go", "python", "javascript", "typescript", "tsx", "rust", "bash", "templ", "gsx"} {
		if !SupportsBlocks(lang) {
			t.Errorf("SupportsBlocks(%q) = false, want true", lang)
		}
	}
	for _, lang := range []string{"yaml", "json", "markdown", "html", "css", "", "cobol"} {
		if SupportsBlocks(lang) {
			t.Errorf("SupportsBlocks(%q) = true, want false", lang)
		}
	}
	// No block query → graceful ok=false, not an error.
	if _, ok, err := BlockRanges("yaml", []byte("a: 1\n")); ok || err != nil {
		t.Fatalf("yaml BlockRanges ok=%v err=%v, want false,nil", ok, err)
	}
}
