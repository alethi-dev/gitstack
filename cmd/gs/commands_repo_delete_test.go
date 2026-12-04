package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSendRepoDelete(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		wantErr bool
	}{
		{"ok", http.StatusOK, false},
		{"unauthorized", http.StatusUnauthorized, true},
		{"forbidden", http.StatusForbidden, true},
		{"not_found", http.StatusNotFound, true},
		{"server_error", http.StatusInternalServerError, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath, gotAuth string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				gotAuth = r.Header.Get("Authorization")
				w.WriteHeader(tc.status)
			}))
			defer srv.Close()

			err := sendRepoDelete(context.Background(), srv.URL, "tok123", "alice", "site")
			if (err != nil) != tc.wantErr {
				t.Fatalf("sendRepoDelete err = %v; wantErr=%v", err, tc.wantErr)
			}
			if gotMethod != http.MethodDelete {
				t.Errorf("method = %q; want DELETE", gotMethod)
			}
			if gotPath != "/api/v1/repos/alice/site" {
				t.Errorf("path = %q; want /api/v1/repos/alice/site", gotPath)
			}
			if gotAuth != "Bearer tok123" {
				t.Errorf("auth = %q; want %q", gotAuth, "Bearer tok123")
			}
		})
	}
}
