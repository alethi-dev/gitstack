package rewritehistory

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/config"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=a", "-c", "user.email=a@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// origin is a repo with every kind of ref a server has.
func origin(t *testing.T) (dir, tip string) {
	t.Helper()
	dir = t.TempDir()
	git(t, dir, "init", "-q", "-b", "trunk")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\nsecret.word\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "first")
	tip = git(t, dir, "rev-parse", "HEAD")
	for _, ref := range []string{"refs/tags/v1", "refs/lanes/u1/fix", "refs/gitstack/reviews/R1/patchsets/1", "refs/gitstack/branches/fix/manifest", "refs/pull/1/head"} {
		git(t, dir, "update-ref", ref, tip)
	}
	return dir, tip
}

func prepared(t *testing.T) (dir, tip string) {
	t.Helper()
	from, tip := origin(t)
	dir = filepath.Join(t.TempDir(), "clone.git")
	counts, err := Prepare(context.Background(), "https://git.example.com", "acme/web", from, dir, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if counts != (Counts{Branches: 2, Tags: 1, Patchsets: 1}) {
		t.Errorf("counts = %+v", counts)
	}
	return dir, tip
}

func TestPrepare(t *testing.T) {
	t.Parallel()
	dir, tip := prepared(t)
	refs, err := history(context.Background(), dir)
	if err != nil || len(refs) != 4 || refs["refs/gitstack/reviews/R1/patchsets/1"] != tip {
		t.Errorf("refs = %v, %v", refs, err)
	}
	// The lease has the refs the clone does not: the server compares those
	// it knows.
	st, err := Load(dir)
	if err != nil || st.Repo != "acme/web" || st.Refs["refs/gitstack/branches/fix/manifest"] != tip || len(st.Refs) != 6 {
		t.Errorf("state = %+v, %v", st, err)
	}
	if got := git(t, dir, "symbolic-ref", "HEAD"); got != "refs/heads/trunk" {
		t.Errorf("HEAD = %s", got)
	}
	if got := git(t, dir, "bundle", "list-heads", BackupFile); strings.Count(got, tip) != 4 {
		t.Errorf("backup = %s", got)
	}
	if got := git(t, dir, "count-objects", "-v"); !strings.Contains(got, "count: 0\n") || !strings.Contains(got, "packs: 1\n") {
		t.Errorf("not one pack:\n%s", got)
	}
	cmd := exec.Command("git", "push", "origin")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("a plain push worked: %s", out)
	}
	// A clone that fails leaves nothing behind.
	failed := filepath.Join(t.TempDir(), "x.git")
	if _, err := Prepare(context.Background(), "s", "acme/web", filepath.Join(t.TempDir(), "none"), failed, io.Discard); err == nil {
		t.Error("prepared a repo that is not there")
	}
	if _, err := os.Stat(failed); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("left %s: %v", failed, err)
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()
	dir, _ := prepared(t)
	for text, want := range map[string]string{
		"secret.word==>gone": "file a.txt 2", "none\nliteral:secret.word": "file a.txt 3", "regex:^sec.et": "file a.txt 2",
		"secretXword": "", "first": "commit  2", "a.txt": "folder  2", "a@example.com": "commit  2",
		// Not what a person wrote: ids, dates and the words git puts there.
		"regex:[0-9]{5}": "", "tree": "", "100644": "", "committer": "",
	} {
		texts, err := ReadTexts(strings.NewReader("\n" + text + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		hits, read, err := Check(context.Background(), dir, texts)
		if err != nil || read != 3 {
			t.Fatalf("%q: read %d, %v", text, read, err)
		}
		got := ""
		for _, h := range hits {
			got += h.Kind + " " + h.Path + " " + string(rune('0'+h.Line))
		}
		if got != want {
			t.Errorf("%q found %q, want %q", text, got, want)
		}
	}
	for _, bad := range []string{"", "glob:*x", "regex:(topsecret", "regex:x*", "==>y"} {
		if _, err := ReadTexts(strings.NewReader(bad)); err == nil || strings.Contains(err.Error(), "topsecret") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, _, err := Check(context.Background(), t.TempDir(), nil); !errors.Is(err, ErrNotPrepared) {
		t.Errorf("a folder prepare did not make: %v", err)
	}
}

func TestSubmit(t *testing.T) {
	t.Parallel()
	dir, tip := prepared(t)
	var status int
	var answer string
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status == 0 {
			panic(http.ErrAbortHandler)
		}
		if status == http.StatusOK {
			form, err := r.MultipartReader()
			if err != nil {
				t.Error(err)
				return
			}
			got = []string{r.Method + " " + r.URL.Path + " " + r.Header.Get("Authorization")}
			for {
				p, err := form.NextPart()
				if err != nil {
					break
				}
				body, _ := io.ReadAll(p)
				if p.FormName() == "bundle" {
					if err := os.WriteFile(filepath.Join(dir, "got.bundle"), body, 0o600); err != nil {
						t.Error(err)
					}
				}
				got = append(got, p.FormName(), string(body))
			}
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	cfg := &config.Config{Server: srv.URL, Token: "tok"}
	submit := func() (*Rewrite, error) { return Submit(context.Background(), cfg, dir, "") }
	code := func(err error) string { return clierr.Code(err) }

	if _, err := submit(); code(err) != "commit_map_missing" {
		t.Errorf("with no commit map: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "filter-repo"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, commitMapFile), []byte("old new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := submit(); code(err) != "rewrite_answer_lost" || !strings.Contains(err.Error(), "next: gs repo rewrite-history status") {
		t.Errorf("a lost answer: %v", err)
	}
	status, answer = http.StatusConflict, `{"error":{"code":"refs_moved","message":"the repo changed: refs/heads/trunk"}}`
	if _, err := submit(); code(err) != "refs_moved" || !strings.Contains(err.Error(), "refs/heads/trunk") || !strings.Contains(err.Error(), "prepare acme/web") {
		t.Errorf("a refusal: %v", err)
	}
	status, answer = http.StatusOK, `{"id":"rw1","state":"verified","url":"https://x/rw1","report":{"rewritten":3}}`
	rw, err := submit()
	if err != nil || rw.ID != "rw1" || rw.Report.Rewritten != 3 {
		t.Fatalf("submit = %+v, %v", rw, err)
	}
	if len(got) != 7 || got[0] != "POST /api/v1/repos/acme/web/rewrites Bearer tok" || got[1] != "refs" || got[3] != "commit_map" || got[4] != "old new\n" || got[5] != "bundle" {
		t.Fatalf("sent %.300q", got)
	}
	var lease map[string]string
	if err := json.Unmarshal([]byte(got[2]), &lease); err != nil || lease["refs/heads/trunk"] != tip {
		t.Errorf("lease = %v, %v", lease, err)
	}
	if heads := git(t, dir, "bundle", "list-heads", "got.bundle"); strings.Count(heads, tip) != 4 {
		t.Errorf("bundle = %s", heads)
	}
}
