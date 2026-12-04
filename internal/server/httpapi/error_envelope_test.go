package httpapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWriteInternalErrHidesDetail(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	writeInternalErr(t.Context(), rec, "list", fmt.Errorf("git --git-dir /data/repos/acme/api.git rev-parse: exit status 128"))
	if rec.Code != 500 {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "/data/repos") || strings.Contains(body, "exit status") {
		t.Errorf("internal detail leaked to client: %s", body)
	}
	if !strings.Contains(body, `"code":"list"`) {
		t.Errorf("error code missing from envelope: %s", body)
	}
}

// TestErrorEnvelopeShape walks a representative set of failing handlers
// and asserts every response uses {error: {code, message, details?}}
// — no `hint` field, no top-level extras.
func TestErrorEnvelopeShape(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")

	cases := []struct {
		name   string
		method string
		path   string
		body   string
		want   int
	}{
		{"invalid_review_path", "GET", "/api/v1/repos/tester/demo/reviews/notvalid", "", 400},
		{"unknown_review", "GET", "/api/v1/repos/tester/demo/reviews/R999", "", 404},
		{"repo_not_found", "GET", "/api/v1/repos/tester/missing/reviews/R1", "", 404},
		{"abandon_unknown", "POST", "/api/v1/repos/tester/demo/reviews/R999/abandon", `{}`, 404},
		{"land_invalid_review", "POST", "/api/v1/repos/tester/demo/reviews/notvalid/land", `{}`, 400},
		{"events_missing_review", "GET", "/api/v1/repos/tester/demo/events", "", 400},
		{"unauthorized", "GET", "/api/v1/repos/tester/demo/reviews/R1", "", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var reader io.Reader
			if c.body != "" {
				reader = strings.NewReader(c.body)
			}
			req, _ := http.NewRequest(c.method, ts.URL+c.path, reader)
			if c.name != "unauthorized" {
				req.Header.Set("Authorization", "Bearer test-token")
			}
			if c.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if c.want != 0 && res.StatusCode != c.want {
				t.Errorf("status = %d; want %d", res.StatusCode, c.want)
			}
			if res.StatusCode < 400 {
				t.Fatalf("expected error response, got %d", res.StatusCode)
			}
			raw, _ := io.ReadAll(res.Body)
			var out map[string]any
			if err := json.Unmarshal(raw, &out); err != nil {
				t.Fatalf("body not JSON: %v\n%s", err, raw)
			}
			if _, ok := out["hint"]; ok {
				t.Errorf("response carries forbidden top-level `hint`: %s", raw)
			}
			for k := range out {
				if k != "error" {
					t.Errorf("unexpected top-level key %q: %s", k, raw)
				}
			}
			env, ok := out["error"].(map[string]any)
			if !ok {
				t.Fatalf("error envelope missing or not an object: %s", raw)
			}
			if code, _ := env["code"].(string); code == "" {
				t.Errorf("error.code missing or empty: %s", raw)
			}
			if msg, ok := env["message"].(string); !ok {
				t.Errorf("error.message missing or wrong type: %s", raw)
				_ = msg
			}
			for k := range env {
				if k != "code" && k != "message" && k != "details" {
					t.Errorf("unexpected error.%s key: %s", k, raw)
				}
			}
		})
	}
}
