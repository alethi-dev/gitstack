package tokencmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// fakeServer serves the token routes with handle and records each
// request's method, path and body.
func fakeServer(t *testing.T, handle http.HandlerFunc) (*reviewclient.Client, *[]string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, r.Method+" "+r.URL.Path+" "+string(body))
		handle(w, r)
	}))
	t.Cleanup(srv.Close)
	return reviewclient.New(&config.Config{Server: srv.URL, Token: "devtok"}), &seen
}

const created = `{"id":"01JTOK","token":"gst_secret","name":"upstream sync","repo":"alice/dotfiles","repo_id":"r1",
"scopes":["read","push"],"branches":["sync-upstream"],"agent":true,"created_at":"2026-12-25T10:00:00Z",
"expires_at":"2027-03-25T10:00:00Z","expired":false,"last_used_at":"","last_used_ip":""}`

func TestCreate(t *testing.T) {
	rc, seen := fakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(created))
	})
	var out bytes.Buffer
	err := Create(context.Background(), rc, render.New(&out, render.Options{Plain: true}),
		CreateOptions{Repo: "alice/dotfiles", Push: []string{"sync-upstream"}, Expires: "90d", Name: "upstream sync"})
	if err != nil {
		t.Fatal(err)
	}
	var req map[string]any
	_, body, _ := strings.Cut((*seen)[0], "/api/v1/tokens ")
	if err := json.Unmarshal([]byte(body), &req); err != nil || !strings.HasPrefix((*seen)[0], "POST /api/v1/tokens ") {
		t.Fatalf("request = %q", (*seen)[0])
	}
	if req["repo"] != "alice/dotfiles" || req["name"] != "upstream sync" || req["expires_in"] != "90d" ||
		len(req["scopes"].([]any)) != 2 || req["branches"].([]any)[0] != "sync-upstream" {
		t.Errorf("request body = %v", req)
	}
	for _, want := range []string{
		`made token 01JTOK "upstream sync" for alice/dotfiles: read, push sync-upstream; expires 2027-03-25`,
		"only time the token is shown",
		"  GS_TOKEN=gst_secret\n",
		"  GS_SERVER=" + rc.Cfg.Server + "\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
}

func TestCreateReadOnlyAndJSON(t *testing.T) {
	rc, seen := fakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(created))
	})
	var out bytes.Buffer
	if err := Create(context.Background(), rc, render.New(&out, render.Options{JSON: true}),
		CreateOptions{Repo: "alice/dotfiles", Name: "reader"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains((*seen)[0], `"scopes":["read"]`) {
		t.Errorf("a token with no --push asks only to read: %s", (*seen)[0])
	}
	var got Created
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("not one JSON document: %v\n%s", err, out.String())
	}
	if got.Token != "gst_secret" || got.Server != rc.Cfg.Server || got.Repo != "alice/dotfiles" {
		t.Errorf("--json = %+v", got)
	}
}

func TestCreateRefused(t *testing.T) {
	rc, _ := fakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"invalid_scope","message":"invalid branch pattern \"[\""}}`))
	})
	err := Create(context.Background(), rc, render.New(io.Discard, render.Options{}),
		CreateOptions{Repo: "alice/dotfiles", Push: []string{"["}, Name: "x"})
	if err == nil || err.Error() != `invalid branch pattern "[" (invalid_scope)` || clierr.Code(err) != "invalid_scope" {
		t.Errorf("err = %v (code %q)", err, clierr.Code(err))
	}
}

// Made with a scoped token, the refusal says to use your own login.
func TestCreateWithAScopedToken(t *testing.T) {
	rc, _ := fakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"token_scope","message":"this token may read alice/dotfiles and push only sync-upstream there; it cannot be used for POST /api/v1/tokens"}}`))
	})
	err := Create(context.Background(), rc, render.New(io.Discard, render.Options{}), CreateOptions{Repo: "alice/dotfiles", Name: "x"})
	d := clierr.Describe(err)
	if d.Code != "token_scope" || !strings.HasSuffix(d.Message, "POST /api/v1/tokens") || d.Hint != "run it with your own login instead (unset GS_TOKEN)" {
		t.Errorf("error = %+v", d)
	}
}

func TestList(t *testing.T) {
	rc, _ := fakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"tokens":[
{"id":"01JA","name":"upstream sync","repo":"alice/dotfiles","scopes":["read","push"],"branches":["sync-upstream"],
 "expires_at":"2027-03-25T10:00:00Z","last_used_at":"2026-12-25T09:00:00Z","last_used_ip":"203.0.113.7"},
{"id":"01JB","name":"mirror reader","repo":"alice/notes","scopes":["read"],"branches":[],
 "expires_at":"2026-12-01T10:00:00Z","expired":true,"last_used_at":""}]}`))
	})
	var out bytes.Buffer
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	if err := List(context.Background(), rc, render.New(&out, render.Options{Plain: true}), now); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("want a header and two rows:\n%s", out.String())
	}
	for i, want := range [][]string{
		{"ID", "NAME", "REPO", "PUSH", "EXPIRES", "LAST USED"},
		{"01JA", "upstream sync", "alice/dotfiles", "sync-upstream", "2027-03-25", "3h ago from 203.0.113.7"},
		{"01JB", "mirror reader", "alice/notes", "read only", "expired 2026-12-01", "never"},
	} {
		for _, cell := range want {
			if !strings.Contains(lines[i], cell) {
				t.Errorf("line %d = %q; missing %q", i, lines[i], cell)
			}
		}
	}
}

func TestListEmptyJSON(t *testing.T) {
	rc, _ := fakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"tokens":null}`))
	})
	var out bytes.Buffer
	if err := List(context.Background(), rc, render.New(&out, render.Options{JSON: true}), time.Now()); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != `{"tokens":[]}` {
		t.Errorf("--json = %s", out.String())
	}
}

func TestRevoke(t *testing.T) {
	rc, seen := fakeServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/01JA") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"token not found"}}`))
	})
	var out bytes.Buffer
	if err := Revoke(context.Background(), rc, &out, "01JA", false); err != nil {
		t.Fatal(err)
	}
	if (*seen)[0] != "DELETE /api/v1/tokens/01JA " || out.String() != "revoked token 01JA; it stops working now\n" {
		t.Errorf("request %q, output %q", (*seen)[0], out.String())
	}
	err := Revoke(context.Background(), rc, &out, "01JZ", true)
	if d := clierr.Describe(err); d.Code != "not_found" || d.Hint != "gs token list" {
		t.Errorf("revoke of an unknown token = %+v", d)
	}
}
