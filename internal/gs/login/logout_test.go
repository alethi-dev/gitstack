package login

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	clientconfig "github.com/alethi-dev/gitstack/internal/gs/config"
)

// seedLocalToken writes a valid clientconfig.toml + token sidecar so
// Logout has something to clear.
func seedLocalToken(t *testing.T, server, token string) {
	t.Helper()
	home, _ := os.UserHomeDir()
	if err := clientconfig.SaveAt(filepath.Join(home, ".config", "gs"), &clientconfig.Config{Server: server, Token: token}); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(home, ".config", "gs", "token"), []byte(token), 0o600)
}

func TestLogoutDeletesLocalAndRemoteDevices(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	var deletedULIDs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/me":
			_ = json.NewEncoder(w).Encode(map[string]any{"ulid": "u1", "handle": "joel"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/devices":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"ulid": "01J0DEVICE0001", "name": "joel-mbp"},
				{"ulid": "01J0DEVICE0002", "name": "old-vm"},
			})
		case r.Method == http.MethodDelete && len(r.URL.Path) > len("/api/v1/devices/"):
			deletedULIDs = append(deletedULIDs, r.URL.Path[len("/api/v1/devices/"):])
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	seedLocalToken(t, srv.URL, "tok")
	if err := Logout(""); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if len(deletedULIDs) != 2 {
		t.Errorf("deleted %d devices; want 2; got=%v", len(deletedULIDs), deletedULIDs)
	}
	// Local file cleared.
	home, _ := os.UserHomeDir()
	if _, err := os.Stat(filepath.Join(home, ".config", "gs", "token")); !os.IsNotExist(err) {
		t.Errorf("local token file present after Logout; err=%v", err)
	}
}

func TestLogoutIsIdempotentWhenLocalAbsent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Logout(""); err != nil {
		t.Errorf("Logout with no local file: %v; want nil", err)
	}
}

func TestLogoutSwallows401OnMe(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/me" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		t.Errorf("unexpected call to %s after 401 on /me", r.URL.Path)
	}))
	defer srv.Close()
	seedLocalToken(t, srv.URL, "tok")
	if err := Logout(""); err != nil {
		t.Errorf("Logout with 401 on /me: %v; want nil (token already invalid)", err)
	}
	home, _ := os.UserHomeDir()
	if _, err := os.Stat(filepath.Join(home, ".config", "gs", "token")); !os.IsNotExist(err) {
		t.Errorf("local token file present after Logout; err=%v", err)
	}
}

func TestLogoutPropagates5xxOnMe(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/me" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		t.Errorf("unexpected call to %s after 500 on /me", r.URL.Path)
	}))
	defer srv.Close()
	seedLocalToken(t, srv.URL, "tok")
	if err := Logout(""); err == nil {
		t.Errorf("Logout with 500 on /me: nil error; want failure (must NOT silently 'succeed')")
	}
	// Local file MUST NOT be cleared when server-side revoke errored —
	// otherwise the user loses the credential while the device is still
	// live server-side. (Phase F design choice: surface the error so the
	// user can retry; once /me returns 401 the swallow path clears
	// locally as expected.)
	home, _ := os.UserHomeDir()
	if _, err := os.Stat(filepath.Join(home, ".config", "gs", "token")); err != nil {
		t.Errorf("local token file removed despite revoke failure; err=%v", err)
	}
}

func TestLogoutTolerates404OnRemoteDevice(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/me":
			_ = json.NewEncoder(w).Encode(map[string]any{"ulid": "u1", "handle": "joel"})
		case r.URL.Path == "/api/v1/devices" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"ulid": "01J0X", "name": "x"},
			})
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	seedLocalToken(t, srv.URL, "tok")
	if err := Logout(""); err != nil {
		t.Errorf("Logout: %v; want nil on 404 from device delete (idempotent)", err)
	}
}
