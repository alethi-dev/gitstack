package server_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

const lineMapPath = "/alice/app/-/line-map"

// lineMapFixture is the code search fixture plus a branch "later" whose
// ui/highlight.go has two lines added above Highlight and whose ui/view.go
// was edited; cmd/main.go is gone there.
func lineMapFixture(t *testing.T) (*codeSearchEnv, string) {
	t.Helper()
	env := codeSearchFixture(t)
	bare := env.bare
	seedSearchBranch(t, bare, "later", map[string]string{
		"ui/highlight.go": "package ui\n\nimport \"strings\"\n\n// Highlight colors code.\nfunc Highlight(s string) string { return s }\n",
		"ui/view.go":      "package ui\n\nfunc v() { Highlight(\"changed\") }\n",
	})
	out, err := exec.Command("git", "--git-dir", bare, "rev-parse", "refs/heads/later").Output()
	if err != nil {
		t.Fatal(err)
	}
	return env, strings.TrimSpace(string(out))
}

type lineMapAnswer struct {
	Found      bool
	Start, End int
	Changed    []int
}

func (env *codeSearchEnv) lineMap(t *testing.T, v url.Values) lineMapAnswer {
	t.Helper()
	status, h, body := env.get(t, lineMapPath, v, env.alice)
	if status != http.StatusOK {
		t.Fatalf("line map %s = %d %s", v.Encode(), status, body)
	}
	if h.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", h.Get("Cache-Control"))
	}
	var a lineMapAnswer
	if err := json.Unmarshal([]byte(body), &a); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestLineMapEndpoint(t *testing.T) {
	t.Parallel()
	env, later := lineMapFixture(t)
	from := env.mainSHA[:12]
	q := func(path, start, end string) url.Values {
		return url.Values{"rev": {"later"}, "from": {from}, "path": {path}, "start": {start}, "end": {end}}
	}

	if got := env.lineMap(t, q("ui/highlight.go", "3", "4")); !reflect.DeepEqual(got, lineMapAnswer{Found: true, Start: 5, End: 6}) {
		t.Errorf("moved lines = %+v; want found at 5-6", got)
	}
	// The answer holds line numbers only, never the file's text.
	if _, _, body := env.get(t, lineMapPath, q("ui/highlight.go", "3", "4"), env.alice); strings.Contains(body, "Highlight") {
		t.Errorf("body carries file content: %s", body)
	}
	// An edited line is not found, but where its code is now comes back,
	// with the lines that changed.
	if got := env.lineMap(t, q("ui/view.go", "3", "3")); !reflect.DeepEqual(got, lineMapAnswer{Start: 3, End: 3, Changed: []int{3}}) {
		t.Errorf("edited line = %+v; want not found, changed at 3", got)
	}
	if got := env.lineMap(t, q("cmd/main.go", "3", "3")); got.Found {
		t.Errorf("file gone at rev = %+v; want not found", got)
	}
	if got := env.lineMap(t, q("ui/highlight.go", "30", "40")); got.Found {
		t.Errorf("lines past the end = %+v; want not found", got)
	}

	// The link's own commit: the lines stand as they are.
	same := q("ui/view.go", "3", "3")
	same.Set("rev", later)
	same.Set("from", later[:7])
	if got := env.lineMap(t, same); !reflect.DeepEqual(got, lineMapAnswer{Found: true, Start: 3, End: 3}) {
		t.Errorf("same commit = %+v; want 3-3", got)
	}

	// A commit the repo does not have, or a hex branch name that does not
	// spell its own commit, is unknown: the page keeps the link's lines.
	unknown := q("ui/highlight.go", "3", "4")
	unknown.Set("from", "deadbeefdead")
	if got := env.lineMap(t, unknown); got.Found {
		t.Errorf("unknown commit = %+v; want not found", got)
	}
	bare := env.bare
	if out, err := exec.Command("git", "--git-dir", bare, "branch", "cafe123", "later").CombinedOutput(); err != nil {
		t.Fatalf("branch: %v\n%s", err, out)
	}
	unknown.Set("from", "cafe123")
	if got := env.lineMap(t, unknown); got.Found {
		t.Errorf("hex branch name = %+v; want not found", got)
	}
}

func TestLineMapEndpoint_AccessAndInput(t *testing.T) {
	t.Parallel()
	env, _ := lineMapFixture(t)
	ok := url.Values{"rev": {"later"}, "from": {env.mainSHA[:12]}, "path": {"ui/highlight.go"}, "start": {"3"}, "end": {"4"}}

	if status, _, body := env.get(t, lineMapPath, ok, env.bob); status != http.StatusNotFound || strings.Contains(body, `"found"`) {
		t.Errorf("as bob = %d %q; want 404", status, body)
	}
	if status, h, _ := env.get(t, lineMapPath, ok, ""); status != http.StatusFound || !strings.HasPrefix(h.Get("Location"), "/login") {
		t.Errorf("anonymous = %d %q; want login redirect", status, h.Get("Location"))
	}

	bad := []struct{ key, value string }{
		{"from", ""},
		{"from", "main"},
		{"from", "--output=/tmp/x"},
		{"from", "abc12"},
		{"from", strings.Repeat("a", 41)},
		{"from", "ABCDEF1"},
		{"path", ""},
		{"path", "ui/a\x00b"},
		{"start", "0"},
		{"start", "x"},
		{"end", "2"},
		{"end", "99999999999"},
	}
	for _, b := range bad {
		v := url.Values{}
		for k, vs := range ok {
			v[k] = vs
		}
		v.Set(b.key, b.value)
		if status, _, body := env.get(t, lineMapPath, v, env.alice); status != http.StatusBadRequest {
			t.Errorf("%s=%q: %d %s; want 400", b.key, b.value, status, body)
		}
	}
}
