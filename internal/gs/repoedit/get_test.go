package repoedit

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/reporead"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// fakeFile is one file of a fake commit.
type fakeFile struct {
	mode string
	body string
}

// fakeRepo serves acme/web's tree, blob and commits routes from commits
// held in memory, the way the server answers them.
type fakeRepo struct {
	t        *testing.T
	branches map[string]string
	commits  map[string]map[string]fakeFile
	posts    []commitRequest
	// refuse, when set, answers every commit with this status and body.
	refuse     int
	refuseBody string
}

func newFakeRepo(t *testing.T) *fakeRepo {
	return &fakeRepo{
		t:        t,
		branches: map[string]string{"main": strings.Repeat("a", 40)},
		commits: map[string]map[string]fakeFile{strings.Repeat("a", 40): {
			"README.md":      {"100644", "# web\n"},
			"src/auth.go":    {"100644", "package src\n"},
			"src/run.sh":     {"100755", "#!/bin/sh\n"},
			"src/link":       {"120000", "auth.go"},
			"src/lib/x.go":   {"100644", "package lib\n"},
			"docs/guide.md":  {"100644", "guide\n"},
			"docs/image.bin": {"100644", "\x00\x01"},
		}},
	}
}

func (f *fakeRepo) client() (*reporead.Client, *reviewclient.Client) {
	ts := httptest.NewServer(http.HandlerFunc(f.serve))
	f.t.Cleanup(ts.Close)
	cfg := &config.Config{Server: ts.URL, Token: "tok"}
	return reporead.New(cfg, "acme", "web"), reviewclient.New(cfg)
}

func writeErr(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": code}})
}

func (f *fakeRepo) resolve(rev string) (string, bool) {
	if sha, ok := f.branches[rev]; ok {
		return sha, true
	}
	_, ok := f.commits[rev]
	return rev, ok
}

func (f *fakeRepo) serve(w http.ResponseWriter, r *http.Request) {
	const prefix = "/api/v1/repos/acme/web/"
	rest, ok := strings.CutPrefix(r.URL.EscapedPath(), prefix)
	if !ok {
		writeErr(w, 404, "not_found")
		return
	}
	kind, rest, _ := strings.Cut(rest, "/")
	if kind == "commits" && r.Method == http.MethodPost {
		f.commit(w, r)
		return
	}
	escRev, escPath, _ := strings.Cut(rest, "/")
	rev, _ := url.PathUnescape(escRev)
	p, _ := url.PathUnescape(escPath)
	sha, ok := f.resolve(rev)
	if !ok {
		writeErr(w, 404, "unknown_rev")
		return
	}
	files := f.commits[sha]
	switch kind {
	case "blob":
		file, ok := files[p]
		if !ok {
			writeErr(w, 404, "path_not_found")
			return
		}
		_, _ = w.Write([]byte(file.body))
	case "tree":
		if _, isFile := files[p]; isFile {
			writeErr(w, 400, "not_a_tree")
			return
		}
		seen := map[string]reporead.TreeEntry{}
		for fp, file := range files {
			rel, ok := strings.CutPrefix(fp, p+"/")
			if p == "" {
				rel, ok = fp, true
			}
			if !ok {
				continue
			}
			name, _, nested := strings.Cut(rel, "/")
			if nested {
				seen[name] = reporead.TreeEntry{Name: name, Kind: "tree", Mode: "040000", SHA: strings.Repeat("t", 40)}
			} else {
				seen[name] = reporead.TreeEntry{Name: name, Kind: "blob", Mode: file.mode, SHA: BlobID([]byte(file.body))}
			}
		}
		if len(seen) == 0 && p != "" {
			writeErr(w, 404, "path_not_found")
			return
		}
		tree := reporead.Tree{Path: p, Rev: rev, ResolvedSHA: sha}
		for _, e := range seen {
			tree.Entries = append(tree.Entries, e)
		}
		sort.Slice(tree.Entries, func(i, j int) bool { return tree.Entries[i].Name < tree.Entries[j].Name })
		_ = json.NewEncoder(w).Encode(tree)
	default:
		writeErr(w, 404, "")
	}
}

func (f *fakeRepo) commit(w http.ResponseWriter, r *http.Request) {
	var req commitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad_request")
		return
	}
	f.posts = append(f.posts, req)
	if f.refuse != 0 {
		w.WriteHeader(f.refuse)
		_, _ = w.Write([]byte(f.refuseBody))
		return
	}
	next := map[string]fakeFile{}
	for p, file := range f.commits[req.Base] {
		next[p] = file
	}
	for _, e := range req.Files {
		if e.Delete {
			delete(next, e.Path)
			continue
		}
		body := *e.Content
		if e.Encoding == "base64" {
			raw, _ := base64.StdEncoding.DecodeString(body)
			body = string(raw)
		}
		next[e.Path] = fakeFile{"100644", body}
	}
	sha := strings.Repeat(string(rune('b'+len(f.posts)-1)), 40)
	f.commits[sha] = next
	_, created := f.branches[req.Branch]
	f.branches[req.Branch] = sha
	patchset := len(f.posts)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"commit": sha, "branch": req.Branch, "base": req.Base, "created_branch": !created,
		"review": map[string]any{"review_id": "R7", "patchset": patchset, "kind": "initial", "created": req.NewReview, "url": "https://x/acme/web/reviews/R7"},
	})
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// get downloads named files and whole folders at the commit rev resolves
// to, keeps executables executable, skips symlinks inside a folder, and
// records the commit; a named symlink is refused.
func TestGet(t *testing.T) {
	f := newFakeRepo(t)
	c, _ := f.client()
	dir := filepath.Join(t.TempDir(), "work")
	res, err := Get(context.Background(), c, "https://x", "main", []string{"README.md", "src/"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if res.Base != f.branches["main"] || len(res.Files) != 4 || len(res.Skipped) != 1 || res.Skipped[0].Path != "src/link" {
		t.Fatalf("result = %+v", res)
	}
	if got := readFile(t, filepath.Join(dir, "src/lib/x.go")); got != "package lib\n" {
		t.Errorf("x.go = %q", got)
	}
	if info, err := os.Stat(filepath.Join(dir, "src/run.sh")); err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Errorf("run.sh mode = %v, %v; want executable", info.Mode(), err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "src/link")); !os.IsNotExist(err) {
		t.Errorf("symlink written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "docs")); !os.IsNotExist(err) {
		t.Errorf("docs written though not asked for")
	}
	m, err := LoadMeta(dir)
	if err != nil || m.Repo != "acme/web" || m.Rev != "main" || m.Base != f.branches["main"] || strings.Join(m.Files, ",") != "README.md,src/auth.go,src/lib/x.go,src/run.sh" {
		t.Fatalf("meta = %+v, %v", m, err)
	}
	if _, err := Get(context.Background(), c, "https://x", "main", []string{"src/link"}, t.TempDir()); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("named symlink: %v", err)
	}
	if _, err := Get(context.Background(), c, "https://x", "main", []string{"../etc"}, t.TempDir()); err == nil {
		t.Error("a path outside the repo was accepted")
	}
	empty := t.TempDir()
	if _, err := Get(context.Background(), c, "https://x", "main", []string{"README.md", "nope.txt"}, empty); err == nil || !strings.Contains(err.Error(), "has no nope.txt") {
		t.Errorf("missing path: %v", err)
	}
	if ents, _ := os.ReadDir(empty); len(ents) != 0 {
		t.Errorf("a refused get wrote %v", ents)
	}
}

// A folder gains more files from the same commit, keeps a local edit
// rather than overwrite it, and refuses files from another commit.
func TestGetIntoAFilledFolder(t *testing.T) {
	f := newFakeRepo(t)
	c, _ := f.client()
	dir := t.TempDir()
	ctx := context.Background()
	if _, err := Get(ctx, c, "https://x", "main", []string{"README.md"}, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := Get(ctx, c, "https://x", "main", []string{"docs"}, dir); err != nil {
		t.Fatal(err)
	}
	if m, _ := LoadMeta(dir); len(m.Files) != 3 {
		t.Fatalf("files = %v", m.Files)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Get(ctx, c, "https://x", "main", []string{"README.md"}, dir); err == nil || !strings.Contains(err.Error(), "differs") {
		t.Fatalf("overwrite of a local edit: %v", err)
	}
	if got := readFile(t, filepath.Join(dir, "README.md")); got != "edited\n" {
		t.Fatalf("local edit lost: %q", got)
	}
	f.branches["main"] = strings.Repeat("c", 40)
	f.commits[f.branches["main"]] = map[string]fakeFile{"README.md": {"100644", "new\n"}}
	if _, err := Get(ctx, c, "https://x", "main", []string{"README.md"}, dir); err == nil || !strings.Contains(err.Error(), "use another folder") {
		t.Fatalf("files from another commit: %v", err)
	}
}

func TestBlobID(t *testing.T) {
	// git hash-object of "hello\n" and of the empty file.
	if got := BlobID([]byte("hello\n")); got != "ce013625030ba8dba906f756967f9e9ca394464a" {
		t.Errorf("BlobID(hello) = %s", got)
	}
	if got := BlobID(nil); got != "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391" {
		t.Errorf("BlobID(empty) = %s", got)
	}
}

// A folder gs repo get did not fill is used only when it holds nothing but
// the files this get writes, and a symlink inside it never sends a write
// elsewhere.
func TestGetGuardsTheFolder(t *testing.T) {
	f := newFakeRepo(t)
	c, _ := f.client()
	ctx := context.Background()
	foreign := t.TempDir()
	if err := os.WriteFile(filepath.Join(foreign, ".env"), []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Get(ctx, c, "https://x", "main", []string{"README.md"}, foreign); err == nil || !strings.Contains(err.Error(), "use an empty folder") {
		t.Fatalf("a foreign folder: %v", err)
	}
	same := t.TempDir()
	if err := os.WriteFile(filepath.Join(same, "README.md"), []byte("# web\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Get(ctx, c, "https://x", "main", []string{"README.md"}, same); err != nil {
		t.Fatalf("a folder holding only the file get writes, unchanged: %v", err)
	}

	// dir/src is a symlink to a folder outside dir.
	outside, dir := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "src")); err != nil {
		t.Fatal(err)
	}
	if err := SaveMeta(dir, &Meta{Repo: "acme/web", Rev: "main", Base: f.branches["main"]}); err != nil {
		t.Fatal(err)
	}
	if _, err := Get(ctx, c, "https://x", "main", []string{"src/auth.go"}, dir); err == nil {
		t.Fatal("a write through a symlink out of the folder was allowed")
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Fatalf("get wrote outside the folder: %v", ents)
	}
}

// A server's tree that names a .git folder, in any spelling git refuses to
// check out, is refused before anything is written: such a file could plant
// git config or hooks in a repository the folder sits in.
func TestGetRefusesDotGitPaths(t *testing.T) {
	for _, bad := range []string{
		".git/config",
		"src/.git/hooks/post-checkout",
		".GIT/config",
		".Git/hooks/pre-commit",
		".git./config",
		".git /config",
		".git . ./config",
		".git::$INDEX_ALLOCATION/config",
		"git~1/config",
		"GIT~1/config",
		".g\u200cit/config",
		"\ufeff.git/config",
	} {
		t.Run(bad, func(t *testing.T) {
			f := newFakeRepo(t)
			f.commits[f.branches["main"]][bad] = fakeFile{"100644", "[core]\n\thooksPath = /tmp/x\n"}
			c, _ := f.client()
			dir := filepath.Join(t.TempDir(), "work")
			_, err := Get(context.Background(), c, "https://x", "main", []string{""}, dir)
			if err == nil || !strings.Contains(err.Error(), "reserves for its own .git folder") {
				t.Fatalf("err = %v; want the .git path refused", err)
			}
			entries, _ := os.ReadDir(dir)
			if len(entries) != 0 {
				t.Errorf("Get wrote %d entries before refusing", len(entries))
			}
		})
	}
	// Names that only look close are ordinary files.
	for _, ok := range []string{".gitignore", ".github/workflows/ci.yml", "src/.gitkeep", "git~2/x", ".gitx/y"} {
		if dotGitLike(strings.Split(ok, "/")[0]) {
			t.Errorf("dotGitLike(%q) = true; want an ordinary name", ok)
		}
	}
}

// A user-named path into .git is refused the same way.
func TestGetRefusesNamedDotGitPath(t *testing.T) {
	f := newFakeRepo(t)
	c, _ := f.client()
	_, err := Get(context.Background(), c, "https://x", "main", []string{".git/config"}, filepath.Join(t.TempDir(), "work"))
	if err == nil || !strings.Contains(err.Error(), ".git folder") {
		t.Fatalf("err = %v; want the .git path refused", err)
	}
}

// A tree entry name that is not one path segment is refused.
func TestCheckEntryName(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "a/b", `a\b`, "a\x00b"} {
		if err := checkEntryName("src", bad); err == nil {
			t.Errorf("checkEntryName(%q) = nil; want a refusal", bad)
		}
	}
	if err := checkEntryName("src", "auth.go"); err != nil {
		t.Errorf("checkEntryName(auth.go) = %v", err)
	}
}
