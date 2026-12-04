package socket

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// --- normalizeSliceDiff unit tests -------------------------------------------

func TestNormalizeSliceDiffHunkOffsetShift(t *testing.T) {
	// Identical patch content applied at different absolute offsets (the #246
	// shape: a lower review inserted lines above this slice's hunk) must
	// normalize equal. Section headings after the second @@ differ too.
	oldDiff := "diff --git a/f.go b/f.go\n" +
		"index 1111111..2222222 100644\n" +
		"--- a/f.go\n" +
		"+++ b/f.go\n" +
		"@@ -198,6 +198,7 @@ func foo() {\n" +
		" ctx\n" +
		"+added\n" +
		" ctx2\n"
	newDiff := "diff --git a/f.go b/f.go\n" +
		"index 3333333..4444444 100644\n" +
		"--- a/f.go\n" +
		"+++ b/f.go\n" +
		"@@ -201,6 +220,7 @@ func bar() {\n" +
		" ctx\n" +
		"+added\n" +
		" ctx2\n"
	if !bytes.Equal(normalizeSliceDiff([]byte(oldDiff)), normalizeSliceDiff([]byte(newDiff))) {
		t.Errorf("shifted-offset diffs did not normalize equal:\nold: %q\nnew: %q",
			normalizeSliceDiff([]byte(oldDiff)), normalizeSliceDiff([]byte(newDiff)))
	}
}

func TestNormalizeSliceDiffCountsPreserved(t *testing.T) {
	// Same start offsets but different line counts must stay unequal: the
	// counts carry hunk-partitioning information.
	a := "@@ -198,6 +198,7 @@ func foo() {\n ctx\n"
	b := "@@ -198,6 +198,8 @@ func foo() {\n ctx\n"
	if bytes.Equal(normalizeSliceDiff([]byte(a)), normalizeSliceDiff([]byte(b))) {
		t.Error("differing hunk counts normalized equal")
	}
}

func TestNormalizeSliceDiffOmittedCountIsOne(t *testing.T) {
	// "@@ -5 +9 @@" means count 1 on both sides; it must normalize the same
	// as an explicit ",1" at a different offset.
	a := "@@ -5 +9 @@\n-x\n+y\n"
	b := "@@ -70,1 +80,1 @@ section\n-x\n+y\n"
	if !bytes.Equal(normalizeSliceDiff([]byte(a)), normalizeSliceDiff([]byte(b))) {
		t.Errorf("omitted count did not normalize to explicit 1: %q vs %q",
			normalizeSliceDiff([]byte(a)), normalizeSliceDiff([]byte(b)))
	}
}

func TestNormalizeSliceDiffTextIndexStripped(t *testing.T) {
	got := normalizeSliceDiff([]byte(
		"diff --git a/f.go b/f.go\n" +
			"index 1111111..2222222 100644\n" +
			"--- a/f.go\n" +
			"+++ b/f.go\n" +
			"@@ -1,1 +1,1 @@\n-a\n+b\n"))
	if bytes.Contains(got, []byte("index ")) {
		t.Errorf("text index line survived normalization: %q", got)
	}
}

func TestNormalizeSliceDiffBinaryIndexKept(t *testing.T) {
	// For a binary section the blob pair is the only content signal.
	oldDiff := "diff --git a/b.bin b/b.bin\n" +
		"index aaaaaaa..ccccccc 100644\n" +
		"Binary files a/b.bin and b/b.bin differ\n"
	newDiff := "diff --git a/b.bin b/b.bin\n" +
		"index bbbbbbb..ccccccc 100644\n" +
		"Binary files a/b.bin and b/b.bin differ\n"
	if !bytes.Contains(normalizeSliceDiff([]byte(oldDiff)), []byte("index aaaaaaa..ccccccc 100644")) {
		t.Errorf("binary index line was stripped: %q", normalizeSliceDiff([]byte(oldDiff)))
	}
	if bytes.Equal(normalizeSliceDiff([]byte(oldDiff)), normalizeSliceDiff([]byte(newDiff))) {
		t.Error("binary sections with different blob pairs normalized equal")
	}
}

func TestNormalizeSliceDiffContentAndModeLinesUntouched(t *testing.T) {
	// Whitespace inside content lines stays significant; mode-change, file
	// headers, and no-newline markers pass through byte-exact.
	in := "diff --git a/f b/f\n" +
		"old mode 100644\n" +
		"new mode 100755\n" +
		"--- a/f\n" +
		"+++ b/f\n" +
		"@@ -1,2 +1,2 @@\n" +
		"-x \n" +
		"+x\n" +
		" tail\n" +
		"\\ No newline at end of file\n"
	want := strings.Replace(in, "@@ -1,2 +1,2 @@", "@@ -,2 +,2 @@", 1)
	if got := normalizeSliceDiff([]byte(in)); string(got) != want {
		t.Errorf("normalize rewrote more than headers:\ngot:  %q\nwant: %q", got, want)
	}
}

// --- real-git Classify regression tests (issue #246) -------------------------

func writeWorkFile(t *testing.T, tr *testRepo, name string, content []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(tr.work, name), content, 0o644); err != nil {
		t.Fatal(err)
	}
}

// demoFile builds a 40-line file. extraTop lines are inserted near the top;
// editBottom rewrites line 35, far enough from the top insertion that the
// two hunks share no context lines.
func demoFile(extraTop []string, editBottom bool) []byte {
	var b strings.Builder
	b.WriteString("package demo\n")
	for _, l := range extraTop {
		b.WriteString(l + "\n")
	}
	for i := 2; i <= 40; i++ {
		if i == 35 && editBottom {
			b.WriteString("line 35 changed by the upper review\n")
			continue
		}
		fmt.Fprintf(&b, "line %02d\n", i)
	}
	return []byte(b.String())
}

func rawGitDiff(t *testing.T, tr *testRepo, base, tip string) []byte {
	t.Helper()
	out, err := exec.Command("git", "--git-dir", tr.bare,
		"diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--no-color", base, tip).Output()
	if err != nil {
		t.Fatalf("raw git diff %s %s: %v", base, tip, err)
	}
	return out
}

// TestClassifyRebaseShiftedHunksRealGit is the regression test for issue
// #246: a lower review's amend inserts lines above this slice's hunk, the
// slice rebases cleanly with byte-identical patch content, but the raw diff
// bytes differ in index blob SHAs and @@ start offsets. Classify must call
// this a rebase so LGTMs stick.
func TestClassifyRebaseShiftedHunksRealGit(t *testing.T) {
	tr := newTestRepo(t)
	extra := []string{"import alpha", "import beta", "import gamma"}

	// Old slice: base B, tip X editing line 35.
	tr.git("checkout", "-b", "old-slice")
	writeWorkFile(t, tr, "demo.txt", demoFile(nil, false))
	tr.git("add", "demo.txt")
	tr.git("commit", "-m", "base v1")
	baseOld := tr.revParse("HEAD")
	writeWorkFile(t, tr, "demo.txt", demoFile(nil, true))
	tr.git("add", "demo.txt")
	tr.git("commit", "-m", "upper edit")
	tipOld := tr.revParse("HEAD")

	// New slice: lower review's amend added lines near the top (B'), and the
	// same upper edit re-applied on top (X').
	tr.git("checkout", "-b", "new-slice", "main")
	writeWorkFile(t, tr, "demo.txt", demoFile(extra, false))
	tr.git("add", "demo.txt")
	tr.git("commit", "-m", "base v2")
	baseNew := tr.revParse("HEAD")
	writeWorkFile(t, tr, "demo.txt", demoFile(extra, true))
	tr.git("add", "demo.txt")
	tr.git("commit", "-m", "upper edit rebased")
	tipNew := tr.revParse("HEAD")

	tr.pushBranch("old-slice", "refs/heads/old-slice")
	tr.pushBranch("new-slice", "refs/heads/new-slice")

	// Scenario guard: the raw diff bytes must actually differ (index lines
	// and hunk offsets), otherwise this test would pass without any fix.
	if bytes.Equal(rawGitDiff(t, tr, baseOld, tipOld), rawGitDiff(t, tr, baseNew, tipNew)) {
		t.Fatal("test scenario is degenerate: raw diffs are byte-identical")
	}

	oracle := newGitTreeOracle(tr.bare, nil)
	k, err := Classify(context.Background(),
		rowInManifest{ReviewID: "R2", TipSHA: tipOld, BaseSHA: baseOld},
		rowInManifest{ReviewID: "R2", TipSHA: tipNew, BaseSHA: baseNew},
		oracle)
	if err != nil {
		t.Fatal(err)
	}
	if k != store.PatchsetKindRebase {
		t.Errorf("kind = %s, want rebase (issue #246: content-identical slice after clean rebase)", k)
	}
}

// stanzaFile builds rules.yaml as 6 byte-identical 3-line stanzas. When
// editStanza is nonzero, that stanza's action line flips from allow to deny;
// every other byte is identical, so editing stanza 2 and editing stanza 4
// produce byte-identical hunk bodies at different offsets.
func stanzaFile(editStanza int) []byte {
	var b strings.Builder
	for i := 1; i <= 6; i++ {
		b.WriteString("- match: request\n")
		if i == editStanza {
			b.WriteString("  action: deny\n")
		} else {
			b.WriteString("  action: allow\n")
		}
		b.WriteString("  weight: 1\n")
	}
	return []byte(b.String())
}

// TestClassifyMovedEditIdenticalStanzasRealGit covers the unsound corner of
// offset normalization: the old tip edits stanza 2, the new tip edits stanza
// 4 with the byte-identical edit, from the SAME base. The normalized slice
// diffs compare byte-equal (identical hunk bodies, offsets dropped), but the
// trees materially differ, so Classify must NOT report rebase. The new tip is
// a sibling commit of the old tip (not a descendant): a moved edit appended
// as a new commit on top would legitimately be fast_forward, while a sibling
// rewrite must be force_push.
func TestClassifyMovedEditIdenticalStanzasRealGit(t *testing.T) {
	tr := newTestRepo(t)

	tr.git("checkout", "-b", "stanza-base")
	writeWorkFile(t, tr, "rules.yaml", stanzaFile(0))
	tr.git("add", "rules.yaml")
	tr.git("commit", "-m", "base stanzas")
	base := tr.revParse("HEAD")

	tr.git("checkout", "-b", "stanza-old")
	writeWorkFile(t, tr, "rules.yaml", stanzaFile(2))
	tr.git("add", "rules.yaml")
	tr.git("commit", "-m", "edit stanza 2")
	tipOld := tr.revParse("HEAD")

	tr.git("checkout", "-b", "stanza-new", "stanza-base")
	writeWorkFile(t, tr, "rules.yaml", stanzaFile(4))
	tr.git("add", "rules.yaml")
	tr.git("commit", "-m", "edit stanza 4")
	tipNew := tr.revParse("HEAD")

	tr.pushBranch("stanza-old", "refs/heads/stanza-old")
	tr.pushBranch("stanza-new", "refs/heads/stanza-new")

	oracle := newGitTreeOracle(tr.bare, nil)

	// Scenario guard: the normalized slice diffs must compare byte-equal,
	// otherwise the moved edit would be caught by the plain byte comparison
	// and this test would pass without the replay confirmation.
	oldDiff, err := oracle.SliceDiff(context.Background(), base, tipOld)
	if err != nil {
		t.Fatal(err)
	}
	newDiff, err := oracle.SliceDiff(context.Background(), base, tipNew)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(oldDiff, newDiff) {
		t.Fatalf("test scenario is degenerate: normalized diffs differ\nold: %q\nnew: %q", oldDiff, newDiff)
	}

	k, err := Classify(context.Background(),
		rowInManifest{ReviewID: "R2", TipSHA: tipOld, BaseSHA: base},
		rowInManifest{ReviewID: "R2", TipSHA: tipNew, BaseSHA: base},
		oracle)
	if err != nil {
		t.Fatal(err)
	}
	if k != store.PatchsetKindForcePush {
		t.Errorf("kind = %s, want force_push (identical edit moved to a different stanza)", k)
	}
}

// TestClassifyWhitespaceOnlyChangeRealGit: a whitespace-only revision to a
// changed line is still a revision. Normalization must not adopt patch-id's
// whitespace insensitivity.
func TestClassifyWhitespaceOnlyChangeRealGit(t *testing.T) {
	tr := newTestRepo(t)

	tr.git("checkout", "-b", "ws-base")
	writeWorkFile(t, tr, "demo.txt", demoFile(nil, false))
	tr.git("add", "demo.txt")
	tr.git("commit", "-m", "base")
	base := tr.revParse("HEAD")

	tr.git("checkout", "-b", "ws-old")
	writeWorkFile(t, tr, "demo.txt", demoFile(nil, true))
	tr.git("add", "demo.txt")
	tr.git("commit", "-m", "upper edit")
	tipOld := tr.revParse("HEAD")

	// Same edit, but the changed line gains a trailing space.
	tr.git("checkout", "-b", "ws-new", "ws-base")
	content := bytes.Replace(demoFile(nil, true),
		[]byte("line 35 changed by the upper review\n"),
		[]byte("line 35 changed by the upper review \n"), 1)
	writeWorkFile(t, tr, "demo.txt", content)
	tr.git("add", "demo.txt")
	tr.git("commit", "-m", "upper edit ws")
	tipNew := tr.revParse("HEAD")

	tr.pushBranch("ws-old", "refs/heads/ws-old")
	tr.pushBranch("ws-new", "refs/heads/ws-new")

	oracle := newGitTreeOracle(tr.bare, nil)
	k, err := Classify(context.Background(),
		rowInManifest{ReviewID: "R2", TipSHA: tipOld, BaseSHA: base},
		rowInManifest{ReviewID: "R2", TipSHA: tipNew, BaseSHA: base},
		oracle)
	if err != nil {
		t.Fatal(err)
	}
	if k != store.PatchsetKindForcePush {
		t.Errorf("kind = %s, want force_push (whitespace-only change is still a revision)", k)
	}
}

// TestClassifyBinaryRevisionRealGit: a binary content change must classify
// as a revision. The "Binary files ... differ" text is identical for any two
// binary revisions, so this only holds because the index blob pair is kept
// for binary sections.
func TestClassifyBinaryRevisionRealGit(t *testing.T) {
	tr := newTestRepo(t)

	tr.git("checkout", "-b", "bin-base")
	writeWorkFile(t, tr, "demo.txt", demoFile(nil, false))
	tr.git("add", "demo.txt")
	tr.git("commit", "-m", "base")
	base := tr.revParse("HEAD")

	tr.git("checkout", "-b", "bin-old")
	writeWorkFile(t, tr, "blob.bin", []byte{0x00, 0x01, 0x02, 0xff})
	tr.git("add", "blob.bin")
	tr.git("commit", "-m", "add binary v1")
	tipOld := tr.revParse("HEAD")

	tr.git("checkout", "-b", "bin-new", "bin-base")
	writeWorkFile(t, tr, "blob.bin", []byte{0x00, 0x01, 0x03, 0xff})
	tr.git("add", "blob.bin")
	tr.git("commit", "-m", "add binary v2")
	tipNew := tr.revParse("HEAD")

	tr.pushBranch("bin-old", "refs/heads/bin-old")
	tr.pushBranch("bin-new", "refs/heads/bin-new")

	oracle := newGitTreeOracle(tr.bare, nil)
	k, err := Classify(context.Background(),
		rowInManifest{ReviewID: "R2", TipSHA: tipOld, BaseSHA: base},
		rowInManifest{ReviewID: "R2", TipSHA: tipNew, BaseSHA: base},
		oracle)
	if err != nil {
		t.Fatal(err)
	}
	if k != store.PatchsetKindForcePush {
		t.Errorf("kind = %s, want force_push (binary content changed)", k)
	}
}

// TestClassifyBinaryUntouchedAcrossRebaseRealGit: a slice that adds a binary
// and edits a text file rebases over a lower amend that only shifts the text
// hunk. The added binary's blob pair is identical in both slices (0000000..
// same content SHA), so the kept index line does not block the rebase
// classification.
func TestClassifyBinaryUntouchedAcrossRebaseRealGit(t *testing.T) {
	tr := newTestRepo(t)
	extra := []string{"import alpha", "import beta", "import gamma"}

	tr.git("checkout", "-b", "bu-old")
	writeWorkFile(t, tr, "demo.txt", demoFile(nil, false))
	tr.git("add", "demo.txt")
	tr.git("commit", "-m", "base v1")
	baseOld := tr.revParse("HEAD")
	writeWorkFile(t, tr, "demo.txt", demoFile(nil, true))
	writeWorkFile(t, tr, "blob.bin", []byte{0x00, 0x01, 0x02, 0xff})
	tr.git("add", "demo.txt", "blob.bin")
	tr.git("commit", "-m", "upper edit + binary")
	tipOld := tr.revParse("HEAD")

	tr.git("checkout", "-b", "bu-new", "main")
	writeWorkFile(t, tr, "demo.txt", demoFile(extra, false))
	tr.git("add", "demo.txt")
	tr.git("commit", "-m", "base v2")
	baseNew := tr.revParse("HEAD")
	writeWorkFile(t, tr, "demo.txt", demoFile(extra, true))
	writeWorkFile(t, tr, "blob.bin", []byte{0x00, 0x01, 0x02, 0xff})
	tr.git("add", "demo.txt", "blob.bin")
	tr.git("commit", "-m", "upper edit + binary rebased")
	tipNew := tr.revParse("HEAD")

	tr.pushBranch("bu-old", "refs/heads/bu-old")
	tr.pushBranch("bu-new", "refs/heads/bu-new")

	oracle := newGitTreeOracle(tr.bare, nil)
	k, err := Classify(context.Background(),
		rowInManifest{ReviewID: "R2", TipSHA: tipOld, BaseSHA: baseOld},
		rowInManifest{ReviewID: "R2", TipSHA: tipNew, BaseSHA: baseNew},
		oracle)
	if err != nil {
		t.Fatal(err)
	}
	if k != store.PatchsetKindRebase {
		t.Errorf("kind = %s, want rebase (binary untouched, text hunk merely shifted)", k)
	}
}

// TestClassifyBinaryBaseRewrittenConservativeRealGit documents the deliberate
// conservative behavior: when the slice modifies a binary whose BASE blob was
// rewritten by a lower review, the kept index lines differ even though this
// slice's resulting binary is identical, so Classify reports force_push
// rather than rebase. Losing an LGTM here is the safe direction; the blob
// pair is the only content signal a binary section carries.
func TestClassifyBinaryBaseRewrittenConservativeRealGit(t *testing.T) {
	tr := newTestRepo(t)

	tr.git("checkout", "-b", "bc-old")
	writeWorkFile(t, tr, "blob.bin", []byte{0x00, 0xaa})
	tr.git("add", "blob.bin")
	tr.git("commit", "-m", "base binary v1")
	baseOld := tr.revParse("HEAD")
	writeWorkFile(t, tr, "blob.bin", []byte{0x00, 0xff})
	tr.git("add", "blob.bin")
	tr.git("commit", "-m", "upper binary edit")
	tipOld := tr.revParse("HEAD")

	tr.git("checkout", "-b", "bc-new", "main")
	writeWorkFile(t, tr, "blob.bin", []byte{0x00, 0xbb})
	tr.git("add", "blob.bin")
	tr.git("commit", "-m", "base binary v1 amended")
	baseNew := tr.revParse("HEAD")
	writeWorkFile(t, tr, "blob.bin", []byte{0x00, 0xff})
	tr.git("add", "blob.bin")
	tr.git("commit", "-m", "upper binary edit re-applied")
	tipNew := tr.revParse("HEAD")

	tr.pushBranch("bc-old", "refs/heads/bc-old")
	tr.pushBranch("bc-new", "refs/heads/bc-new")

	oracle := newGitTreeOracle(tr.bare, nil)
	k, err := Classify(context.Background(),
		rowInManifest{ReviewID: "R2", TipSHA: tipOld, BaseSHA: baseOld},
		rowInManifest{ReviewID: "R2", TipSHA: tipNew, BaseSHA: baseNew},
		oracle)
	if err != nil {
		t.Fatal(err)
	}
	if k != store.PatchsetKindForcePush {
		t.Errorf("kind = %s, want force_push (conservative: base binary blob rewritten below)", k)
	}
}
