package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// vouchServer answers the vouch API at /api/v1/repos/acme/widget/vouch:
// GET with status as the user's standing, POST recorded in posted.
func vouchServer(t *testing.T, status string, posted *map[string]any) *reviewclient.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/repos/acme/widget/vouch" || r.Header.Get("Authorization") != "Bearer tok" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPost && r.URL.Query().Get("taken") != "" {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":{"code":"already_vouched","message":"@gus is already vouched"}}`))
			return
		}
		if r.Method == http.MethodPost {
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, posted)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"review":"R12","url":"https://x/acme/widget/reviews/R12","entry":"gitstack:eve","created":true,"automerge":false}`))
			return
		}
		_, _ = w.Write([]byte(`{"enabled":true,"require":["lanes"],"file":".github/VOUCHED.td","entries":[],"reviews":[],
			"user":{"user":"` + r.URL.Query().Get("user") + `","entry":"gitstack:eve","status":"` + status + `","enabled":true}}`))
	}))
	t.Cleanup(srv.Close)
	return reviewclient.New(&config.Config{Server: srv.URL, Token: "tok"})
}

// quiet points stdout at /dev/null for the rest of the test.
func quiet(t *testing.T) {
	t.Helper()
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = devnull
	t.Cleanup(func() { os.Stdout = stdout; devnull.Close() })
}

// gs vouch check exits as Vouch's check does: 0 vouched, 1 denounced, 2
// unknown.
func TestVouchCheckExitStatus(t *testing.T) {
	for status, want := range map[string]int{"vouched": 0, "denounced": 1, "unknown": 2} {
		t.Run(status, func(t *testing.T) {
			rc := vouchServer(t, status, nil)
			quiet(t)
			err := vouchCheck(context.Background(), rc, "/repos/acme/widget/vouch", "eve", false)
			got := 0
			var es exitStatus
			if errors.As(err, &es) {
				got = int(es)
			} else if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("exit = %d; want %d", got, want)
			}
		})
	}
}

// The write verbs post the action, the reason and the automerge choice;
// remove sends no reason.
func TestVouchWriteSends(t *testing.T) {
	var posted map[string]any
	rc := vouchServer(t, "unknown", &posted)
	quiet(t)
	if err := vouchWrite(context.Background(), rc, "/repos/acme/widget/vouch", "denounce", "@eve", "spam", false, false); err != nil {
		t.Fatal(err)
	}
	if posted["user"] != "@eve" || posted["action"] != "denounce" || posted["reason"] != "spam" || posted["automerge"] != false {
		t.Errorf("posted %v", posted)
	}
	posted = nil
	if err := vouchWrite(context.Background(), rc, "/repos/acme/widget/vouch", "remove", "eve", "ignored", true, true); err != nil {
		t.Fatal(err)
	}
	if _, ok := posted["reason"]; ok || posted["action"] != "remove" || posted["automerge"] != true {
		t.Errorf("remove posted %v", posted)
	}
	err := vouchWrite(context.Background(), rc, "/repos/acme/widget/vouch?taken=1", "vouch", "gus", "", true, false)
	if err == nil || err.Error() != "@gus is already vouched (already_vouched)" {
		t.Errorf("refusal reads %v", err)
	}
	if !strings.Contains(vouchCommand().Commands[0].Usage, "exit 0 vouched, 1 denounced, 2 unknown") {
		t.Error("check's usage lost its exit codes")
	}
}
