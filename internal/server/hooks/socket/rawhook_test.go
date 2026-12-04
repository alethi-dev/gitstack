package socket

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	hookcli "github.com/alethi-dev/gitstack/internal/server/hooks/cli"
)

// A curl stub's call becomes the Request the binary's JSON carries: the
// lines parsed as the binary parses them, the git dir cleaned as the
// binary's filepath.Join cleans it, and only the forwarded variables
// that are set.
func TestRequestOf(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, hookcli.CurlPath("pre-receive"),
		strings.NewReader("aaa bbb refs/heads/it's\"q\"\nccc ddd refs/heads/ünï\n"))
	r.Header.Set(hookcli.GitDirHeader, "/srv/repos/acme/it's.git/.")
	r.Header.Set(hookcli.EnvHeader+"GITSTACK_REPO_NAME", "acme/it's")
	r.Header.Set(hookcli.EnvHeader+"GITSTACK_PUSH_TOKEN", "")
	r.Header.Set(hookcli.EnvHeader+"GIT_PUSH_OPTION_0", "not forwarded")
	got, err := RequestOf(r)
	if err != nil {
		t.Fatal(err)
	}
	want := Request{
		RepoPath: "/srv/repos/acme/it's.git",
		Updates:  []Update{{Old: "aaa", New: "bbb", Ref: "refs/heads/it's\"q\""}, {Old: "ccc", New: "ddd", Ref: "refs/heads/ünï"}},
		GitEnv:   map[string]string{"GITSTACK_REPO_NAME": "acme/it's"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("RequestOf = %+v, want %+v", got, want)
	}

	for name, mk := range map[string]func() *http.Request{
		"relative git dir": func() *http.Request {
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(""))
			r.Header.Set(hookcli.GitDirHeader, "repo.git")
			return r
		},
		"no git dir": func() *http.Request { return httptest.NewRequest(http.MethodPost, "/", strings.NewReader("")) },
		"bad line": func() *http.Request {
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("aaa bbb\n"))
			r.Header.Set(hookcli.GitDirHeader, "/r.git")
			return r
		},
	} {
		if _, err := RequestOf(mk()); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// A body past the cap is refused, never cut.
func TestRequestOfRefusesAnOversizedBody(t *testing.T) {
	prev := maxRawHookBody
	maxRawHookBody = 10
	t.Cleanup(func() { maxRawHookBody = prev })
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("aaa bbb refs/heads/main\n"))
	r.Header.Set(hookcli.GitDirHeader, "/r.git")
	if _, err := RequestOf(r); err == nil {
		t.Fatal("an oversized body was read")
	}
}

// The curl stubs' answer: the output, stdout first, with 200 for exit 0
// and hookcli.CurlRefusedStatus for any other; a request that does not
// parse is a 400 and never reaches the hook.
func TestServeRaw(t *testing.T) {
	for _, res := range []Response{{Stdout: "out\n", Stderr: "err\n"}, {Stderr: "remote: error: no\n", ExitCode: 1}} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("aaa bbb refs/heads/main\n"))
		r.Header.Set(hookcli.GitDirHeader, "/r.git")
		rec := httptest.NewRecorder()
		var got Request
		serveRaw(rec, r, func(_ *http.Request, req Request) Response { got = req; return res })
		want := http.StatusOK
		if res.ExitCode != 0 {
			want = hookcli.CurlRefusedStatus
		}
		if rec.Code != want || rec.Body.String() != res.Stdout+res.Stderr || got.RepoPath != "/r.git" {
			t.Errorf("answer %+v: status %d, body %q, request %+v", res, rec.Code, rec.Body.String(), got)
		}
	}
	rec := httptest.NewRecorder()
	called := false
	serveRaw(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("x\n")),
		func(*http.Request, Request) Response { called = true; return Response{} })
	if rec.Code != http.StatusBadRequest || called {
		t.Fatalf("bad request: status %d, hook called %v", rec.Code, called)
	}
}
