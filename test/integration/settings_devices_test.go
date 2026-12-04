//go:build integration

package integration_test

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"regexp"
	"strings"
	"testing"
)

// newJarClient returns a fresh *http.Client with a cookie jar so a
// test can drive a multi-request browser-shaped session against
// serverURL.
func newJarClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Jar: jar}
}

// TestSettingsDevicesPage_RevokeCSRFChain pins the one thing only the
// assembled server can show: the CSRF token the SSR settings page (ui/server)
// hands the browser is the one the JSON API's csrf middleware (httpapi)
// accepts on the device revoke route. A DELETE without the header is refused
// 403 before the handler; with the page's token it reaches the handler,
// which answers 404 for a device that does not exist. A throw-away user keeps
// the test from touching alice's bootstrap device. Page rendering and the
// middleware on its own are covered by ui/server handlers_settings_test.go
// and httpapi csrf_test.go.
func TestSettingsDevicesPage_RevokeCSRFChain(t *testing.T) {
	client := newJarClient(t)

	// 1. Fresh dev_auth user — no other test references this handle.
	body := strings.NewReader(`{"handle":"phasehrevoke"}`)
	req, _ := http.NewRequest(http.MethodPost, serverURL+"/auth/dev/login", body)
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("dev login status = %d", res.StatusCode)
	}

	// 2. Render the settings page — expect empty state.
	pageReq, _ := http.NewRequest(http.MethodGet, serverURL+"/settings", nil)
	pageRes, err := client.Do(pageReq)
	if err != nil {
		t.Fatal(err)
	}
	pageBody, _ := io.ReadAll(pageRes.Body)
	pageRes.Body.Close()
	if pageRes.StatusCode != http.StatusOK {
		t.Fatalf("settings page status = %d; body=%s", pageRes.StatusCode, pageBody)
	}
	html := string(pageBody)
	if !strings.Contains(html, "No devices yet") {
		t.Errorf("expected empty-state hint for new user; body=%s", html)
	}

	// 3. Extract CSRF token from the meta tag.
	csrfRE := regexp.MustCompile(`<meta name="csrf-token" content="([^"]*)"`)
	m := csrfRE.FindStringSubmatch(html)
	if len(m) < 2 || m[1] == "" {
		t.Fatalf("CSRF meta tag missing or empty; body=%s", html)
	}
	csrf := m[1]

	// 4. A syntactically valid but non-existent ULID: the csrf middleware
	//    runs before the handler, so without the header the answer is 403
	//    whether or not the device exists.
	bogus := "01J0000000000000000000000Z"
	noCSRF, _ := http.NewRequest(http.MethodDelete, serverURL+"/api/v1/devices/"+bogus, nil)
	noCSRFRes, err := client.Do(noCSRF)
	if err != nil {
		t.Fatal(err)
	}
	noCSRFRes.Body.Close()
	if noCSRFRes.StatusCode != http.StatusForbidden {
		t.Errorf("DELETE without CSRF status = %d; want 403", noCSRFRes.StatusCode)
	}

	// 5. With the page's token the request passes auth + CSRF + routing and
	//    the handler answers 404 device_not_found (a CSRF failure would 403,
	//    an auth failure 401).
	delReq, _ := http.NewRequest(http.MethodDelete, serverURL+"/api/v1/devices/"+bogus, nil)
	delReq.Header.Set("X-CSRF-Token", csrf)
	delRes, err := client.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	delBody, _ := io.ReadAll(delRes.Body)
	delRes.Body.Close()
	if delRes.StatusCode != http.StatusNotFound {
		t.Errorf("DELETE status = %d; want 404 (handler-level); body=%s",
			delRes.StatusCode, delBody)
	}
}
