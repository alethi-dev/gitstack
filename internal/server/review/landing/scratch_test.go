package landing

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// fileChange is one file a test commit writes or removes.
type fileChange struct {
	path, body string
	mode       string // "" is a plain file
	remove     bool
}

func put(path, body string) fileChange { return fileChange{path: path, body: body} }
func del(path string) fileChange       { return fileChange{path: path, remove: true} }

// writeCommit commits changes on parent ("" for a root), as author n.
func writeCommit(t testing.TB, bare, parent string, n int, changes ...fileChange) string {
	t.Helper()
	index := filepath.Join(t.TempDir(), "index")
	git := func(stdin string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
		who := fmt.Sprintf("dev%d", n)
		cmd.Env = append(gitcmd.BaseEnv(), "GIT_INDEX_FILE="+index,
			"GIT_AUTHOR_NAME="+who, "GIT_AUTHOR_EMAIL="+who+"@example.com", fmt.Sprintf("GIT_AUTHOR_DATE=17000000%02d +0200", n),
			"GIT_COMMITTER_NAME=c", "GIT_COMMITTER_EMAIL=c@example.com", "GIT_COMMITTER_DATE=1700000000 +0000")
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	args := []string{"commit-tree", "-m", fmt.Sprintf("commit %d\n\n  body kept as is  \n# not a comment", n)}
	if parent != "" {
		git("", "read-tree", parent)
		args = append(args, "-p", parent)
	}
	var info strings.Builder
	for _, c := range changes {
		if c.remove {
			fmt.Fprintf(&info, "0 %s\t%s\n", strings.Repeat("0", 40), c.path)
			continue
		}
		mode := c.mode
		if mode == "" {
			mode = "100644"
		}
		fmt.Fprintf(&info, "%s %s\t%s\n", mode, git(c.body, "hash-object", "-w", "--stdin"), c.path)
	}
	if info.Len() > 0 {
		git(info.String(), "update-index", "--index-info")
	}
	return git("", append(args, git("", "write-tree"))...)
}

// fullCheckoutRebase is the replay in a worktree with every file checked
// out: what the scratch worktree must match.
func fullCheckoutRebase(t *testing.T, bare, onto, base, tip string) (newTip string, conflicts []string) {
	t.Helper()
	wt := filepath.Join(t.TempDir(), "full")
	gittest.Git(t, bare, "worktree", "add", "--quiet", "--detach", wt, tip)
	defer gittest.Git(t, bare, "worktree", "remove", "--force", wt)
	in := gitcmd.Options{Dir: wt, Env: []string{"GIT_COMMITTER_NAME=c", "GIT_COMMITTER_EMAIL=c@example.com"}}
	ctx := context.Background()
	if out, err := gitcmd.Command(ctx, in, "rebase", "--onto", onto, base, "HEAD").CombinedOutput(); err != nil {
		names, _ := gitcmd.Command(ctx, in, "diff", "--name-only", "-z", "--diff-filter=U").Output()
		if conflicts = gitcmd.SplitZ(names); len(conflicts) == 0 {
			t.Fatalf("full checkout rebase: %v\n%s", err, out)
		}
		return "", conflicts
	}
	return gittest.Git(t, wt, "rev-parse", "HEAD"), nil
}

// A replay in the scratch worktree gives what one in a full checkout gives:
// the same trees, authors and messages, or the same conflicts.
func TestReplayMatchesAFullCheckout(t *testing.T) {
	t.Parallel()
	lines := func(first, last string) string {
		return first + "\n" + strings.Repeat("same\n", 12) + last + "\n"
	}
	base := []fileChange{
		put("a.txt", lines("a", "z")), put("b.txt", "b\n"), put("dir/one.txt", lines("1", "1")), put("dir/two.txt", lines("2", "2")),
		put("dir/sub/deep.txt", "deep\n"), put("log.md", "start\n"), put("bin", "\x00\x01\x02"), {path: "run.sh", body: "run\n", mode: "100755"},
		{path: "link", body: "a.txt", mode: "120000"},
	}
	with := func(extra ...fileChange) []fileChange { return append(slices.Clone(base), extra...) }
	for name, c := range map[string]struct {
		base     []fileChange
		onto     []fileChange
		slice    [][]fileChange
		conflict bool
	}{
		"other files":            {base, []fileChange{put("new.txt", "n\n")}, [][]fileChange{{put("b.txt", "b2\n")}, {put("dir/sub/deep.txt", "d2\n")}}, false},
		"same file merges":       {base, []fileChange{put("a.txt", lines("A", "z"))}, [][]fileChange{{put("a.txt", lines("a", "Z"))}}, false},
		"same line conflicts":    {base, []fileChange{put("b.txt", "x\n")}, [][]fileChange{{put("a.txt", "1\n")}, {put("b.txt", "y\n"), put("dir/one.txt", "y\n")}}, true},
		"edit against delete":    {base, []fileChange{del("dir/one.txt")}, [][]fileChange{{put("dir/one.txt", lines("1", "9"))}}, true},
		"edit follows a rename":  {base, []fileChange{del("a.txt"), put("moved/a2.txt", lines("a", "z"))}, [][]fileChange{{put("a.txt", lines("a", "Z"))}}, false},
		"add in a renamed dir":   {base, []fileChange{del("dir/one.txt"), del("dir/two.txt"), del("dir/sub/deep.txt"), put("d2/one.txt", lines("1", "1")), put("d2/two.txt", lines("2", "2")), put("d2/sub/deep.txt", "deep\n")}, [][]fileChange{{put("dir/three.txt", "3\n")}}, true},
		"file against directory": {base, []fileChange{put("thing/x.txt", "x\n")}, [][]fileChange{{put("thing", "file\n")}}, true},
		"both add":               {base, []fileChange{put("same.txt", "1\n")}, [][]fileChange{{put("same.txt", "2\n")}}, true},
		"binary conflicts":       {base, []fileChange{put("bin", "\x00a")}, [][]fileChange{{put("bin", "\x00b")}}, true},
		"mode and symlink":       {base, []fileChange{put("b.txt", "b2\n")}, [][]fileChange{{{path: "run.sh", body: "run\n"}, {path: "link", body: "b.txt", mode: "120000"}}}, false},
		"already on the base":    {base, []fileChange{put("b.txt", "b2\n")}, [][]fileChange{{put("b.txt", "b2\n")}, {put("c.txt", "c\n")}}, false},
		"empty commit is kept":   {base, []fileChange{put("n.txt", "n\n")}, [][]fileChange{{}, {put("c.txt", "c\n")}}, false},
		"union merge rule": {with(put(".gitattributes", "*.md merge=union\n")), []fileChange{put("log.md", "start\nx\n")},
			[][]fileChange{{put("log.md", "start\ny\n")}}, false},
		"union rule in a folder": {with(put("docs/.gitattributes", "*.md merge=union\n"), put("docs/log.md", "start\n")), []fileChange{put("docs/log.md", "start\nx\n")},
			[][]fileChange{{put("docs/log.md", "start\ny\n")}}, false},
		"never merge rule": {with(put(".gitattributes", "a.txt -merge\n")), []fileChange{put("a.txt", lines("A", "z"))},
			[][]fileChange{{put("a.txt", lines("a", "Z"))}}, true},
		"rule only on the new base": {base, []fileChange{put(".gitattributes", "*.md merge=union\n"), put("log.md", "start\nx\n")},
			[][]fileChange{{put("log.md", "start\ny\n")}}, false},
		"rule added by the slice": {base, []fileChange{put("log.md", "start\nx\n")},
			[][]fileChange{{put(".gitattributes", "*.md merge=union\n")}, {put("log.md", "start\ny\n")}}, false},
		"line endings": {with(put(".gitattributes", "* text=auto eol=crlf\n"), put("crlf.txt", "1\r\n2\r\n")), []fileChange{put("n.txt", "n\n")},
			[][]fileChange{{put("b.txt", "b2\n")}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bare := filepath.Join(t.TempDir(), "r.git")
			if out, err := exec.Command("git", "init", "--quiet", "--bare", bare).CombinedOutput(); err != nil {
				t.Fatalf("init: %v\n%s", err, out)
			}
			root := writeCommit(t, bare, "", 1, c.base...)
			onto := writeCommit(t, bare, root, 2, c.onto...)
			ps := &store.Patchset{BaseSHA: root, TipSHA: root}
			for i, changes := range c.slice {
				ps.TipSHA = writeCommit(t, bare, ps.TipSHA, 3+i, changes...)
				ps.CommitSHAs = append(ps.CommitSHAs, ps.TipSHA)
			}
			wantTip, wantConflicts := fullCheckoutRebase(t, bare, onto, root, ps.TipSHA)
			if (len(wantConflicts) > 0) != c.conflict {
				t.Fatalf("a full checkout conflicts on %q; the case expects conflict = %v", wantConflicts, c.conflict)
			}
			tip, conflicts, err := TryRebaseSliceWithOptions(context.Background(), bare, ps, onto, gitcmd.CommitOptions{})
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(conflicts)
			slices.Sort(wantConflicts)
			if !slices.Equal(conflicts, wantConflicts) {
				t.Fatalf("conflicts = %q; want %q", conflicts, wantConflicts)
			}
			if !c.conflict {
				history := func(tip string) string {
					return gittest.Git(t, bare, "log", "--format=%T %an %ae %ad%n%B", onto+".."+tip)
				}
				if got, want := history(tip), history(wantTip); got != want {
					t.Errorf("replayed as\n%s\nwant\n%s", got, want)
				}
			}
			if left := gittest.Git(t, bare, "worktree", "list", "--porcelain"); strings.Count(left, "worktree ") != 1 {
				t.Errorf("worktrees left behind:\n%s", left)
			}
		})
	}
}

// The scratch worktree checks out the attribute files and nothing else.
func TestScratchChecksOutOnlyAttributes(t *testing.T) {
	t.Parallel()
	bare := filepath.Join(t.TempDir(), "r.git")
	if out, err := exec.Command("git", "init", "--quiet", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	tip := writeCommit(t, bare, "", 1, put("a.txt", "a\n"), put("dir/b.txt", "b\n"), put(".gitattributes", "*.md merge=union\n"), put("dir/.gitattributes", "b.txt -merge\n"))
	s, err := NewScratch(context.Background(), bare, tip)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	if err := filepath.WalkDir(s.dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(s.dir, p)
			files = append(files, rel)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{".git", ".gitattributes", "dir/.gitattributes"}; !slices.Equal(files, want) {
		t.Errorf("checked out %q; want %q", files, want)
	}
	s.Close(bare)
	if _, err := os.Stat(filepath.Dir(s.dir)); !os.IsNotExist(err) {
		t.Errorf("the scratch folder is still there: %v", err)
	}
}

func BenchmarkReplay(b *testing.B) {
	bare := filepath.Join(b.TempDir(), "r.git")
	if out, err := exec.Command("git", "init", "--quiet", "--bare", bare).CombinedOutput(); err != nil {
		b.Fatalf("init: %v\n%s", err, out)
	}
	var files []fileChange
	for i := range 4400 {
		files = append(files, put(fmt.Sprintf("dir%d/sub%d/f%d.go", i%40, i%7, i), strings.Repeat(fmt.Sprintf("line %d\n", i), 200)))
	}
	var stream strings.Builder
	stream.WriteString("commit refs/heads/main\ncommitter c <c@example.com> 1700000000 +0000\ndata 1\nx\n")
	for _, f := range files {
		fmt.Fprintf(&stream, "M 100644 inline %s\ndata %d\n%s\n", f.path, len(f.body), f.body)
	}
	gittest.FastImport(b, bare, stream.String())
	root := gittest.Git(b, bare, "rev-parse", "refs/heads/main")
	onto := writeCommit(b, bare, root, 2, put("other.txt", "o\n"))
	ps := &store.Patchset{BaseSHA: root, TipSHA: writeCommit(b, bare, root, 3, put("dir1/new.go", "n\n"))}
	for b.Loop() {
		if _, conflicts, err := TryRebaseSliceWithOptions(context.Background(), bare, ps, onto, gitcmd.CommitOptions{}); err != nil || len(conflicts) > 0 {
			b.Fatal(conflicts, err)
		}
	}
}
