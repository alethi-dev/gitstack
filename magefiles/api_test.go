//go:build mage

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAPIMe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/me" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer tok-x" {
			t.Errorf("auth = %q", got)
		}
		json.NewEncoder(w).Encode(map[string]string{"ulid": "ULID123"})
	}))
	defer srv.Close()
	c := apiClient{baseURL: srv.URL, token: "tok-x", http: srv.Client()}
	ulid, err := c.me(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if ulid != "ULID123" {
		t.Errorf("ulid = %q; want ULID123", ulid)
	}
}

func TestAPISetVisibility(t *testing.T) {
	var gotBody map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			t.Errorf("method = %s; want PATCH", r.Method)
		}
		if r.URL.Path != "/api/v1/repos/dev/sandbox" {
			t.Errorf("path = %s", r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &gotBody)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	c := apiClient{baseURL: srv.URL, token: "tok-x", http: srv.Client()}
	if err := c.setVisibility(context.Background(), "dev", "sandbox", "public"); err != nil {
		t.Fatal(err)
	}
	if gotBody["visibility"] != "public" {
		t.Errorf("body = %v; want visibility=public", gotBody)
	}
}

func TestAPIAddReviewer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/reviews/R1/reviewers") {
			t.Errorf("path = %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	c := apiClient{baseURL: srv.URL, token: "tok-x", http: srv.Client()}
	if err := c.addReviewer(context.Background(), "dev", "sandbox", "R1", "ULID999"); err != nil {
		t.Fatal(err)
	}
}
