package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMaintenanceMode(t *testing.T) {
	for v, want := range map[string]bool{"": false, "1": true, "true": true, "TRUE": true, "0": false, "false": false} {
		t.Setenv(maintenanceEnv, v)
		if got, err := maintenanceMode(); err != nil || got != want {
			t.Errorf("%s=%q: %v, %v; want %v", maintenanceEnv, v, got, err, want)
		}
	}
	t.Setenv(maintenanceEnv, "yes please")
	if _, err := maintenanceMode(); err == nil {
		t.Error("a value that is not 1 or unset was taken")
	}
}

// In maintenance the health check answers, so the deploy goes live, and
// every other request is refused.
func TestMaintenanceHandler(t *testing.T) {
	ts := httptest.NewServer(maintenanceHandler())
	defer ts.Close()
	for path, want := range map[string]int{
		"/api/v1/health":          http.StatusOK,
		"/api/v1/repos":           http.StatusServiceUnavailable,
		"/acme/web.git/info/refs": http.StatusServiceUnavailable,
		"/":                       http.StatusServiceUnavailable,
	} {
		res, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("%s = %d %s, want %d", path, res.StatusCode, body, want)
		}
		if path == "/api/v1/health" && !strings.Contains(string(body), "maintenance") {
			t.Errorf("health = %s, want it to say maintenance", body)
		}
	}
}
