package rewritehistory

import (
	"context"
	"fmt"
	"io"
	"maps"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
)

// story builds a history through git fast-import.
type story struct {
	strings.Builder
	marks int
}

func (s *story) data(body string) { fmt.Fprintf(s, "data %d\n%s\n", len(body), body) }

// commit adds one with the files given in place of parent's; from is a mark,
// or 0 for none. An empty mode is a plain file's.
func (s *story) commit(ref, who, message string, files map[string]string, parents ...int) int {
	s.marks++
	fmt.Fprintf(s, "commit %s\nmark :%d\nauthor %s %d +0100\ncommitter C <c@example.com> %d +0000\n", ref, s.marks, who, 1700000000+s.marks, 1700000000+s.marks)
	s.data(message)
	for i, p := range parents {
		fmt.Fprintf(s, "%s :%d\n", []string{"from", "merge"}[min(i, 1)], p)
	}
	s.WriteString("deleteall\n")
	for _, path := range slices.Sorted(maps.Keys(files)) {
		mode := "100644"
		if strings.HasSuffix(path, ".sh") {
			mode = "100755"
		} else if strings.HasSuffix(path, ".link") {
			mode = "120000"
		}
		fmt.Fprintf(s, "M %s inline %s\n", mode, path)
		s.data(files[path])
	}
	return s.marks
}

// clone loads the story and prepares a clone of it. ids are the commits' by
// mark.
func (s *story) clone(t *testing.T, more ...string) (dir string, ids []string) {
	t.Helper()
	from := t.TempDir()
	git(t, from, "init", "-q", "--bare", "-b", "main")
	cmd := exec.Command("git", "fast-import", "--quiet", "--export-marks=marks")
	cmd.Dir, cmd.Stdin = from, strings.NewReader(s.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fast-import: %v\n%s", err, out)
	}
	body, err := os.ReadFile(filepath.Join(from, "marks"))
	if err != nil {
		t.Fatal(err)
	}
	ids = make([]string, s.marks+1)
	for line := range strings.Lines(string(body)) {
		var mark int
		var id string
		if _, err := fmt.Sscanf(line, ":%d %s", &mark, &id); err != nil {
			t.Fatal(err)
		}
		ids[mark] = id
	}
	for _, ref := range more {
		name, mark, _ := strings.Cut(ref, "=")
		var n int
		_, _ = fmt.Sscan(mark, &n)
		git(t, from, "update-ref", name, ids[n])
	}
	dir = filepath.Join(t.TempDir(), "clone.git")
	if _, err := Prepare(context.Background(), "https://git.example.com", "acme/web", from, dir, io.Discard); err != nil {
		t.Fatal(err)
	}
	return dir, ids
}

func texts(t *testing.T, lines ...string) []Text {
	t.Helper()
	out, err := ReadTexts(strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func commitMap(t *testing.T, dir string) map[string]string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(dir, commitMapFile))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for line := range strings.Lines(string(body)) {
		from, to, _ := strings.Cut(strings.TrimSpace(line), " ")
		out[from] = to
	}
	delete(out, "old")
	return out
}

func TestRemove(t *testing.T) {
	t.Parallel()
	const jane, bob = "Jane Doe <jane@example.com>", "Bob <bob@example.com>"
	var s story
	first := s.commit("refs/heads/main", bob, "first\n", map[string]string{"a": "a\n", "docs/x.md": "x\n"})
	leak := s.commit("refs/heads/main", bob, "add the key: hunter22\n", map[string]string{"a": "a\n", "docs/x.md": "key hunter22 end\n", "run.sh": "hunter2\n", "private/deep/list.csv": "names\n"}, first)
	side := s.commit("refs/heads/side", bob, "side\n", map[string]string{"a": "side\n"}, first)
	fix := s.commit("refs/heads/main", jane, "drop it\n\nSee PLACEHOLDER.\n", map[string]string{"a": "a\n", "docs/x.md": "clean\n"}, leak, side)
	last := s.commit("refs/heads/main", bob, "last\n", map[string]string{"a": "a\n", "docs/x.md": "clean\n", "é ü.txt": "ok\n"}, fix)
	dir, ids := s.clone(t, fmt.Sprintf("refs/gitstack/reviews/R12/patchsets/1=%d", leak), fmt.Sprintf("refs/gitstack/reviews/R9/patchsets/2=%d", leak),
		fmt.Sprintf("refs/tags/light=%d", last))

	res, err := Remove(context.Background(), dir, Removal{Texts: texts(t, "hunter2", "hunter22==>[key]", "Jane Doe==>J"), Paths: []string{"private"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Commits != 5 || res.Rewritten != 3 {
		t.Errorf("rewrote %d of %d", res.Rewritten, res.Commits)
	}
	now := commitMap(t, dir)
	if len(now) != 5 || now[ids[first]] != ids[first] || now[ids[side]] != ids[side] {
		t.Errorf("a commit from before the key changed: %v", now)
	}
	for i, want := range []string{
		"{Line:1 Path: Files:[docs/x.md run.sh] Commits:1 Tags:0 First:LEAK Reviews:[R9 R12]}",
		"{Line:2 Path: Files:[docs/x.md] Commits:1 Tags:0 First:LEAK Reviews:[R9 R12]}",
		"{Line:3 Path: Files:[] Commits:1 Tags:0 First:FIX Reviews:[]}",
		"{Line:0 Path:private Files:[] Commits:1 Tags:0 First:LEAK Reviews:[R9 R12]}",
	} {
		if got := strings.NewReplacer(ids[leak], "LEAK", ids[fix], "FIX").Replace(fmt.Sprintf("%+v", res.Found[i])); got != want {
			t.Errorf("found %s\nwant  %s", got, want)
		}
	}
	// The shorter text leaves no part of the longer one behind.
	at := now[ids[leak]]
	if got := git(t, dir, "show", at+":docs/x.md"); got != "key [key] end" {
		t.Errorf("the file reads %q", got)
	}
	if got := git(t, dir, "ls-tree", "-r", at); !strings.Contains(got, "100755 blob") || strings.Contains(got, "private") || strings.Count(got, "\n") != 2 {
		t.Errorf("the files are\n%s", got)
	}
	if got := git(t, dir, "log", "-1", "--format=%an <%ae>|%at|%p|%s", now[ids[fix]]); got != "J <jane@example.com>|1700000004|"+at[:7]+" "+ids[side][:7]+"|drop it" {
		t.Errorf("the merge reads %s", got)
	}
	for ref, want := range map[string]string{"refs/heads/main": now[ids[last]], "refs/heads/side": ids[side], "refs/tags/light": now[ids[last]], "refs/gitstack/reviews/R9/patchsets/2": at} {
		if got := git(t, dir, "rev-parse", ref); got != want {
			t.Errorf("%s is at %s, want %s", ref, got, want)
		}
	}
	git(t, dir, "fsck", "--strict", "--full", "--no-dangling")
	if hits, _, err := Check(context.Background(), dir, texts(t, "hunter2", "Jane")); err != nil || len(hits) != 0 {
		t.Errorf("still there: %+v, %v", hits, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "rewritten-*")); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

// Signatures survive on every commit and tag that does not change, a message
// follows the commits it names, and what cannot hold stays out.
func TestRemoveSigned(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	key := filepath.Join(t.TempDir(), "key")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
		t.Skipf("ssh-keygen: %v\n%s", err, out)
	}
	git(t, dir, "init", "-q", "-b", "main")
	sign := func(args ...string) string {
		git(t, dir, append([]string{"-c", "gpg.format=ssh", "-c", "user.signingkey=" + key + ".pub"}, args...)...)
		return git(t, dir, "rev-parse", "HEAD")
	}
	write := func(body string) {
		if err := os.WriteFile(filepath.Join(dir, "f"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		git(t, dir, "add", "f")
	}
	write("one\n")
	before := sign("commit", "-q", "-S", "-m", "one")
	sign("tag", "-s", "-m", "v1", "v1")
	write("secret\n")
	leak := sign("commit", "-q", "-S", "-m", "two")
	write("three\n")
	after := sign("commit", "-q", "-S", "-m", "Revert "+leak[:9]+", not "+before[:9]+" or 1234567")
	sign("tag", "-s", "-m", "the secret release", "v2")
	sign("tag", "-s", "-m", "of a tag", "v3", "v2")
	oldV1 := git(t, dir, "rev-parse", "v1")

	clone := filepath.Join(t.TempDir(), "clone.git")
	if _, err := Prepare(context.Background(), "s", "acme/web", dir, clone, io.Discard); err != nil {
		t.Fatal(err)
	}
	res, err := Remove(context.Background(), clone, Removal{Texts: texts(t, "secret")})
	if err != nil || res.Rewritten != 2 || res.Found[0].Tags != 1 {
		t.Fatalf("%+v, %v", res, err)
	}
	now := commitMap(t, clone)
	if now[before] != before || git(t, clone, "rev-parse", "v1") != oldV1 || !strings.Contains(git(t, clone, "cat-file", "commit", before), "gpgsig") {
		t.Error("the commit or tag from before the secret changed")
	}
	if got := git(t, clone, "cat-file", "commit", "main"); strings.Contains(got, "gpgsig") || !strings.Contains(got, "Revert "+now[leak][:9]+", not "+before[:9]+" or 1234567") {
		t.Errorf("the last commit reads\n%s", got)
	}
	for _, tag := range []string{"v2", "v3"} {
		if got := git(t, clone, "rev-parse", tag+"^{commit}"); got != now[after] {
			t.Errorf("%s is of %s, want %s", tag, got, now[after])
		}
		if got := git(t, clone, "cat-file", "tag", tag); strings.Contains(got, "SIGNATURE") || strings.Contains(got, "secret") {
			t.Errorf("%s reads\n%s", tag, got)
		}
	}
	git(t, clone, "fsck", "--strict", "--full", "--no-dangling")
}

// Whatever Remove cannot do, it refuses, with a way on, and the clone is as
// it was.
func TestRemoveRefuses(t *testing.T) {
	t.Parallel()
	var s story
	s.commit("refs/heads/main", "A <a@example.com>", "one\n", map[string]string{"logo.png": "\x89PNG\x00secret\x00", "docs/secret-plan.md": "plan\n", "a": "a\n",
		"le.txt": "\xff\xfew\x00i\x00d\x00e\x00=\xd8\x00\xdek\x00", "be.txt": "\x00w\x00i\x00d\x00e"})
	dir, ids := s.clone(t)
	for name, tc := range map[string]struct {
		what Removal
		code string
		want []string
	}{
		"in a picture and a name": {Removal{Texts: texts(t, "secret")}, "text_stuck", []string{"line 1 is inside logo.png, which is not a text file", "in the name of docs/secret-plan.md", `--path "docs/secret-plan.md" --path "logo.png"`}},
		"in UTF-16":               {Removal{Texts: texts(t, "wide")}, "text_stuck", []string{"inside le.txt", "inside be.txt"}},
		"an emoji in UTF-16":      {Removal{Texts: texts(t, "e\U0001F600k")}, "text_stuck", []string{"inside le.txt"}},
		"put back":                {Removal{Texts: texts(t, "secret==>x", "plan==>secret")}, "replacement_has_text", []string{"what line 2 puts in is found by line 1"}},
	} {
		_, err := Remove(context.Background(), dir, tc.what)
		if clierr.Code(err) != tc.code {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for _, want := range tc.want {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: no %q in %v", name, want, err)
			}
		}
	}
	if got := git(t, dir, "rev-parse", "main"); got != ids[1] {
		t.Errorf("a refusal moved main to %s", got)
	}
	// Following the hint works, down to a repo with no files left.
	res, err := Remove(context.Background(), dir, Removal{Texts: texts(t, "secret"), Paths: []string{"logo.png", "docs/secret-plan.md", "a", "b", "le.txt", "be.txt"}})
	if err != nil || res.Rewritten != 1 || res.Found[0].Nowhere() || !res.Found[4].Nowhere() {
		t.Fatalf("%+v, %v", res, err)
	}
	if got := git(t, dir, "rev-parse", "main^{tree}"); got != emptyTree {
		t.Errorf("files are left: %s", got)
	}
	for _, bad := range []string{"", ".", "/etc", "../x", "a//b"} {
		if _, err := CleanPaths([]string{bad}); clierr.Code(err) != "path_invalid" {
			t.Errorf("path %q: %v", bad, err)
		}
	}
	if got, err := CleanPaths([]string{"./docs/", "docs"}); err != nil || !slices.Equal(got, []string{"docs"}) {
		t.Errorf("paths = %v, %v", got, err)
	}
}

// Nothing found is no change at all.
func TestRemoveNothing(t *testing.T) {
	t.Parallel()
	dir, tip := prepared(t)
	res, err := Remove(context.Background(), dir, Removal{Texts: texts(t, "nowhere"), Paths: []string{"a.txt/b", "none"}})
	if err != nil || res.Rewritten != 0 || slices.ContainsFunc(res.Found, func(f Found) bool { return !f.Nowhere() }) {
		t.Fatalf("%+v, %v", res, err)
	}
	if got := git(t, dir, "rev-parse", "trunk"); got != tip {
		t.Errorf("trunk moved to %s", got)
	}
}

// Over histories made at random, every commit has exactly the files and
// words a plain reading of the request gives it.
func TestRemoveRandom(t *testing.T) {
	t.Parallel()
	words := []string{"alpha", "beta", "key", "keyring", "ring", "plain", "\"q*`'\"", "\n"}
	names := []string{"a", "b.txt", "dir/a", "dir/b", "dir/sub/c", "dir-x", "dir.sh", "other/a", "l.link"}
	fixed := strings.NewReplacer("keyring", "<1>", "key", "<0>", "\"q*`'\"", "<2>")
	for seed := range int64(6) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewSource(seed)) //nolint:gosec // a test's
			say := func(n int) string {
				var b strings.Builder
				for range 1 + rng.Intn(n) {
					b.WriteString(words[rng.Intn(len(words))] + " ")
				}
				return b.String()
			}
			var s story
			files := []map[string]string{nil}
			messages := []string{""}
			parents := [][]int{nil}
			for i := 1; i <= 40; i++ {
				var from []int
				if i > 1 {
					from = []int{1 + rng.Intn(i-1)}
					if other := 1 + rng.Intn(i-1); rng.Intn(4) == 0 && other != from[0] {
						from = append(from, other)
					}
				}
				tree := map[string]string{}
				if len(from) > 0 {
					tree = maps.Clone(files[from[0]])
				}
				for range 1 + rng.Intn(3) {
					name := names[rng.Intn(len(names))]
					if rng.Intn(4) == 0 {
						delete(tree, name)
					} else {
						tree[name] = say(6)
					}
				}
				message := "m " + say(4)
				s.commit(fmt.Sprintf("refs/heads/b%d", i), "A <a@example.com>", message, tree, from...)
				files, messages, parents = append(files, tree), append(messages, message), append(parents, from)
			}
			dir, ids := s.clone(t)
			_, err := Remove(context.Background(), dir, Removal{Texts: texts(t, "key==><0>", "keyring==><1>", "\"q*`'\"==><2>"), Paths: []string{"dir/sub", "other/a"}})
			if err != nil {
				t.Fatal(err)
			}
			now := commitMap(t, dir)
			said := map[string]string{} // each new commit's parents, author, dates and message
			for _, c := range strings.Split(git(t, dir, "log", "--all", "--format=%H|%P|%an <%ae> %at %ct|%B%x01"), "\x01") {
				id, rest, _ := strings.Cut(strings.TrimSpace(c), "|")
				said[id] = rest
			}
			refs := map[string]string{}
			for _, name := range strings.Fields(git(t, dir, "for-each-ref", "--format=%(refname)")) {
				refs[name] = ""
			}
			reachableIDs, _, err := reachable(context.Background(), dir, refs)
			if err != nil {
				t.Fatal(err)
			}
			bodies := map[string]string{}
			if err := eachObject(context.Background(), dir, reachableIDs, func(id, kind string, body []byte) error {
				if kind == "blob" {
					bodies[id] = string(body)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			for i := 1; i <= 40; i++ {
				want := map[string]string{}
				same := fixed.Replace(messages[i]) == messages[i]
				for path, body := range files[i] {
					if path == "dir/sub/c" || path == "other/a" {
						same = false
						continue
					}
					want[path] = fixed.Replace(body)
					same = same && want[path] == body
				}
				id := now[ids[i]]
				var from []string
				for _, p := range parents[i] {
					same = same && now[ids[p]] == ids[p]
					from = append(from, now[ids[p]])
				}
				if same != (id == ids[i]) {
					t.Errorf("commit %d has to keep its id: %v, and did: %v", i, same, id == ids[i])
				}
				if want := fmt.Sprintf("%s|A <a@example.com> %d %d|%s", strings.Join(from, " "), 1700000000+i, 1700000000+i, strings.TrimSpace(fixed.Replace(messages[i]))); strings.TrimSpace(said[id]) != want {
					t.Errorf("commit %d reads %q, want %q", i, said[id], want)
				}
				got := map[string]string{}
				for line := range strings.SplitSeq(git(t, dir, "ls-tree", "-r", "-z", id), "\x00") {
					if about, path, ok := strings.Cut(line, "\t"); ok {
						got[path] = bodies[strings.Fields(about)[2]]
					}
				}
				if !maps.Equal(got, want) {
					t.Errorf("commit %d has %q, want %q", i, got, want)
				}
			}
			git(t, dir, "fsck", "--strict", "--full", "--no-dangling")
		})
	}
}
