package login

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
)

func TestStatusPrintsCurrentUserAndServer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/me":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ulid": "u1", "handle": "joel", "name": "Joel",
			})
		case "/api/v1/devices":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"ulid":         "01J0X",
					"name":         "joel-mbp",
					"created_at":   "2026-05-31T12:00:00Z",
					"last_seen_at": "2026-05-31T12:34:56Z",
				},
			})
		}
	}))
	defer srv.Close()
	seedLocalToken(t, srv.URL, "tok")

	var out bytes.Buffer
	if err := Status(&out, false); err != nil {
		t.Fatalf("Status: %v", err)
	}
	body := out.String()
	for _, want := range []string{"joel", srv.URL, "joel-mbp", "2026-05-31T12:34:56Z"} {
		if !strings.Contains(body, want) {
			t.Errorf("status output missing %q: %s", want, body)
		}
	}
}

// Signed out, whoami prints its message and fails (so gs exits non-zero)
// with an error main does not print a second time.
func TestStatusReportsLoggedOutWhenLocalAbsent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var out bytes.Buffer
	err := Status(&out, false)
	if clierr.Code(err) != clierr.CodeNotSignedIn || !clierr.IsReported(err) {
		t.Fatalf("Status err = %v (code %q, reported %v); want a reported not_signed_in", err, clierr.Code(err), clierr.IsReported(err))
	}
	if out.String() != "Not signed in.\n" {
		t.Errorf("output = %q; want the unchanged human message", out.String())
	}
}

// Under --json a signed-out whoami prints nothing on stdout: the error
// envelope main writes is the whole answer.
func TestStatusJSONLoggedOutIsOnlyTheError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var out bytes.Buffer
	err := Status(&out, true)
	if clierr.Code(err) != clierr.CodeNotSignedIn || clierr.IsReported(err) {
		t.Fatalf("Status err = %v; want an unreported not_signed_in", err)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q; want nothing", out.String())
	}
	if d := clierr.Describe(err); d.Hint != "gs login" {
		t.Errorf("hint = %q; want gs login", d.Hint)
	}
}

func TestStatusTokenRejectedFails(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"code":"unauthorized"}}`))
	}))
	defer srv.Close()
	seedLocalToken(t, srv.URL, "revoked")

	var out bytes.Buffer
	err := Status(&out, false)
	if clierr.Code(err) != clierr.CodeTokenRejected || !clierr.IsReported(err) {
		t.Fatalf("Status err = %v (code %q); want a reported token_rejected", err, clierr.Code(err))
	}
	if !strings.Contains(out.String(), "/api/v1/me failed") {
		t.Errorf("human output lost the failure line: %s", out.String())
	}
	var e *clierr.Error
	if !errors.As(err, &e) || e.Hint != "gs login" {
		t.Errorf("err = %#v; want hint gs login", err)
	}
}

func TestStatusJSON(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/me" {
			_ = json.NewEncoder(w).Encode(map[string]any{"ulid": "u1", "handle": "joel", "name": "Joel"})
		}
	}))
	defer srv.Close()
	seedLocalToken(t, srv.URL, "tok")

	var out bytes.Buffer
	if err := Status(&out, true); err != nil {
		t.Fatalf("Status: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("stdout is not one JSON document: %v\n%s", err, out.String())
	}
	want := map[string]any{"handle": "joel", "ulid": "u1", "server": srv.URL, "profile": "default"}
	if len(got) != len(want) {
		t.Errorf("fields = %v; want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v; want %v", k, got[k], v)
		}
	}
}
